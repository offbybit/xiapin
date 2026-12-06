package context

import (
	"unicode/utf8"

	"shuangpin/config"
)

type Source uint8

const (
	SourceNone Source = iota
	SourceSurrounding
	SourceRingBuffer
)

type Snapshot struct {
	SurroundingText  string
	CursorRuneOffset int
	RingBufferText   string
	EffectivePrefix  string
	Source           Source
	Valid            bool
}

const (
	defaultRingSize        = 96
	minRingSize            = 64
	maxRingSize            = 128
	defaultMaxSurrounding  = 128
)

// Tracker maintains dual-mode input context: client-provided SurroundingText
// (preferred when valid) and a fixed-capacity rune RingBuffer fallback.
type Tracker struct {
	cfg config.ContextConfig

	surroundingText  string
	cursorRuneOffset int
	anchorRuneOffset int
	surroundingValid bool

	ring       []rune
	ringHead   int
	ringCount  int
	ringStr    string
	byteBuf    []byte
}

func normalizeConfig(cfg config.ContextConfig) config.ContextConfig {
	if cfg.RingBufferSize == 0 {
		cfg.RingBufferSize = defaultRingSize
	} else if cfg.RingBufferSize < minRingSize {
		cfg.RingBufferSize = minRingSize
	} else if cfg.RingBufferSize > maxRingSize {
		cfg.RingBufferSize = maxRingSize
	}
	if cfg.MaxSurroundingLen <= 0 {
		cfg.MaxSurroundingLen = defaultMaxSurrounding
	}
	return cfg
}

// NewTracker creates a Tracker with clamped ring buffer capacity (64..128, default 96).
func NewTracker(cfg config.ContextConfig) *Tracker {
	cfg = normalizeConfig(cfg)
	return &Tracker{
		cfg:     cfg,
		ring:    make([]rune, cfg.RingBufferSize),
		byteBuf: make([]byte, 0, cfg.RingBufferSize*4),
	}
}

// Reconfigure updates context config while preserving existing state when possible.
func (t *Tracker) Reconfigure(cfg config.ContextConfig) {
	cfg = normalizeConfig(cfg)
	if cfg.RingBufferSize != len(t.ring) {
		old := t.ringString()
		t.ring = make([]rune, cfg.RingBufferSize)
		t.ringHead = 0
		t.ringCount = 0
		t.cfg = cfg
		t.appendRingRunes(old)
		return
	}
	t.cfg = cfg
}

// SetSurroundingText stores client surrounding text and rune-indexed cursor/anchor offsets.
func (t *Tracker) SetSurroundingText(text string, cursorPos int, anchorPos int) {
	t.surroundingText = text
	t.cursorRuneOffset = cursorPos
	t.anchorRuneOffset = anchorPos
	t.surroundingValid = true
}

// InvalidateSurrounding marks SurroundingText invalid without clearing the RingBuffer.
func (t *Tracker) InvalidateSurrounding() {
	t.surroundingValid = false
	t.surroundingText = ""
	t.cursorRuneOffset = 0
	t.anchorRuneOffset = 0
}

// Clear resets both the RingBuffer and SurroundingText (called on FocusIn, FocusOut,
// Reset, Enter, and navigation keys).
func (t *Tracker) Clear() {
	t.ringHead = 0
	t.ringCount = 0
	t.ringStr = ""
	t.InvalidateSurrounding()
}

// AppendCommitted records newly committed text into the RingBuffer (and updates
// SurroundingText optimistically if valid until the client pushes a fresh snapshot).
func (t *Tracker) AppendCommitted(text string) {
	if text == "" {
		return
	}
	t.appendRingRunes(text)

	if t.surroundingValid {
		bytePos := runeOffsetToByteOffset(t.surroundingText, t.cursorRuneOffset)
		t.surroundingText = t.surroundingText[:bytePos] + text + t.surroundingText[bytePos:]
		added := utf8.RuneCountInString(text)
		clamped := clampInt(t.cursorRuneOffset, 0, utf8.RuneCountInString(t.surroundingText)-added)
		t.cursorRuneOffset = clamped + added
		t.anchorRuneOffset = t.cursorRuneOffset
	}
}

// PopRune pops 1 rune from the RingBuffer (called on BackSpace when not composing).
func (t *Tracker) PopRune() {
	if t.ringCount > 0 {
		t.ringCount--
		t.rebuildRingString()
	}
	if t.surroundingValid && t.cursorRuneOffset > 0 {
		byteEnd := runeOffsetToByteOffset(t.surroundingText, t.cursorRuneOffset)
		if byteEnd > 0 {
			_, size := utf8.DecodeLastRuneInString(t.surroundingText[:byteEnd])
			if size > 0 {
				t.surroundingText = t.surroundingText[:byteEnd-size] + t.surroundingText[byteEnd:]
				t.cursorRuneOffset--
				if t.cursorRuneOffset < 0 {
					t.cursorRuneOffset = 0
				}
				t.anchorRuneOffset = t.cursorRuneOffset
			}
		}
	}
}

// EffectivePrefix returns up to MaxSurroundingLen runes immediately preceding the cursor.
func (t *Tracker) EffectivePrefix() string {
	if t.cfg.PreferSurrounding && t.surroundingValid {
		return t.surroundingPrefix()
	}
	return t.ringStr
}

// Snapshot returns an immutable view of the dual-mode context state.
func (t *Tracker) Snapshot() Snapshot {
	snap := Snapshot{
		SurroundingText:  t.surroundingText,
		CursorRuneOffset: t.cursorRuneOffset,
		RingBufferText:   t.ringStr,
		Valid:            t.surroundingValid || t.ringCount > 0,
	}
	if t.cfg.PreferSurrounding && t.surroundingValid {
		snap.EffectivePrefix = t.surroundingPrefix()
		snap.Source = SourceSurrounding
	} else if t.ringCount > 0 {
		snap.EffectivePrefix = t.ringStr
		snap.Source = SourceRingBuffer
	} else {
		snap.Source = SourceNone
	}
	return snap
}

func (t *Tracker) surroundingPrefix() string {
	if t.surroundingText == "" || t.cursorRuneOffset <= 0 {
		return ""
	}
	// Find byte offset of cursorRuneOffset (clamped to runeCount) and start offset
	// for MaxSurroundingLen preceding runes in a single zero-alloc pass.
	endByte := runeOffsetToByteOffset(t.surroundingText, t.cursorRuneOffset)
	if endByte == 0 {
		return ""
	}
	prefix := t.surroundingText[:endByte]
	if t.cfg.MaxSurroundingLen <= 0 {
		return prefix
	}
	// Walk backwards up to MaxSurroundingLen runes.
	count := 0
	pos := len(prefix)
	for pos > 0 && count < t.cfg.MaxSurroundingLen {
		_, size := utf8.DecodeLastRuneInString(prefix[:pos])
		if size <= 0 {
			break
		}
		pos -= size
		count++
	}
	return prefix[pos:]
}

func (t *Tracker) appendRingRunes(text string) {
	capLen := len(t.ring)
	if capLen == 0 {
		return
	}
	for _, r := range text {
		if t.ringCount < capLen {
			idx := (t.ringHead + t.ringCount) % capLen
			t.ring[idx] = r
			t.ringCount++
		} else {
			t.ring[t.ringHead] = r
			t.ringHead = (t.ringHead + 1) % capLen
		}
	}
	t.rebuildRingString()
}

func (t *Tracker) rebuildRingString() {
	if t.ringCount == 0 {
		t.ringStr = ""
		return
	}
	t.byteBuf = t.byteBuf[:0]
	capLen := len(t.ring)
	for i := 0; i < t.ringCount; i++ {
		r := t.ring[(t.ringHead+i)%capLen]
		t.byteBuf = utf8.AppendRune(t.byteBuf, r)
	}
	t.ringStr = string(t.byteBuf)
}

func (t *Tracker) ringString() string {
	return t.ringStr
}

func runeOffsetToByteOffset(s string, runeIdx int) int {
	if runeIdx <= 0 {
		return 0
	}
	count := 0
	for i := range s {
		if count == runeIdx {
			return i
		}
		count++
	}
	return len(s)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

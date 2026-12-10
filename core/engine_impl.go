package core

import (
	stdctx "context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shuangpin/config"
	"shuangpin/core/context"
	"shuangpin/core/decoder"
	"shuangpin/core/reranker"
	"shuangpin/core/shuangpin"
)

// X11 / IBus keysym constants aligned with ibuskeysyms.h.
const (
	keysymBackSpace uint32 = 0xFF08
	keysymTab       uint32 = 0xFF09
	keysymReturn    uint32 = 0xFF0D
	keysymEscape    uint32 = 0xFF1B
	keysymHome      uint32 = 0xFF50
	keysymLeft      uint32 = 0xFF51
	keysymUp        uint32 = 0xFF52
	keysymRight     uint32 = 0xFF53
	keysymDown      uint32 = 0xFF54
	keysymPageUp    uint32 = 0xFF55
	keysymPageDown  uint32 = 0xFF56
	keysymEnd       uint32 = 0xFF57
	keysymKPEnter   uint32 = 0xFF8D
	keysymKPDelete  uint32 = 0xFF9F
	keysymShiftL    uint32 = 0xFFE1
	keysymShiftR    uint32 = 0xFFE2
	keysymControlL  uint32 = 0xFFE3
	keysymControlR  uint32 = 0xFFE4
	keysymCapsLock  uint32 = 0xFFE5
	keysymAltL      uint32 = 0xFFE9
	keysymAltR      uint32 = 0xFFEA
	keysymSuperL    uint32 = 0xFFEB
	keysymSuperR    uint32 = 0xFFEC
	keysymDelete    uint32 = 0xFFFF
)

type keyBinding struct {
	ctrl      bool
	alt       bool
	super     bool
	shift     bool
	keyval    uint32
	canonName string
}

type normalizedKey struct {
	keyval    uint32
	char      rune
	mods      uint32
	isRelease bool
	canonName string
}

type engineImpl struct {
	reloadMu   sync.Mutex
	stateMu    sync.Mutex
	composeGen uint64
	closed     bool

	cfg         config.Config
	deps        EngineDeps
	schemeTable *shuangpin.SchemeTable
	decoder     *decoder.Decoder
	context     *context.Tracker

	mode         InputMode
	width        WidthMode
	punc         PuncMode
	pageSize     int
	pageIndex    int
	cursorInPage int

	rawASCII   string
	display    string
	segments   []Segment
	candidates []Candidate
	candMeta   []decoder.CandidateMeta
	candBufs   [2][]Candidate
	metaBufs   [2][]decoder.CandidateMeta
	activeBuf  int
	predicting bool
	predBuf    []reranker.Prediction

	shiftPressedAlone bool
	shiftPressedKey   string
	puncMap           map[byte][2]string
	puncPairClose     [256]bool

	prevCommitText string
	prevCommitSyll string
	autoPhraseOK   bool

	// Pre-parsed keymap bindings
	toggleCNENBinds []keyBinding
	togglePuncBind  keyBinding
	hasTogglePunc   bool
	toggleWidthBind keyBinding
	hasToggleWidth  bool
	prevPageBinds   []keyBinding
	nextPageBinds   []keyBinding
	deleteWordBinds []keyBinding
	commitBind      keyBinding
	hasCommitBind   bool
	reloadBind      keyBinding
	hasReloadBind   bool

	// Reranker lifecycle & async pause scheduler
	injectedReranker  reranker.Reranker
	ownedReranker     reranker.Reranker
	fuseWrapper       *reranker.FuseReranker
	ownsFuseWrapper   bool
	activeReranker    reranker.Reranker
	pauseScheduler    *reranker.PauseScheduler
	hasPauseScheduled bool
	onAsyncUpdate     func(Action)

	// Reusable reranker buffers
	rerankCands  []reranker.RerankCandidate
	rerankScores []reranker.RerankScore
	fusedScores  []reranker.RerankScore
	candRank     []int

	dictBridge *dictBridge
	userBridge *userBridge

	deletedLocal map[string]bool
}

var (
	_ Engine              = (*engineImpl)(nil)
	_ AsyncUpdateNotifier = (*engineImpl)(nil)
	_ ComposeGenProvider  = (*engineImpl)(nil)
)

type deleteChecker interface {
	IsDeleted(text, syllableKey string) bool
}

type dictBridge struct {
	dict Dictionary
	buf  []DictEntry
}

func (b *dictBridge) SyllableID(pinyin string) (uint16, bool) {
	return b.dict.SyllableID(pinyin)
}

func (b *dictBridge) LookupExact(syllables []uint16, limit int, dst []decoder.DictEntry) []decoder.DictEntry {
	b.buf = b.dict.LookupExact(syllables, limit, b.buf[:0])
	for i := range b.buf {
		e := &b.buf[i]
		dst = append(dst, decoder.DictEntry{
			Text:      e.Text,
			WordID:    e.WordID,
			SyllCount: e.SyllCount,
			LogProb:   e.LogProb,
			Flags:     e.Flags,
		})
	}
	return dst
}

func (b *dictBridge) LookupPrefix(syllables []uint16, partialPrefix string, limit int, dst []decoder.DictEntry) []decoder.DictEntry {
	b.buf = b.dict.LookupPrefix(syllables, partialPrefix, limit, b.buf[:0])
	for i := range b.buf {
		e := &b.buf[i]
		dst = append(dst, decoder.DictEntry{
			Text:      e.Text,
			WordID:    e.WordID,
			SyllCount: e.SyllCount,
			LogProb:   e.LogProb,
			Flags:     e.Flags,
		})
	}
	return dst
}

func (b *dictBridge) LookupUnigram(wordID uint32) (float32, bool) {
	return b.dict.LookupUnigram(wordID)
}

func (b *dictBridge) LookupBigram(prevWordID, wordID uint32) (float32, bool) {
	return b.dict.LookupBigram(prevWordID, wordID)
}

func (b *dictBridge) LookupWordID(text string) (uint32, bool) {
	return b.dict.LookupWordID(text)
}

type userBridge struct {
	user UserDict
	buf  []UserEntry
}

func (b *userBridge) Lookup(syllableKey string, limit int, dst []decoder.UserEntry) []decoder.UserEntry {
	b.buf = b.user.Lookup(syllableKey, limit, b.buf[:0])
	for i := range b.buf {
		e := &b.buf[i]
		dst = append(dst, decoder.UserEntry{
			Text:        e.Text,
			SyllableKey: e.SyllableKey,
			Freq:        e.Freq,
			LastUsed:    e.LastUsed,
			IsPhrase:    e.IsPhrase,
		})
	}
	return dst
}

func (b *userBridge) LookupPrefix(prefixKey string, limit int, dst []decoder.UserEntry) []decoder.UserEntry {
	b.buf = b.user.LookupPrefix(prefixKey, limit, b.buf[:0])
	for i := range b.buf {
		e := &b.buf[i]
		dst = append(dst, decoder.UserEntry{
			Text:        e.Text,
			SyllableKey: e.SyllableKey,
			Freq:        e.Freq,
			LastUsed:    e.LastUsed,
			IsPhrase:    e.IsPhrase,
		})
	}
	return dst
}

// NewEngine constructs a pure-Go Shuangpin Engine from config and dependencies.
func NewEngine(cfg config.Config, deps EngineDeps) (Engine, error) {
	if cfg.Scheme.Name == "" && len(cfg.Scheme.Initials) == 0 && len(cfg.Scheme.Finals) == 0 {
		if def, ok := config.GetScheme("ziranma"); ok {
			cfg.Scheme = def
		}
	}
	tbl, err := shuangpin.CompileScheme(cfg.Scheme)
	if err != nil {
		return nil, err
	}

	var (
		injectedReranker reranker.Reranker
		ownedReranker    reranker.Reranker
		fuseWrapper      *reranker.FuseReranker
		ownsFuseWrapper  bool
		activeReranker   reranker.Reranker
	)
	if deps.Reranker != nil && deps.Reranker.Name() != "noop" {
		injectedReranker = deps.Reranker
		if fr, ok := deps.Reranker.(*reranker.FuseReranker); ok {
			fuseWrapper = fr
			ownsFuseWrapper = false
			activeReranker = fr
		} else {
			fuseWrapper = reranker.NewFuseReranker(deps.Reranker, fuseConfigFromRerankerConfig(cfg.Reranker, false))
			ownsFuseWrapper = true
			activeReranker = fuseWrapper
		}
	} else {
		rr, owns, err := buildReranker(cfg.Reranker)
		if err != nil {
			return nil, err
		}
		if owns {
			fr := rr.(*reranker.FuseReranker)
			ownedReranker = fr
			fuseWrapper = fr
			ownsFuseWrapper = true
			activeReranker = fr
		} else {
			activeReranker = rr
		}
	}

	var db *dictBridge
	if deps.Dict != nil {
		db = &dictBridge{dict: deps.Dict, buf: make([]DictEntry, 0, 64)}
	}
	var ub *userBridge
	if deps.User != nil {
		ub = &userBridge{user: deps.User, buf: make([]UserEntry, 0, 32)}
	}

	bufA := make([]Candidate, 0, 32)
	bufB := make([]Candidate, 0, 32)
	metaA := make([]decoder.CandidateMeta, 0, 32)
	metaB := make([]decoder.CandidateMeta, 0, 32)

	e := &engineImpl{
		composeGen:       1,
		cfg:              cfg,
		deps:             deps,
		schemeTable:      tbl,
		decoder:          decoder.NewDecoder(cfg.Decoder),
		context:          context.NewTracker(cfg.Context),
		mode:             ModeChinese,
		width:            WidthHalf,
		punc:             PuncChinese,
		puncMap:          config.DefaultPunctuationMap(),
		candBufs:         [2][]Candidate{bufA, bufB},
		metaBufs:         [2][]decoder.CandidateMeta{metaA, metaB},
		candidates:       bufA,
		candMeta:         metaA,
		injectedReranker: injectedReranker,
		ownedReranker:    ownedReranker,
		fuseWrapper:      fuseWrapper,
		ownsFuseWrapper:  ownsFuseWrapper,
		activeReranker:   activeReranker,
		pauseScheduler:   reranker.NewPauseScheduler(),
		onAsyncUpdate:    deps.OnAsyncUpdate,
		rerankCands:      make([]reranker.RerankCandidate, 0, 32),
		rerankScores:     make([]reranker.RerankScore, 0, 32),
		fusedScores:      make([]reranker.RerankScore, 0, 32),
		candRank:         make([]int, 0, 32),
		predBuf:          make([]reranker.Prediction, 0, 48),
		dictBridge:       db,
		userBridge:       ub,
	}
	e.applyConfigDefaultsAndBindingsLocked()
	return e, nil
}

func (e *engineImpl) SetAsyncUpdateHandler(fn func(Action)) {
	e.stateMu.Lock()
	e.onAsyncUpdate = fn
	e.stateMu.Unlock()
}

func (e *engineImpl) ComposeGen() uint64 {
	e.stateMu.Lock()
	gen := e.composeGen
	e.stateMu.Unlock()
	return gen
}

func (e *engineImpl) applyConfigDefaultsAndBindingsLocked() {
	ps := e.cfg.Keymap.PageSize
	if ps <= 0 {
		ps = 5
	} else if ps > 10 {
		ps = 10
	}
	e.pageSize = ps
	if e.cfg.Keymap.SelectKeys == "" {
		e.cfg.Keymap.SelectKeys = "123456789"
	}
	if e.cfg.Keymap.CommitKey == "" {
		e.cfg.Keymap.CommitKey = "space"
	}
	if len(e.cfg.Keymap.ToggleCNEN) == 0 {
		e.cfg.Keymap.ToggleCNEN = []string{"Shift_L", "Shift_R", "Ctrl+Space"}
	}
	if len(e.cfg.Keymap.PrevPageKeys) == 0 {
		e.cfg.Keymap.PrevPageKeys = []string{"minus", "Up", "Page_Up"}
	}
	if len(e.cfg.Keymap.NextPageKeys) == 0 {
		e.cfg.Keymap.NextPageKeys = []string{"equal", "Down", "Page_Down"}
	}
	if len(e.cfg.Keymap.DeleteUserWordKeys) == 0 {
		e.cfg.Keymap.DeleteUserWordKeys = []string{"Ctrl+Delete", "Ctrl+7"}
	}

	e.toggleCNENBinds = parseBindings(e.cfg.Keymap.ToggleCNEN)
	e.togglePuncBind, e.hasTogglePunc = parseBinding(e.cfg.Keymap.TogglePunc)
	e.toggleWidthBind, e.hasToggleWidth = parseBinding(e.cfg.Keymap.ToggleFullWidth)
	e.prevPageBinds = parseBindings(e.cfg.Keymap.PrevPageKeys)
	e.nextPageBinds = parseBindings(e.cfg.Keymap.NextPageKeys)
	e.deleteWordBinds = parseBindings(e.cfg.Keymap.DeleteUserWordKeys)
	e.commitBind, e.hasCommitBind = parseBinding(e.cfg.Keymap.CommitKey)
	e.reloadBind, e.hasReloadBind = parseBinding(e.cfg.Keymap.ReloadConfigKey)
}

func (e *engineImpl) ProcessKey(ev KeyEvent) Action {
	nk := normalizeKeyEvent(ev)

	e.stateMu.Lock()
	if e.closed {
		e.stateMu.Unlock()
		return Action{Type: ActionNone}
	}

	// Handle Ctrl+5 / reload hotkey outside stateMu for file I/O & backend rebuild.
	if !nk.isRelease && nk.canonName != "Shift_L" && nk.canonName != "Shift_R" && !isModifierKeyval(nk.keyval) &&
		!matchesAnyBinding(nk, e.toggleCNENBinds) &&
		!(e.hasTogglePunc && matchesBinding(nk, e.togglePuncBind)) &&
		!(e.hasToggleWidth && matchesBinding(nk, e.toggleWidthBind)) &&
		e.hasReloadBind && matchesBinding(nk, e.reloadBind) {
		e.shiftPressedAlone = false
		e.shiftPressedKey = ""
		cfgPath := e.cfg.Paths.ConfigPath
		e.stateMu.Unlock()

		if cfgPath != "" {
			if loaded, err := config.LoadConfig(cfgPath); err == nil {
				if err := e.ReloadConfig(loaded); err == nil {
					e.stateMu.Lock()
					act := e.makeModeChangedActionLocked()
					act.StatusMessage = "配置已重新加载"
					e.stateMu.Unlock()
					return act
				}
			}
		}
		e.stateMu.Lock()
		act := e.makeModeChangedActionLocked()
		act.StatusMessage = "配置重载完成"
		e.stateMu.Unlock()
		return act
	}

	act := e.processKeyLocked(nk)
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) processKeyLocked(nk normalizedKey) Action {
	// 1. Shift_L / Shift_R single-tap CN/EN toggle state tracking.
	if nk.canonName == "Shift_L" || nk.canonName == "Shift_R" {
		if !nk.isRelease {
			if (nk.mods&^(ModShift|ModLock)) == 0 && (e.shiftPressedKey == "" || e.shiftPressedKey == nk.canonName) {
				e.shiftPressedAlone = true
				e.shiftPressedKey = nk.canonName
			} else {
				e.shiftPressedAlone = false
				e.shiftPressedKey = ""
			}
			return e.makeForwardActionLocked()
		}
		triggered := e.shiftPressedAlone &&
			e.shiftPressedKey == nk.canonName &&
			(nk.mods&^(ModShift|ModRelease|ModLock)) == 0 &&
			e.hasShiftSingleTapBinding(nk.canonName)
		e.shiftPressedAlone = false
		e.shiftPressedKey = ""
		if triggered {
			return e.toggleModeLocked()
		}
		return e.makeNoneActionLocked()
	}

	// Ignore key release events for all other keys.
	if nk.isRelease {
		return e.makeNoneActionLocked()
	}

	// Any other key press cancels Shift single-tap detection.
	e.shiftPressedAlone = false
	e.shiftPressedKey = ""

	// Ignore pure modifier presses so they don't disturb composition or context.
	if isModifierKeyval(nk.keyval) {
		return e.makeForwardActionLocked()
	}

	// 2. Global hotkeys.
	if matchesAnyBinding(nk, e.toggleCNENBinds) {
		return e.toggleModeLocked()
	}
	if e.hasTogglePunc && matchesBinding(nk, e.togglePuncBind) {
		return e.togglePuncLocked()
	}
	if e.hasToggleWidth && matchesBinding(nk, e.toggleWidthBind) {
		return e.toggleWidthLocked()
	}
	if matchesAnyBinding(nk, e.deleteWordBinds) {
		if e.isComposing() && len(e.candidates) > 0 {
			return e.deleteSelectedUserWordLocked(-1)
		}
		return e.makeForwardActionLocked()
	}

	// 2b. Modified prediction selection (e.g. Alt+1..N or Ctrl+1..N) so bare digits 0-9 stay free for typing numbers.
	if e.mode == ModeChinese && e.predicting && !e.isComposing() && len(e.candidates) > 0 && nk.char != 0 && !isNumpadDigit(nk.keyval) {
		selMod := config.NormalizePredictSelectModifier(e.cfg.Predict.SelectModifier)
		var wantMod uint32
		switch selMod {
		case "alt":
			wantMod = ModAlt
		case "ctrl":
			wantMod = ModControl
		}
		if wantMod != 0 && (nk.mods&(ModControl|ModAlt|ModSuper|ModShift)) == wantMod {
			pageCnt := e.currentPageCountLocked()
			if pageCnt > len(e.cfg.Keymap.SelectKeys) {
				pageCnt = len(e.cfg.Keymap.SelectKeys)
			}
			for i := 0; i < pageCnt; i++ {
				if rune(e.cfg.Keymap.SelectKeys[i]) == nk.char {
					return e.selectCandidateLocked(i)
				}
			}
		}
	}

	// 3. Pass through any remaining Ctrl/Alt/Super chords.
	if (nk.mods & (ModControl | ModAlt | ModSuper)) != 0 {
		return e.makeForwardActionLocked()
	}

	// 4. English Mode handling.
	if e.mode == ModeEnglish {
		return e.processEnglishModeLocked(nk)
	}

	// 5. Chinese Mode handling.
	return e.processChineseModeLocked(nk)
}

func (e *engineImpl) processEnglishModeLocked(nk normalizedKey) Action {
	switch nk.keyval {
	case keysymBackSpace:
		e.context.PopRune()
		e.resetAutoPhrase()
		return e.makeForwardActionLocked()
	case keysymReturn, keysymKPEnter, keysymLeft, keysymRight, keysymUp, keysymDown, keysymHome, keysymEnd, keysymPageUp, keysymPageDown:
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardActionLocked()
	}
	if e.width == WidthFull {
		if nk.char == ' ' {
			e.context.AppendCommitted("\u3000")
			e.resetAutoPhrase()
			return e.makeCommitActionLocked("\u3000")
		}
		if nk.char >= 0x21 && nk.char <= 0x7E {
			fw := toFullWidth(byte(nk.char))
			e.context.AppendCommitted(fw)
			e.resetAutoPhrase()
			return e.makeCommitActionLocked(fw)
		}
	}
	if nk.char >= 0x20 && nk.char <= 0x7E {
		e.context.AppendCommitted(string(nk.char))
		e.resetAutoPhrase()
	}
	return e.makeForwardActionLocked()
}

func (e *engineImpl) processChineseModeLocked(nk normalizedKey) Action {
	// Navigation & Editing keys
	switch nk.keyval {
	case keysymBackSpace:
		if e.isComposing() {
			e.rawASCII = e.rawASCII[:len(e.rawASCII)-1]
			e.pageIndex = 0
			e.cursorInPage = 0
			e.redecodeLocked()
			return e.makeUpdateActionLocked()
		}
		if e.predicting {
			e.clearPreeditLocked()
		}
		e.context.PopRune()
		e.resetAutoPhrase()
		return e.makeForwardActionLocked()

	case keysymEscape:
		if e.isComposing() || e.predicting {
			e.clearPreeditLocked()
			return e.makeUpdateActionLocked()
		}
		return e.makeForwardActionLocked()

	case keysymReturn, keysymKPEnter:
		e.context.Clear()
		e.resetAutoPhrase()
		if e.isComposing() {
			text := e.rawASCII
			if e.cfg.Keymap.EnterBehavior == config.EnterCommitFirst && len(e.candidates) > 0 {
				cand := e.candidates[0]
				e.recordCommit(cand)
				text = cand.Text
			}
			e.clearPreeditLocked()
			return e.makeCommitActionLocked(text)
		}
		if e.predicting {
			e.clearPreeditLocked()
		}
		return e.makeForwardActionLocked()

	case keysymLeft, keysymRight, keysymHome, keysymEnd:
		if e.isComposing() {
			return e.makeUpdateActionLocked()
		}
		if e.predicting {
			e.clearPreeditLocked()
		}
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardActionLocked()
	}

	// Commit key (Space)
	if e.isCommitKey(nk) {
		if e.isComposing() {
			if len(e.candidates) == 0 {
				raw := e.rawASCII
				e.context.AppendCommitted(raw)
				e.resetAutoPhrase()
				e.clearPreeditLocked()
				return e.makeCommitActionLocked(raw)
			}
			return e.selectCandidateLocked(e.cursorInPage)
		}
		if e.predicting {
			if e.cfg.Predict.CommitOnSpace && len(e.candidates) > 0 {
				return e.selectCandidateLocked(e.cursorInPage)
			}
			e.clearPreeditLocked()
		}
		e.resetAutoPhrase()
		if e.width == WidthFull {
			e.context.AppendCommitted("\u3000")
			return e.makeCommitActionLocked("\u3000")
		}
		e.context.AppendCommitted(" ")
		return e.makeForwardActionLocked()
	}

	// Page / Cursor navigation when composing or showing AI predictions
	if e.hasActiveCandidates() {
		switch nk.keyval {
		case keysymUp:
			return e.cursorUpLocked()
		case keysymDown:
			return e.cursorDownLocked()
		case keysymPageUp:
			return e.pageUpLocked()
		case keysymPageDown:
			return e.pageDownLocked()
		}
		if e.isComposing() || len(e.candidates) > e.pageSize {
			if matchesAnyBinding(nk, e.prevPageBinds) {
				return e.pageUpLocked()
			}
			if matchesAnyBinding(nk, e.nextPageBinds) {
				return e.pageDownLocked()
			}
		}
	} else if nk.keyval == keysymUp || nk.keyval == keysymDown || nk.keyval == keysymPageUp || nk.keyval == keysymPageDown {
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardActionLocked()
	}

	// Candidate selection keys (e.g. '1'..'7') when composing, or in prediction mode when select_modifier == "none".
	// In default "alt"/"ctrl" prediction mode, bare digits 0-9 fall through to close predictions and type the digit.
	if e.hasActiveCandidates() && nk.char != 0 && (nk.mods&ModShift) == 0 {
		allowBareSelect := e.isComposing()
		if !allowBareSelect && e.predicting && !isNumpadDigit(nk.keyval) && config.NormalizePredictSelectModifier(e.cfg.Predict.SelectModifier) == "none" {
			allowBareSelect = true
		}
		if allowBareSelect {
			selLimit := e.pageSize
			if !e.isComposing() {
				selLimit = e.currentPageCountLocked()
			}
			if selLimit > len(e.cfg.Keymap.SelectKeys) {
				selLimit = len(e.cfg.Keymap.SelectKeys)
			}
			for i := 0; i < selLimit; i++ {
				if rune(e.cfg.Keymap.SelectKeys[i]) == nk.char {
					return e.selectCandidateLocked(i)
				}
			}
		}
	}

	// Semicolon ';' final-vs-punctuation disambiguation (for MS / Ziguang)
	if nk.char == ';' && (nk.mods&ModShift) == 0 {
		if e.isComposing() && e.schemeTable.AcceptsTrailingSemicolon(e.rawASCII) {
			e.rawASCII += ";"
			e.pageIndex = 0
			e.cursorInPage = 0
			e.redecodeLocked()
			return e.makeUpdateActionLocked()
		}
		if e.predicting {
			e.clearPreeditLocked()
		}
		return e.handlePrintableCharLocked(';')
	}

	// Apostrophe '\'' explicit syllable separator when composing
	if nk.char == '\'' && (nk.mods&ModShift) == 0 {
		if e.isComposing() {
			if e.rawASCII[len(e.rawASCII)-1] != '\'' {
				e.rawASCII += "'"
				e.pageIndex = 0
				e.cursorInPage = 0
				e.redecodeLocked()
			}
			return e.makeUpdateActionLocked()
		}
		if e.predicting {
			e.clearPreeditLocked()
		}
		return e.handlePrintableCharLocked('\'')
	}

	// Lowercase Shuangpin letter input 'a'..'z' (seamlessly replaces prediction mode)
	if nk.char >= 'a' && nk.char <= 'z' && (nk.mods&ModShift) == 0 {
		e.predicting = false
		e.rawASCII += string(nk.char)
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecodeLocked()
		return e.makeUpdateActionLocked()
	}

	// Printable ASCII (uppercase letters, digits not composing, punctuation)
	if nk.char >= 0x21 && nk.char <= 0x7E {
		if e.predicting {
			e.clearPreeditLocked()
		}
		return e.handlePrintableCharLocked(byte(nk.char))
	}

	return e.makeForwardActionLocked()
}

func (e *engineImpl) handlePrintableCharLocked(b byte) Action {
	puncStr, mapped := e.mapPunctuation(b)

	if e.isComposing() {
		var prefix string
		if len(e.candidates) > 0 {
			cand := e.activeCandidate()
			e.recordCommit(cand)
			prefix = cand.Text
		} else {
			prefix = e.rawASCII
			e.context.AppendCommitted(prefix)
		}
		e.clearPreeditLocked()
		e.resetAutoPhrase()

		var suffix string
		if mapped {
			suffix = puncStr
		} else if e.width == WidthFull {
			suffix = toFullWidth(b)
		} else {
			suffix = string(b)
		}
		e.context.AppendCommitted(suffix)
		return e.makeCommitActionLocked(prefix + suffix)
	}

	e.resetAutoPhrase()
	if mapped {
		e.context.AppendCommitted(puncStr)
		return e.makeCommitActionLocked(puncStr)
	}
	if e.width == WidthFull {
		fw := toFullWidth(b)
		e.context.AppendCommitted(fw)
		return e.makeCommitActionLocked(fw)
	}
	e.context.AppendCommitted(string(b))
	return e.makeForwardActionLocked()
}

func (e *engineImpl) mapPunctuation(b byte) (string, bool) {
	if e.punc != PuncChinese {
		return "", false
	}
	if e.cfg.Keymap.HalfPuncAfterNumber && (b == '.' || b == ',' || b == ':') {
		prefix := e.context.EffectivePrefix()
		if prefix != "" {
			lastRune, _ := utf8.DecodeLastRuneInString(prefix)
			if lastRune >= '0' && lastRune <= '9' {
				return "", false
			}
		}
	}
	pair, ok := e.puncMap[b]
	if !ok {
		return "", false
	}
	if pair[1] == "" {
		return pair[0], true
	}
	isClose := e.puncPairClose[b]
	e.puncPairClose[b] = !isClose
	if isClose {
		return pair[1], true
	}
	return pair[0], true
}

func (e *engineImpl) SelectCandidate(index int) Action {
	e.stateMu.Lock()
	act := e.selectCandidateLocked(index)
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) selectCandidateLocked(index int) Action {
	if index < 0 || index >= e.pageSize {
		if e.hasActiveCandidates() {
			return e.makeUpdateActionLocked()
		}
		return e.makeNoneActionLocked()
	}
	return e.selectAbsoluteLocked(e.pageIndex*e.pageSize + index)
}

func (e *engineImpl) SelectAbsolute(index int) Action {
	e.stateMu.Lock()
	act := e.selectAbsoluteLocked(index)
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) selectAbsoluteLocked(index int) Action {
	if !e.hasActiveCandidates() {
		return e.makeNoneActionLocked()
	}
	if index < 0 || index >= len(e.candidates) {
		return e.makeUpdateActionLocked()
	}
	cand := e.candidates[index]

	// Selection from AI contextual prediction mode: commit text and keep refreshing predictions.
	if e.predicting && !e.isComposing() {
		e.context.AppendCommitted(cand.Text)
		e.resetAutoPhrase()
		e.clearPreeditLocked()
		if e.shouldPredictLocked(cand.Text) {
			e.populatePredictionsLocked()
		}
		return e.makeCommitActionLocked(cand.Text)
	}

	rawEnd := len(e.rawASCII)
	if index < len(e.candMeta) && e.candMeta[index].RawEnd > 0 && e.candMeta[index].RawEnd <= len(e.rawASCII) {
		rawEnd = e.candMeta[index].RawEnd
	}
	e.recordCommit(cand)

	rem := strings.TrimLeft(e.rawASCII[rawEnd:], "'")
	if rem == "" {
		e.clearPreeditLocked()
		if e.shouldPredictLocked(cand.Text) {
			e.populatePredictionsLocked()
		}
		return e.makeCommitActionLocked(cand.Text)
	}
	e.rawASCII = rem
	e.pageIndex = 0
	e.cursorInPage = 0
	e.redecodeLocked()
	return e.makeCommitActionLocked(cand.Text)
}

func (e *engineImpl) PageUp() Action {
	e.stateMu.Lock()
	act := e.pageUpLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) pageUpLocked() Action {
	if !e.hasActiveCandidates() || len(e.candidates) == 0 {
		return e.makeNoneActionLocked()
	}
	if e.pageIndex > 0 {
		e.pageIndex--
		e.cursorInPage = 0
	}
	return e.makeUpdateActionLocked()
}

func (e *engineImpl) PageDown() Action {
	e.stateMu.Lock()
	act := e.pageDownLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) pageDownLocked() Action {
	if !e.hasActiveCandidates() || len(e.candidates) == 0 {
		return e.makeNoneActionLocked()
	}
	maxPage := (len(e.candidates) - 1) / e.pageSize
	if e.pageIndex < maxPage {
		e.pageIndex++
		e.cursorInPage = 0
	}
	return e.makeUpdateActionLocked()
}

func (e *engineImpl) CursorUp() Action {
	e.stateMu.Lock()
	act := e.cursorUpLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) cursorUpLocked() Action {
	if !e.hasActiveCandidates() || len(e.candidates) == 0 {
		return e.makeNoneActionLocked()
	}
	total := len(e.candidates)
	abs := e.pageIndex*e.pageSize + e.cursorInPage - 1
	if abs < 0 {
		abs = total - 1
	}
	e.pageIndex = abs / e.pageSize
	e.cursorInPage = abs % e.pageSize
	return e.makeUpdateActionLocked()
}

func (e *engineImpl) CursorDown() Action {
	e.stateMu.Lock()
	act := e.cursorDownLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) cursorDownLocked() Action {
	if !e.hasActiveCandidates() || len(e.candidates) == 0 {
		return e.makeNoneActionLocked()
	}
	total := len(e.candidates)
	abs := e.pageIndex*e.pageSize + e.cursorInPage + 1
	if abs >= total {
		abs = 0
	}
	e.pageIndex = abs / e.pageSize
	e.cursorInPage = abs % e.pageSize
	return e.makeUpdateActionLocked()
}

func (e *engineImpl) DeleteSelectedUserWord(index int) Action {
	e.stateMu.Lock()
	act := e.deleteSelectedUserWordLocked(index)
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) deleteSelectedUserWordLocked(index int) Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneActionLocked()
	}
	absIdx := e.pageIndex*e.pageSize + e.cursorInPage
	if index >= 0 {
		absIdx = e.pageIndex*e.pageSize + index
	}
	if absIdx < 0 || absIdx >= len(e.candidates) {
		return e.makeUpdateActionLocked()
	}
	cand := e.candidates[absIdx]
	if e.deps.User != nil {
		_ = e.deps.User.DeleteWord(cand.Text, cand.SyllableKey)
		if _, hasDC := e.deps.User.(deleteChecker); !hasDC {
			if e.deletedLocal == nil {
				e.deletedLocal = make(map[string]bool)
			}
			e.deletedLocal[cand.SyllableKey+"\x00"+cand.Text] = true
		}
	} else {
		if e.deletedLocal == nil {
			e.deletedLocal = make(map[string]bool)
		}
		e.deletedLocal[cand.SyllableKey+"\x00"+cand.Text] = true
	}
	e.redecodeLocked()
	if len(e.candidates) == 0 {
		e.pageIndex = 0
		e.cursorInPage = 0
	} else {
		maxPage := (len(e.candidates) - 1) / e.pageSize
		if e.pageIndex > maxPage {
			e.pageIndex = maxPage
		}
		curPageCount := len(e.candidates) - e.pageIndex*e.pageSize
		if curPageCount > e.pageSize {
			curPageCount = e.pageSize
		}
		if e.cursorInPage >= curPageCount {
			e.cursorInPage = curPageCount - 1
		}
	}
	act := e.makeUpdateActionLocked()
	act.StatusMessage = "已删除词条: " + cand.Text
	return act
}

func (e *engineImpl) CommitRaw() Action {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if !e.isComposing() {
		return e.makeNoneActionLocked()
	}
	raw := e.rawASCII
	e.context.AppendCommitted(raw)
	e.resetAutoPhrase()
	e.clearPreeditLocked()
	return e.makeCommitActionLocked(raw)
}

func (e *engineImpl) Reset() Action {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	wasComposing := e.isComposing()
	e.clearPreeditLocked()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
	e.shiftPressedKey = ""
	if wasComposing {
		return e.makeUpdateActionLocked()
	}
	return e.makeNoneActionLocked()
}

func (e *engineImpl) FocusIn(_ string) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.clearPreeditLocked()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
	e.shiftPressedKey = ""
}

func (e *engineImpl) FocusOut(_ string) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.clearPreeditLocked()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
	e.shiftPressedKey = ""
}

func (e *engineImpl) SetSurroundingText(text string, cursorPos int, anchorPos int) {
	e.stateMu.Lock()
	e.context.SetSurroundingText(text, cursorPos, anchorPos)
	e.stateMu.Unlock()
}

func (e *engineImpl) SetMode(mode InputMode) Action {
	e.stateMu.Lock()
	act := e.setModeLocked(mode)
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) setModeLocked(mode InputMode) Action {
	if e.mode == mode {
		return e.makeModeChangedActionLocked()
	}
	e.composeGen++
	e.cancelPauseLocked()
	var commitText string
	if mode == ModeEnglish && (e.isComposing() || e.predicting) {
		if e.isComposing() && e.cfg.Keymap.SendTextWhenSwitchEng {
			commitText = e.rawASCII
			e.context.AppendCommitted(commitText)
		}
		e.clearPreeditLocked()
		e.resetAutoPhrase()
	}
	e.mode = mode
	if commitText != "" {
		return e.makeCommitActionLocked(commitText)
	}
	return e.makeModeChangedActionLocked()
}

func (e *engineImpl) ToggleMode() Action {
	e.stateMu.Lock()
	act := e.toggleModeLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) toggleModeLocked() Action {
	if e.mode == ModeChinese {
		return e.setModeLocked(ModeEnglish)
	}
	return e.setModeLocked(ModeChinese)
}

func (e *engineImpl) TogglePunc() Action {
	e.stateMu.Lock()
	act := e.togglePuncLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) togglePuncLocked() Action {
	if e.punc == PuncChinese {
		e.punc = PuncEnglish
	} else {
		e.punc = PuncChinese
	}
	return e.makeModeChangedActionLocked()
}

func (e *engineImpl) ToggleWidth() Action {
	e.stateMu.Lock()
	act := e.toggleWidthLocked()
	e.stateMu.Unlock()
	return act
}

func (e *engineImpl) toggleWidthLocked() Action {
	if e.width == WidthHalf {
		e.width = WidthFull
	} else {
		e.width = WidthHalf
	}
	return e.makeModeChangedActionLocked()
}

func (e *engineImpl) SetScheme(schemeName string) error {
	s, ok := config.GetScheme(schemeName)
	if !ok {
		return fmt.Errorf("unknown shuangpin scheme %q", schemeName)
	}
	tbl, err := shuangpin.CompileScheme(s)
	if err != nil {
		return err
	}
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.composeGen++
	e.cancelPauseLocked()
	e.cfg.Scheme = s
	e.schemeTable = tbl
	if e.isComposing() {
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecodeLocked()
	}
	return nil
}

func rerankerBackendChanged(a, b config.RerankerConfig) bool {
	return a.Enabled != b.Enabled ||
		normalizeRerankerMode(a.Mode) != normalizeRerankerMode(b.Mode) ||
		a.ModelPath != b.ModelPath ||
		a.UDSSocket != b.UDSSocket ||
		a.HTTPEndpoint != b.HTTPEndpoint
}

func (e *engineImpl) ReloadConfig(cfg config.Config) error {
	if cfg.Scheme.Name == "" && len(cfg.Scheme.Initials) == 0 && len(cfg.Scheme.Finals) == 0 {
		if def, ok := config.GetScheme("ziranma"); ok {
			cfg.Scheme = def
		}
	}
	tbl, err := shuangpin.CompileScheme(cfg.Scheme)
	if err != nil {
		return err
	}

	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()

	e.stateMu.Lock()
	if e.closed {
		e.stateMu.Unlock()
		return errors.New("core: engine closed")
	}
	hasInjected := e.injectedReranker != nil
	prevRerankerCfg := e.cfg.Reranker
	e.stateMu.Unlock()

	if !hasInjected && cfg.Reranker.Enabled {
		if err := validateRerankerConfig(cfg.Reranker); err != nil {
			return err
		}
	}

	if hasInjected || !rerankerBackendChanged(prevRerankerCfg, cfg.Reranker) {
		e.stateMu.Lock()
		if e.closed {
			e.stateMu.Unlock()
			return errors.New("core: engine closed")
		}
		e.composeGen++
		e.cancelPauseLocked()
		if e.fuseWrapper != nil {
			e.fuseWrapper.Reconfigure(fuseConfigFromRerankerConfig(cfg.Reranker, !hasInjected))
		}
		e.applyReloadedConfigLocked(cfg, tbl)
		e.stateMu.Unlock()
		return nil
	}

	mustCloseFirst := prevRerankerCfg.Enabled &&
		normalizeRerankerMode(prevRerankerCfg.Mode) == config.RerankerModeCABI &&
		cfg.Reranker.Enabled &&
		normalizeRerankerMode(cfg.Reranker.Mode) == config.RerankerModeCABI

	if mustCloseFirst {
		e.stateMu.Lock()
		if e.closed {
			e.stateMu.Unlock()
			return errors.New("core: engine closed")
		}
		e.composeGen++
		e.cancelPauseLocked()
		oldCloser := e.detachOwnedRerankerLocked()
		e.cfg.Reranker.Enabled = false
		e.cfg.Reranker.Mode = config.RerankerModeNoop
		e.cfg.Reranker.ModelPath = ""
		e.stateMu.Unlock()

		if oldCloser != nil {
			_ = oldCloser.Close()
		}

		rr, owns, err := buildReranker(cfg.Reranker)
		if err != nil {
			return err
		}

		e.stateMu.Lock()
		if e.closed {
			e.stateMu.Unlock()
			if owns {
				if c, ok := rr.(io.Closer); ok {
					_ = c.Close()
				}
			}
			return errors.New("core: engine closed")
		}
		e.installOwnedRerankerLocked(rr, owns)
		e.composeGen++
		e.applyReloadedConfigLocked(cfg, tbl)
		e.stateMu.Unlock()
		return nil
	}

	// Build the new reranker before tearing down the existing one so failed builds
	// leave the working reranker and config completely intact.
	rr, owns, err := buildReranker(cfg.Reranker)
	if err != nil {
		return err
	}

	e.stateMu.Lock()
	if e.closed {
		e.stateMu.Unlock()
		if owns {
			if c, ok := rr.(io.Closer); ok {
				_ = c.Close()
			}
		}
		return errors.New("core: engine closed")
	}
	e.composeGen++
	e.cancelPauseLocked()
	oldCloser := e.detachOwnedRerankerLocked()
	e.installOwnedRerankerLocked(rr, owns)
	e.applyReloadedConfigLocked(cfg, tbl)
	e.stateMu.Unlock()

	if oldCloser != nil {
		_ = oldCloser.Close()
	}
	return nil
}

func (e *engineImpl) detachOwnedRerankerLocked() io.Closer {
	var oldCloser io.Closer
	if e.ownsFuseWrapper && e.fuseWrapper != nil {
		oldCloser = e.fuseWrapper
	} else if c, ok := e.ownedReranker.(io.Closer); ok {
		oldCloser = c
	}
	e.ownedReranker = nil
	e.fuseWrapper = nil
	e.ownsFuseWrapper = false
	e.activeReranker = reranker.NoopReranker{}
	return oldCloser
}

func (e *engineImpl) installOwnedRerankerLocked(rr reranker.Reranker, owns bool) {
	if owns {
		fr := rr.(*reranker.FuseReranker)
		e.ownedReranker = fr
		e.fuseWrapper = fr
		e.ownsFuseWrapper = true
		e.activeReranker = fr
	} else {
		e.activeReranker = rr
	}
}

func (e *engineImpl) applyReloadedConfigLocked(cfg config.Config, tbl *shuangpin.SchemeTable) {
	e.cfg = cfg
	e.schemeTable = tbl
	e.context.Reconfigure(cfg.Context)
	e.decoder.Reconfigure(cfg.Decoder)
	e.applyConfigDefaultsAndBindingsLocked()
	if !cfg.Predict.Enabled && e.predicting {
		e.clearPreeditLocked()
	}
	if e.isComposing() {
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecodeLocked()
	}
}

func (e *engineImpl) ContextSnapshot() ContextSnapshot {
	e.stateMu.Lock()
	snap := e.context.Snapshot()
	e.stateMu.Unlock()
	return ContextSnapshot{
		SurroundingText:  snap.SurroundingText,
		CursorRuneOffset: snap.CursorRuneOffset,
		RingBufferText:   snap.RingBufferText,
		EffectivePrefix:  snap.EffectivePrefix,
		Source:           ContextSource(snap.Source),
		Valid:            snap.Valid,
	}
}

func (e *engineImpl) State() EngineState {
	e.stateMu.Lock()
	st := EngineState{
		Mode:       e.mode,
		Width:      e.width,
		Punc:       e.punc,
		SchemeName: e.schemeTable.Name,
		Composing:  e.isComposing(),
		PageIndex:  e.pageIndex,
		PageSize:   e.pageSize,
	}
	e.stateMu.Unlock()
	return st
}

func (e *engineImpl) Close() error {
	e.reloadMu.Lock()
	defer e.reloadMu.Unlock()

	e.stateMu.Lock()
	if e.closed {
		e.stateMu.Unlock()
		return nil
	}
	e.composeGen++
	e.closed = true
	e.hasPauseScheduled = false
	if e.pauseScheduler != nil {
		e.pauseScheduler.Close()
	}
	toClose := e.detachOwnedRerankerLocked()
	user := e.deps.User
	e.stateMu.Unlock()

	var closeErr error
	if toClose != nil {
		closeErr = toClose.Close()
	}
	if user != nil {
		_ = user.Flush()
	}
	return closeErr
}

func (e *engineImpl) isComposing() bool {
	return len(e.rawASCII) > 0
}

func (e *engineImpl) hasActiveCandidates() bool {
	return len(e.rawASCII) > 0 || (e.predicting && len(e.candidates) > 0)
}

func (e *engineImpl) predictIcon() string {
	if e.cfg.Predict.Icon != "" {
		return e.cfg.Predict.Icon
	}
	return "✦"
}

func (e *engineImpl) shouldPredictLocked(committedText string) bool {
	if !e.cfg.Predict.Enabled || e.mode != ModeChinese || e.activeReranker == nil {
		return false
	}
	if _, ok := e.activeReranker.(reranker.NextWordPredictor); !ok {
		return false
	}
	if committedText == "" {
		return false
	}
	lastRune, _ := utf8.DecodeLastRuneInString(committedText)
	switch lastRune {
	case '。', '！', '？', '.', '!', '?', '\n', '\r', ' ':
		return false
	}
	return true
}

func (e *engineImpl) populatePredictionsLocked() {
	predictor, ok := e.activeReranker.(reranker.NextWordPredictor)
	if !ok {
		return
	}
	ctxPrefix := e.context.EffectivePrefix()
	if ctxPrefix == "" {
		return
	}
	timeoutMs := e.cfg.Reranker.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 25
	}
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	preds, err := predictor.PredictNext(ctx, ctxPrefix, 36, e.predBuf[:0])
	if err != nil || len(preds) == 0 {
		return
	}
	e.predBuf = preds

	maxCands := e.cfg.Predict.MaxCandidates
	if maxCands <= 0 {
		maxCands = 4
	}

	// Build 1-char logP map so we can compute exact conditional log P(c1 | ctx, c0) for 2-char predictions.
	charLogP := make(map[string]float64, 16)
	for _, p := range preds {
		if utf8.RuneCountInString(p.Text) == 1 {
			if prev, exists := charLogP[p.Text]; !exists || p.Score > prev {
				charLogP[p.Text] = p.Score
			}
		}
	}

	type scoredPred struct {
		text  string
		score float64
		raw   float64
		wid   uint32
		rlen  uint8
	}
	suppressedSingle := make(map[string]bool, 12)
	pool := make([]scoredPred, 0, len(preds))

	for _, p := range preds {
		rlen := utf8.RuneCountInString(p.Text)
		if rlen == 2 {
			// Validate 2-char prediction against dictionary so we never emit broken cross-word fragments.
			var wid uint32
			if e.deps.Dict != nil {
				id, found := e.deps.Dict.LookupWordID(p.Text)
				if !found {
					continue
				}
				wid = id
			}
			_, sz := utf8.DecodeRuneInString(p.Text)
			firstChar := p.Text[:sz]
			c0LP, hasC0 := charLogP[firstChar]
			condLP := p.Score - c0LP
			if hasC0 && condLP < -2.2 {
				continue
			}
			// If P(c1 | ctx, c0) > ~64% (condLP > -0.45), suppress the incomplete half-word c0 (e.g. 意 -> 意思, 喜 -> 喜欢).
			if hasC0 && condLP > -0.45 {
				suppressedSingle[firstChar] = true
			}
			pool = append(pool, scoredPred{
				text:  p.Text,
				score: p.Score + 0.35, // mild boost so complete 2-char words rank cleanly at top
				raw:   p.Score,
				wid:   wid,
				rlen:  2,
			})
		}
	}
	for _, p := range preds {
		if utf8.RuneCountInString(p.Text) != 1 {
			continue
		}
		if suppressedSingle[p.Text] {
			continue
		}
		var wid uint32
		if e.deps.Dict != nil {
			if id, found := e.deps.Dict.LookupWordID(p.Text); found {
				wid = id
			}
		}
		pool = append(pool, scoredPred{
			text:  p.Text,
			score: p.Score,
			raw:   p.Score,
			wid:   wid,
			rlen:  1,
		})
	}

	slices.SortStableFunc(pool, func(a, b scoredPred) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})

	e.activeBuf = 1 - e.activeBuf
	cands := e.candBufs[e.activeBuf][:0]
	meta := e.metaBufs[e.activeBuf][:0]
	seen := make(map[string]bool, maxCands)
	for _, sp := range pool {
		if seen[sp.text] {
			continue
		}
		seen[sp.text] = true
		cands = append(cands, Candidate{
			Text:   sp.text,
			WordID: sp.wid,
			Length: sp.rlen,
			Source: SourcePredict,
			Score:  sp.score,
			Breakdown: ScoreBreakdown{
				RerankScore: sp.raw,
				TotalScore:  sp.score,
			},
		})
		meta = append(meta, decoder.CandidateMeta{RawEnd: 0})
		if len(cands) >= maxCands {
			break
		}
	}
	e.candBufs[e.activeBuf] = cands
	e.metaBufs[e.activeBuf] = meta
	e.candidates = cands
	e.candMeta = meta
	e.pageIndex = 0
	e.cursorInPage = 0
	e.predicting = len(cands) > 0
}

func isNumpadDigit(keyval uint32) bool {
	return keyval >= 0xFFB0 && keyval <= 0xFFB9
}

func (e *engineImpl) currentPageCountLocked() int {
	start := e.pageIndex * e.pageSize
	if start < 0 || start >= len(e.candidates) {
		return 0
	}
	rem := len(e.candidates) - start
	if rem > e.pageSize {
		return e.pageSize
	}
	return rem
}

func (e *engineImpl) cancelPauseLocked() {
	if e.hasPauseScheduled && e.pauseScheduler != nil {
		e.pauseScheduler.Cancel()
		e.hasPauseScheduled = false
	}
}

func (e *engineImpl) clearPreeditLocked() {
	e.composeGen++
	e.cancelPauseLocked()
	e.predicting = false
	e.rawASCII = ""
	e.display = ""
	e.segments = e.segments[:0]
	e.candidates = e.candBufs[e.activeBuf][:0]
	e.candMeta = e.metaBufs[e.activeBuf][:0]
	e.pageIndex = 0
	e.cursorInPage = 0
}

func (e *engineImpl) resetAutoPhrase() {
	e.prevCommitText = ""
	e.prevCommitSyll = ""
	e.autoPhraseOK = false
}

func (e *engineImpl) activeCandidate() Candidate {
	abs := e.pageIndex*e.pageSize + e.cursorInPage
	if abs >= 0 && abs < len(e.candidates) {
		return e.candidates[abs]
	}
	return e.candidates[0]
}

func isValidCommitSyllableKey(syllKey, text string) bool {
	if syllKey == "" || text == "" {
		return false
	}
	wantRunes := utf8.RuneCountInString(text)
	sylls := 0
	for _, tok := range strings.Fields(syllKey) {
		// Reject incomplete consonant-only partial keys (e.g. "jin t", "n g")
		if len(tok) == 1 && tok != "a" && tok != "e" && tok != "o" {
			return false
		}
		sylls++
	}
	return sylls == wantRunes
}

func (e *engineImpl) recordCommit(cand Candidate) {
	if len(e.deletedLocal) > 0 {
		delete(e.deletedLocal, cand.SyllableKey+"\x00"+cand.Text)
	}
	if e.deps.User != nil && cand.Source != SourcePrefix && isValidCommitSyllableKey(cand.SyllableKey, cand.Text) {
		_ = e.deps.User.RecordCommit(cand.Text, cand.SyllableKey, cand.Length > 1)
		if e.cfg.Keymap.AutoCreatePhrase && e.autoPhraseOK && e.prevCommitText != "" && e.prevCommitSyll != "" {
			combinedRunes := utf8.RuneCountInString(e.prevCommitText) + utf8.RuneCountInString(cand.Text)
			maxLen := e.cfg.Decoder.MaxWordLen
			if maxLen <= 0 {
				maxLen = 8
			}
			if combinedRunes >= 2 && combinedRunes <= maxLen {
				phraseText := e.prevCommitText + cand.Text
				phraseSyll := e.prevCommitSyll + " " + cand.SyllableKey
				_ = e.deps.User.RecordCommit(phraseText, phraseSyll, true)
				e.prevCommitText = phraseText
				e.prevCommitSyll = phraseSyll
			} else {
				e.prevCommitText = cand.Text
				e.prevCommitSyll = cand.SyllableKey
			}
		} else if e.cfg.Keymap.AutoCreatePhrase {
			e.prevCommitText = cand.Text
			e.prevCommitSyll = cand.SyllableKey
			e.autoPhraseOK = true
		}
	} else {
		e.resetAutoPhrase()
	}
	e.context.AppendCommitted(cand.Text)
}

func (e *engineImpl) rerankerActiveLocked() bool {
	return e.cfg.Reranker.Enabled && e.activeReranker != nil && e.activeReranker.Name() != "noop"
}

func (e *engineImpl) isPauseModeLocked() bool {
	return normalizeTriggerMode(e.cfg.Reranker.TriggerMode) == config.TriggerPause
}

func (e *engineImpl) redecodeLocked() {
	if e.rawASCII == "" {
		e.clearPreeditLocked()
		return
	}
	e.composeGen++
	e.cancelPauseLocked()

	ctxPrefix := e.context.EffectivePrefix()
	var dictSrc decoder.DictSource
	if e.dictBridge != nil {
		dictSrc = e.dictBridge
	}
	var userSrc decoder.UserSource
	if e.userBridge != nil {
		userSrc = e.userBridge
	}
	res := e.decoder.Decode(e.rawASCII, ctxPrefix, e.schemeTable, dictSrc, userSrc)

	e.display = res.Display
	e.segments = e.segments[:0]
	for i := range res.Segments {
		s := res.Segments[i]
		e.segments = append(e.segments, Segment{
			RawCode:    s.RawCode,
			RawLen:     s.RawLen,
			SyllableID: s.SyllableID,
			Syllable:   s.Syllable,
			Start:      s.Start,
			End:        s.End,
			IsPartial:  s.IsPartial,
		})
	}
	dc, hasDC := e.deps.User.(deleteChecker)

	e.activeBuf = 1 - e.activeBuf
	cands := e.candBufs[e.activeBuf][:0]
	meta := e.metaBufs[e.activeBuf][:0]
	for i := range res.Candidates {
		c := res.Candidates[i]
		if hasDC && dc.IsDeleted(c.Text, c.SyllableKey) {
			continue
		}
		if len(e.deletedLocal) > 0 && e.deletedLocal[c.SyllableKey+"\x00"+c.Text] {
			continue
		}
		cands = append(cands, Candidate{
			Text:        c.Text,
			SyllableKey: c.SyllableKey,
			WordID:      c.WordID,
			Length:      c.Length,
			Source:      CandidateSource(c.Source),
			Score:       c.Score,
			Breakdown: ScoreBreakdown{
				LMScore:         c.Breakdown.LMScore,
				WordFreqScore:   c.Breakdown.WordFreqScore,
				UserFreqScore:   c.Breakdown.UserFreqScore,
				BigramScore:     c.Breakdown.BigramScore,
				LengthPenalty:   c.Breakdown.LengthPenalty,
				ExactMatchBonus: c.Breakdown.ExactMatchBonus,
				RerankScore:     c.Breakdown.RerankScore,
				TotalScore:      c.Breakdown.TotalScore,
			},
		})
		meta = append(meta, res.Meta[i])
	}
	e.candBufs[e.activeBuf] = cands
	e.metaBufs[e.activeBuf] = meta
	e.candidates = cands
	e.candMeta = meta

	// Optional Reranker + score fusion (skipped with 0 allocs when disabled or noop).
	if e.rerankerActiveLocked() && len(e.candidates) > 0 {
		if e.isPauseModeLocked() {
			delayMs := e.cfg.Reranker.PauseDelayMs
			if delayMs <= 0 {
				delayMs = 80
			}
			e.hasPauseScheduled = true
			e.pauseScheduler.Schedule(e.composeGen, time.Duration(delayMs)*time.Millisecond, e.runPauseRerank)
		} else {
			e.applyRerankerSyncLocked(ctxPrefix)
		}
	}
}

func hasWholeTwoCharWord(cands []Candidate, topK int, numSegs int) bool {
	if numSegs != 2 {
		return false
	}
	for i := 0; i < topK && i < len(cands); i++ {
		c := cands[i]
		if c.Length == 2 && (c.Source == SourceDict || c.Source == SourceUser) {
			return true
		}
	}
	return false
}

func (e *engineImpl) applyRerankerSyncLocked(ctxPrefix string) {
	topK := e.cfg.Reranker.TopK
	if topK <= 0 || topK > len(e.candidates) {
		topK = len(e.candidates)
	}
	protectWhole2Char := hasWholeTwoCharWord(e.candidates, topK, len(e.segments))
	e.rerankCands = e.rerankCands[:0]
	for i := 0; i < topK; i++ {
		if i < len(e.candMeta) && e.candMeta[i].RareReading {
			continue
		}
		c := e.candidates[i]
		if protectWhole2Char && c.Length == 2 && c.Source == SourceSentence {
			continue
		}
		e.rerankCands = append(e.rerankCands, reranker.RerankCandidate{
			Index:       i,
			Text:        c.Text,
			SyllableKey: c.SyllableKey,
			BaseScore:   c.Score,
			LMScore:     c.Breakdown.LMScore,
			UserScore:   c.Breakdown.UserFreqScore,
		})
	}
	if len(e.rerankCands) == 0 {
		return
	}
	var topSyll string
	if len(e.candidates) > 0 {
		topSyll = e.candidates[0].SyllableKey
	}
	req := reranker.RerankRequest{
		ContextPrefix: ctxPrefix,
		RawInput:      e.rawASCII,
		SyllableKey:   topSyll,
		Candidates:    e.rerankCands,
		TopK:          topK,
	}

	timeoutMs := e.cfg.Reranker.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 10
	}
	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	scores, err := e.activeReranker.Rerank(ctx, req, e.rerankScores[:0])
	if err != nil {
		return
	}
	e.rerankScores = scores

	weights := reranker.FusionWeights{
		BaseWeight:   e.cfg.Reranker.BaseWeight,
		RerankWeight: e.cfg.Reranker.RerankWeight,
	}
	e.fusedScores, e.candRank = applyRerankFusion(
		e.candidates,
		e.candMeta,
		e.rerankCands,
		scores,
		weights,
		topK,
		len(e.rawASCII),
		protectWhole2Char,
		e.fusedScores[:0],
		e.candRank[:0],
	)
}

func (e *engineImpl) runPauseRerank(gen uint64) {
	e.stateMu.Lock()
	if e.closed || !e.isComposing() || gen != e.composeGen || !e.rerankerActiveLocked() || !e.isPauseModeLocked() || len(e.candidates) == 0 {
		e.stateMu.Unlock()
		return
	}
	e.hasPauseScheduled = false

	rr := e.activeReranker
	ctxPrefix := e.context.EffectivePrefix()
	rawASCII := e.rawASCII
	topK := e.cfg.Reranker.TopK
	if topK <= 0 || topK > len(e.candidates) {
		topK = len(e.candidates)
	}
	protectWhole2Char := hasWholeTwoCharWord(e.candidates, topK, len(e.segments))
	topSyll := e.candidates[0].SyllableKey
	reqCands := make([]reranker.RerankCandidate, 0, topK)
	for i := 0; i < topK; i++ {
		if i < len(e.candMeta) && e.candMeta[i].RareReading {
			continue
		}
		c := e.candidates[i]
		if protectWhole2Char && c.Length == 2 && c.Source == SourceSentence {
			continue
		}
		reqCands = append(reqCands, reranker.RerankCandidate{
			Index:       i,
			Text:        c.Text,
			SyllableKey: c.SyllableKey,
			BaseScore:   c.Score,
			LMScore:     c.Breakdown.LMScore,
			UserScore:   c.Breakdown.UserFreqScore,
		})
	}
	if len(reqCands) == 0 {
		e.stateMu.Unlock()
		return
	}
	timeoutMs := e.cfg.Reranker.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 10
	}
	e.stateMu.Unlock()

	ctx, cancel := stdctx.WithTimeout(stdctx.Background(), time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	req := reranker.RerankRequest{
		ContextPrefix: ctxPrefix,
		RawInput:      rawASCII,
		SyllableKey:   topSyll,
		Candidates:    reqCands,
		TopK:          topK,
	}
	scores, err := rr.Rerank(ctx, req, nil)
	if err != nil {
		return
	}

	e.stateMu.Lock()
	if e.closed || !e.isComposing() || gen != e.composeGen || e.rawASCII != rawASCII || !e.rerankerActiveLocked() || !e.isPauseModeLocked() || len(e.candidates) < topK {
		e.stateMu.Unlock()
		return
	}

	nextBuf := 1 - e.activeBuf
	n := len(e.candidates)
	if cap(e.candBufs[nextBuf]) < n {
		e.candBufs[nextBuf] = make([]Candidate, n)
	} else {
		e.candBufs[nextBuf] = e.candBufs[nextBuf][:n]
	}
	if cap(e.metaBufs[nextBuf]) < len(e.candMeta) {
		e.metaBufs[nextBuf] = make([]decoder.CandidateMeta, len(e.candMeta))
	} else {
		e.metaBufs[nextBuf] = e.metaBufs[nextBuf][:len(e.candMeta)]
	}
	dstCands := e.candBufs[nextBuf]
	dstMeta := e.metaBufs[nextBuf]
	copy(dstCands, e.candidates)
	copy(dstMeta, e.candMeta)

	weights := reranker.FusionWeights{
		BaseWeight:   e.cfg.Reranker.BaseWeight,
		RerankWeight: e.cfg.Reranker.RerankWeight,
	}
	e.fusedScores, e.candRank = applyRerankFusion(
		dstCands,
		dstMeta,
		reqCands,
		scores,
		weights,
		topK,
		len(rawASCII),
		protectWhole2Char,
		e.fusedScores[:0],
		e.candRank[:0],
	)

	e.activeBuf = nextBuf
	e.candidates = dstCands
	e.candMeta = dstMeta

	cb := e.onAsyncUpdate
	var act Action
	if cb != nil {
		act = e.makeUpdateActionLocked()
		act.Candidates = slices.Clone(e.candidates)
		act.Preedit.Segments = slices.Clone(e.segments)
	}
	e.stateMu.Unlock()

	if cb != nil {
		cb(act)
	}
}

func applyRerankFusion(
	cands []Candidate,
	meta []decoder.CandidateMeta,
	reqCands []reranker.RerankCandidate,
	scores []reranker.RerankScore,
	weights reranker.FusionWeights,
	topK int,
	fullLen int,
	protectWhole2Char bool,
	fusedBuf []reranker.RerankScore,
	rankBuf []int,
) ([]reranker.RerankScore, []int) {
	minRaw := 0.0
	for i := range scores {
		if math.IsNaN(scores[i].Score) || math.IsInf(scores[i].Score, 0) {
			return fusedBuf, rankBuf
		}
		if scores[i].Score < minRaw {
			minRaw = scores[i].Score
		}
	}

	fused := reranker.FuseScores(reqCands, scores, weights, fusedBuf[:0])

	for i := 0; i < topK; i++ {
		cands[i].AIPromoted = false
		var rawRerank float64
		if (i < len(meta) && meta[i].RareReading) || (protectWhole2Char && cands[i].Length == 2 && cands[i].Source == SourceSentence) {
			rawRerank = minRaw
		} else if i < len(scores) && scores[i].Index == i {
			rawRerank = scores[i].Score
		} else {
			for _, s := range scores {
				if s.Index == i {
					rawRerank = s.Score
					break
				}
			}
		}
		total := weights.BaseWeight*cands[i].Score + weights.RerankWeight*rawRerank
		cands[i].Breakdown.RerankScore = weights.RerankWeight * rawRerank
		cands[i].Breakdown.TotalScore = total
		cands[i].Score = total
	}

	if topK > 1 {
		rankBuf = rankBuf[:0]
		for i := 0; i < topK; i++ {
			rankBuf = append(rankBuf, i)
		}
		slices.SortStableFunc(rankBuf, func(a, b int) int {
			if fullLen > 0 && a < len(meta) && b < len(meta) {
				fullA := meta[a].RawEnd == fullLen
				fullB := meta[b].RawEnd == fullLen
				if fullA != fullB {
					if fullA {
						return -1
					}
					return 1
				}
			}
			if protectWhole2Char {
				spliceA := cands[a].Length == 2 && cands[a].Source == SourceSentence
				spliceB := cands[b].Length == 2 && cands[b].Source == SourceSentence
				if spliceA != spliceB {
					if spliceA {
						return 1
					}
					return -1
				}
			}
			if cands[a].Score > cands[b].Score {
				return -1
			}
			if cands[a].Score < cands[b].Score {
				return 1
			}
			return 0
		})
		var tmpC [64]Candidate
		var tmpM [64]decoder.CandidateMeta
		if topK <= len(tmpC) {
			copy(tmpC[:topK], cands[:topK])
			copy(tmpM[:topK], meta[:topK])
			for i := 0; i < topK; i++ {
				origIdx := rankBuf[i]
				c := tmpC[origIdx]
				c.AIPromoted = (i < origIdx) && (c.Breakdown.RerankScore > 0)
				cands[i] = c
				meta[i] = tmpM[origIdx]
			}
		} else {
			dynC := make([]Candidate, topK)
			dynM := make([]decoder.CandidateMeta, topK)
			copy(dynC, cands[:topK])
			copy(dynM, meta[:topK])
			for i := 0; i < topK; i++ {
				origIdx := rankBuf[i]
				c := dynC[origIdx]
				c.AIPromoted = (i < origIdx) && (c.Breakdown.RerankScore > 0)
				cands[i] = c
				meta[i] = dynM[origIdx]
			}
		}
	}
	return fused, rankBuf
}

func (e *engineImpl) currentPreeditLocked() Preedit {
	return Preedit{
		RawASCII:  e.rawASCII,
		Display:   e.display,
		CursorPos: len(e.rawASCII),
		Segments:  e.segments,
	}
}

func (e *engineImpl) makeNoneActionLocked() Action {
	var aux string
	if e.predicting && len(e.candidates) > 0 {
		aux = e.predictIcon()
	}
	return Action{
		Type:            ActionNone,
		Handled:         false,
		Preedit:         e.currentPreeditLocked(),
		Candidates:      e.candidates,
		PageIndex:       e.pageIndex,
		PageSize:        e.pageSize,
		TotalCandidates: len(e.candidates),
		CursorInPage:    e.cursorInPage,
		Mode:            e.mode,
		Width:           e.width,
		Punc:            e.punc,
		AuxText:         aux,
		ComposeGen:      e.composeGen,
	}
}

func (e *engineImpl) makeForwardActionLocked() Action {
	act := e.makeNoneActionLocked()
	act.Type = ActionForward
	return act
}

func (e *engineImpl) makeUpdateActionLocked() Action {
	act := e.makeNoneActionLocked()
	act.Type = ActionUpdate
	act.Handled = true
	return act
}

func (e *engineImpl) makeCommitActionLocked(text string) Action {
	act := e.makeNoneActionLocked()
	act.Type = ActionCommit
	act.Handled = true
	act.CommitText = text
	return act
}

func (e *engineImpl) makeModeChangedActionLocked() Action {
	act := e.makeNoneActionLocked()
	act.Type = ActionModeChanged
	act.Handled = true
	return act
}

func (e *engineImpl) hasShiftSingleTapBinding(canonName string) bool {
	for _, b := range e.toggleCNENBinds {
		if b.canonName == canonName && !b.ctrl && !b.alt && !b.super {
			return true
		}
	}
	return false
}

func normalizeKeyEvent(ev KeyEvent) normalizedKey {
	nk := normalizedKey{
		keyval:    ev.Keyval,
		char:      ev.Char,
		mods:      ev.Modifiers,
		isRelease: ev.IsRelease || (ev.Modifiers&ModRelease) != 0,
	}

	if ev.Name != "" {
		b, ok := parseBinding(ev.Name)
		if ok {
			if b.ctrl {
				nk.mods |= ModControl
			}
			if b.alt {
				nk.mods |= ModAlt
			}
			if b.super {
				nk.mods |= ModSuper
			}
			if b.shift {
				nk.mods |= ModShift
			}
			if nk.keyval == 0 {
				nk.keyval = b.keyval
			}
			if nk.canonName == "" {
				nk.canonName = b.canonName
			}
			if nk.char == 0 && b.keyval >= 0x20 && b.keyval <= 0x7E {
				nk.char = rune(b.keyval)
			}
		}
	}

	// Normalize X11 numpad digits/operators
	if nk.keyval >= 0xFFB0 && nk.keyval <= 0xFFB9 {
		nk.keyval = '0' + (nk.keyval - 0xFFB0)
	}
	if nk.keyval == keysymKPEnter {
		nk.keyval = keysymReturn
	}
	if nk.keyval == keysymKPDelete {
		nk.keyval = keysymDelete
	}

	if nk.char == 0 && nk.keyval >= 0x20 && nk.keyval <= 0x7E {
		nk.char = rune(nk.keyval)
	}
	if nk.keyval == 0 && nk.char >= 0x20 && nk.char <= 0x7E {
		nk.keyval = uint32(nk.char)
	}

	if nk.canonName == "" {
		nk.canonName = keyvalToCanonName(nk.keyval)
	}
	return nk
}

func keyvalToCanonName(kv uint32) string {
	switch kv {
	case keysymBackSpace:
		return "BackSpace"
	case keysymTab:
		return "Tab"
	case keysymReturn:
		return "Return"
	case keysymEscape:
		return "Escape"
	case keysymHome:
		return "Home"
	case keysymLeft:
		return "Left"
	case keysymUp:
		return "Up"
	case keysymRight:
		return "Right"
	case keysymDown:
		return "Down"
	case keysymPageUp:
		return "Page_Up"
	case keysymPageDown:
		return "Page_Down"
	case keysymEnd:
		return "End"
	case keysymDelete:
		return "Delete"
	case keysymShiftL:
		return "Shift_L"
	case keysymShiftR:
		return "Shift_R"
	case keysymControlL:
		return "Control_L"
	case keysymControlR:
		return "Control_R"
	case keysymCapsLock:
		return "Caps_Lock"
	case keysymAltL:
		return "Alt_L"
	case keysymAltR:
		return "Alt_R"
	case keysymSuperL:
		return "Super_L"
	case keysymSuperR:
		return "Super_R"
	case ' ':
		return "space"
	case '-':
		return "minus"
	case '=':
		return "equal"
	case '.':
		return "period"
	}
	if kv >= 0x21 && kv <= 0x7E {
		return string(rune(kv))
	}
	return ""
}

func parseBindings(list []string) []keyBinding {
	out := make([]keyBinding, 0, len(list))
	for _, s := range list {
		if b, ok := parseBinding(s); ok {
			out = append(out, b)
		}
	}
	return out
}

func parseBinding(s string) (keyBinding, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return keyBinding{}, false
	}
	var b keyBinding
	parts := strings.Split(s, "+")
	base := parts[len(parts)-1]
	for _, mod := range parts[:len(parts)-1] {
		switch strings.ToLower(strings.TrimSpace(mod)) {
		case "ctrl", "control":
			b.ctrl = true
		case "alt", "mod1":
			b.alt = true
		case "super", "meta", "mod4":
			b.super = true
		case "shift":
			b.shift = true
		}
	}

	baseTrim := strings.TrimSpace(base)
	switch strings.ToLower(baseTrim) {
	case "shift_l":
		b.keyval = keysymShiftL
		b.canonName = "Shift_L"
	case "shift_r":
		b.keyval = keysymShiftR
		b.canonName = "Shift_R"
	case "control_l":
		b.keyval = keysymControlL
		b.canonName = "Control_L"
	case "control_r":
		b.keyval = keysymControlR
		b.canonName = "Control_R"
	case "space":
		b.keyval = ' '
		b.canonName = "space"
	case "backspace":
		b.keyval = keysymBackSpace
		b.canonName = "BackSpace"
	case "tab":
		b.keyval = keysymTab
		b.canonName = "Tab"
	case "return", "enter":
		b.keyval = keysymReturn
		b.canonName = "Return"
	case "escape", "esc":
		b.keyval = keysymEscape
		b.canonName = "Escape"
	case "delete", "del":
		b.keyval = keysymDelete
		b.canonName = "Delete"
	case "home":
		b.keyval = keysymHome
		b.canonName = "Home"
	case "left":
		b.keyval = keysymLeft
		b.canonName = "Left"
	case "up":
		b.keyval = keysymUp
		b.canonName = "Up"
	case "right":
		b.keyval = keysymRight
		b.canonName = "Right"
	case "down":
		b.keyval = keysymDown
		b.canonName = "Down"
	case "page_up", "pageup", "prior":
		b.keyval = keysymPageUp
		b.canonName = "Page_Up"
	case "page_down", "pagedown", "next":
		b.keyval = keysymPageDown
		b.canonName = "Page_Down"
	case "end":
		b.keyval = keysymEnd
		b.canonName = "End"
	case "minus":
		b.keyval = '-'
		b.canonName = "minus"
	case "equal":
		b.keyval = '='
		b.canonName = "equal"
	case "period":
		b.keyval = '.'
		b.canonName = "period"
	case "comma":
		b.keyval = ','
		b.canonName = ","
	case "semicolon":
		b.keyval = ';'
		b.canonName = ";"
	case "apostrophe":
		b.keyval = '\''
		b.canonName = "'"
	default:
		if len(baseTrim) == 1 && baseTrim[0] >= 0x20 && baseTrim[0] <= 0x7E {
			b.keyval = uint32(baseTrim[0])
			b.canonName = keyvalToCanonName(b.keyval)
		} else {
			b.canonName = baseTrim
		}
	}
	return b, true
}

func matchesAnyBinding(nk normalizedKey, binds []keyBinding) bool {
	for i := range binds {
		if matchesBinding(nk, binds[i]) {
			return true
		}
	}
	return false
}

func matchesBinding(nk normalizedKey, b keyBinding) bool {
	if (b.canonName == "Shift_L" || b.canonName == "Shift_R") && !b.ctrl && !b.alt && !b.super && !b.shift {
		// Handled via single-tap release detector in ProcessKey.
		return false
	}
	ctrl := (nk.mods & ModControl) != 0
	alt := (nk.mods & ModAlt) != 0
	super := (nk.mods & ModSuper) != 0
	shift := (nk.mods & ModShift) != 0
	if ctrl != b.ctrl || alt != b.alt || super != b.super || shift != b.shift {
		return false
	}
	if b.keyval != 0 && nk.keyval != 0 {
		// Case-insensitive match when Ctrl/Alt/Super modifier is held
		if (b.ctrl || b.alt || b.super) && isASCIIAlpha(b.keyval) && isASCIIAlpha(nk.keyval) {
			return toLowerASCII(b.keyval) == toLowerASCII(nk.keyval)
		}
		return nk.keyval == b.keyval
	}
	return b.canonName != "" && nk.canonName == b.canonName
}

func (e *engineImpl) isCommitKey(nk normalizedKey) bool {
	if !e.hasCommitBind {
		return nk.keyval == ' '
	}
	return matchesBinding(nk, e.commitBind)
}

func isModifierKeyval(kv uint32) bool {
	switch kv {
	case keysymShiftL, keysymShiftR, keysymControlL, keysymControlR, keysymCapsLock, keysymAltL, keysymAltR, keysymSuperL, keysymSuperR:
		return true
	}
	return false
}

func isASCIIAlpha(kv uint32) bool {
	return (kv >= 'a' && kv <= 'z') || (kv >= 'A' && kv <= 'Z')
}

func toLowerASCII(kv uint32) uint32 {
	if kv >= 'A' && kv <= 'Z' {
		return kv + ('a' - 'A')
	}
	return kv
}

func toFullWidth(b byte) string {
	if b >= 0x21 && b <= 0x7E {
		return string(rune(0xFF01) + rune(b-0x21))
	}
	return string(b)
}

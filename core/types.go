package core

type InputMode uint8

const (
	ModeChinese InputMode = iota
	ModeEnglish
)

type WidthMode uint8

const (
	WidthHalf WidthMode = iota
	WidthFull
)

type PuncMode uint8

const (
	PuncChinese PuncMode = iota
	PuncEnglish
)

// Modifier bitmasks aligned with IBus/X11 (ibustypes.h).
const (
	ModShift   uint32 = 1 << 0
	ModLock    uint32 = 1 << 1
	ModControl uint32 = 1 << 2
	ModAlt     uint32 = 1 << 3
	ModSuper   uint32 = 1 << 26
	ModRelease uint32 = 1 << 30
)

type KeyEvent struct {
	Keyval    uint32 // X11/IBus keysym (e.g., 'a', 0xFF08 BackSpace, 0xFF0D Return, 0xFFE1 Shift_L)
	Keycode   uint32
	Modifiers uint32 // bitmask of Mod*
	IsRelease bool
	Char      rune   // optional printable rune ('a'..'z', ';', etc.)
	Name      string // optional symbolic key name for CLI/tests (e.g. "Shift_L", "Ctrl+Space")
}

type Segment struct {
	RawCode    [2]byte // 1 or 2 ASCII Shuangpin chars
	RawLen     uint8   // 1 or 2
	SyllableID uint16  // canonical dictionary syllable ID (0 = wildcard/unresolved)
	Syllable   string  // canonical pinyin (e.g. "shuang", "ai")
	Start      int     // byte offset in RawASCII
	End        int     // byte end offset in RawASCII
	IsPartial  bool    // true if single-key initial shortcut
}

type ScoreBreakdown struct {
	LMScore         float64 `json:"lm_score"`
	WordFreqScore   float64 `json:"word_freq_score"`
	UserFreqScore   float64 `json:"user_freq_score"`
	BigramScore     float64 `json:"bigram_score"`
	LengthPenalty   float64 `json:"length_penalty"`
	ExactMatchBonus float64 `json:"exact_match_bonus"`
	RerankScore     float64 `json:"rerank_score"`
	TotalScore      float64 `json:"total_score"`
}

type CandidateSource uint8

const (
	SourceDict CandidateSource = iota
	SourceUser
	SourceSentence
	SourcePrefix
	SourcePredict
)

type Candidate struct {
	Text        string          `json:"text"`
	SyllableKey string          `json:"syllable_key"` // space-joined syllables, e.g. "shuang pin"
	WordID      uint32          `json:"word_id"`      // dict word ID (0 if user/composed)
	Length      uint8           `json:"length"`       // rune count
	Source      CandidateSource `json:"source"`
	AIPromoted  bool            `json:"ai_promoted,omitempty"` // true when AI reranker promoted this candidate's rank
	Score       float64         `json:"score"`
	Breakdown   ScoreBreakdown  `json:"breakdown"`
}

type Preedit struct {
	RawASCII  string    `json:"raw_ascii"`
	Display   string    `json:"display"` // syllable-segmented display (e.g. "shuang'pin" or "双拼")
	CursorPos int       `json:"cursor_pos"`
	Segments  []Segment `json:"segments"`
}

type ActionType uint8

const (
	ActionNone ActionType = iota
	ActionForward
	ActionUpdate
	ActionCommit
	ActionCommitAndForward
	ActionModeChanged
)

type Action struct {
	Type            ActionType  `json:"type"`
	Handled         bool        `json:"handled"`
	CommitText      string      `json:"commit_text"`
	Preedit         Preedit     `json:"preedit"`
	Candidates      []Candidate `json:"candidates"` // full list up to MaxCandidates; frontend pages by PageIndex/PageSize
	PageIndex       int         `json:"page_index"`
	PageSize        int         `json:"page_size"`
	TotalCandidates int         `json:"total_candidates"`
	CursorInPage    int         `json:"cursor_in_page"`
	Mode            InputMode   `json:"mode"`
	Width           WidthMode   `json:"width"`
	Punc            PuncMode    `json:"punc"`
	AuxText         string      `json:"aux_text"`
	StatusMessage   string      `json:"status_message"`
	ComposeGen      uint64      `json:"-"`
}

type ContextSource uint8

const (
	ContextNone ContextSource = iota
	ContextSurrounding
	ContextRingBuffer
)

type ContextSnapshot struct {
	SurroundingText  string        `json:"surrounding_text"`
	CursorRuneOffset int           `json:"cursor_rune_offset"`
	RingBufferText   string        `json:"ring_buffer_text"`
	EffectivePrefix  string        `json:"effective_prefix"` // text immediately preceding cursor
	Source           ContextSource `json:"source"`
	Valid            bool          `json:"valid"`
}

type EngineState struct {
	Mode       InputMode `json:"mode"`
	Width      WidthMode `json:"width"`
	Punc       PuncMode  `json:"punc"`
	SchemeName string    `json:"scheme_name"`
	Composing  bool      `json:"composing"`
	PageIndex  int       `json:"page_index"`
	PageSize   int       `json:"page_size"`
}

// DictEntry is a value type returned into preallocated slices by Dictionary.
type DictEntry struct {
	Text      string
	WordID    uint32
	SyllCount uint8
	LogProb   float32
	Flags     uint8
}

type DictStats struct {
	SyllableCount uint32
	WordCount     uint32
	EntryCount    uint32
	BigramCount   uint32
	FileBytes     int64
	LoadTimeNs    int64
}

// UserEntry is a value type returned into preallocated slices by UserDict.
type UserEntry struct {
	Text        string
	SyllableKey string
	Freq        uint32
	LastUsed    int64 // unix seconds
	IsPhrase    bool
}

type UserDictStats struct {
	EntryCount int
	WALBytes   int64
}

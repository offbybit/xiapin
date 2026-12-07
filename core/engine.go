package core

import (
	"shuangpin/config"
	"shuangpin/core/reranker"
)

type Dictionary interface {
	SyllableID(pinyin string) (uint16, bool)
	SyllableName(id uint16) string
	// LookupExact appends up to limit matches for exact syllable sequence into dst.
	LookupExact(syllables []uint16, limit int, dst []DictEntry) []DictEntry
	// LookupPrefix appends up to limit matches where last syllable matches prefix or single-key initial.
	LookupPrefix(syllables []uint16, partialPrefix string, limit int, dst []DictEntry) []DictEntry
	LookupUnigram(wordID uint32) (logProb float32, ok bool)
	LookupBigram(prevWordID, wordID uint32) (logProb float32, ok bool)
	LookupWordID(text string) (uint32, bool)
	Stats() DictStats
	Close() error
}

type UserDict interface {
	Lookup(syllableKey string, limit int, dst []UserEntry) []UserEntry
	LookupPrefix(prefixKey string, limit int, dst []UserEntry) []UserEntry
	RecordCommit(text string, syllableKey string, isAutoPhrase bool) error
	DeleteWord(text string, syllableKey string) error
	Flush() error
	Stats() UserDictStats
	Close() error
}

type EngineDeps struct {
	Dict          Dictionary
	User          UserDict
	Reranker      reranker.Reranker // nil allowed; defaults to noop reranker
	OnAsyncUpdate func(Action)      // optional callback invoked when pause-mode async rerank completes
}

// AsyncUpdateNotifier is an optional interface implemented by engines supporting
// asynchronous candidate rerank updates (e.g., pause trigger mode).
type AsyncUpdateNotifier interface {
	SetAsyncUpdateHandler(fn func(Action))
}

// ComposeGenProvider is an optional interface exposing a monotonic composition generation
// counter used by frontends to discard stale asynchronous updates.
type ComposeGenProvider interface {
	ComposeGen() uint64
}

type Engine interface {
	ProcessKey(ev KeyEvent) Action
	SelectCandidate(index int) Action // 0-based index within current page
	SelectAbsolute(index int) Action  // 0-based index in full candidate list
	PageUp() Action
	PageDown() Action
	CursorUp() Action
	CursorDown() Action
	DeleteSelectedUserWord(index int) Action
	CommitRaw() Action
	Reset() Action
	FocusIn(clientID string)
	FocusOut(clientID string)
	SetSurroundingText(text string, cursorPos int, anchorPos int)
	SetMode(mode InputMode) Action
	ToggleMode() Action
	TogglePunc() Action
	ToggleWidth() Action
	SetScheme(schemeName string) error
	ReloadConfig(cfg config.Config) error
	ContextSnapshot() ContextSnapshot
	State() EngineState
	Close() error
}

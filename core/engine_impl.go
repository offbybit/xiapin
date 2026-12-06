package core

import (
	stdctx "context"
	"fmt"
	"slices"
	"strings"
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

	shiftPressedAlone bool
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

	// Reusable reranker buffers
	rerankCands  []reranker.RerankCandidate
	rerankScores []reranker.RerankScore
	fusedScores  []reranker.RerankScore
	candRank     []int

	dictBridge *dictBridge
	userBridge *userBridge

	deletedLocal map[string]bool
}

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
	if deps.Reranker == nil {
		deps.Reranker = reranker.NoopReranker{}
	}

	var db *dictBridge
	if deps.Dict != nil {
		db = &dictBridge{dict: deps.Dict, buf: make([]DictEntry, 0, 64)}
	}
	var ub *userBridge
	if deps.User != nil {
		ub = &userBridge{user: deps.User, buf: make([]UserEntry, 0, 32)}
	}

	e := &engineImpl{
		cfg:          cfg,
		deps:         deps,
		schemeTable:  tbl,
		decoder:      decoder.NewDecoder(cfg.Decoder),
		context:      context.NewTracker(cfg.Context),
		mode:         ModeChinese,
		width:        WidthHalf,
		punc:         PuncChinese,
		puncMap:      config.DefaultPunctuationMap(),
		rerankCands:  make([]reranker.RerankCandidate, 0, 32),
		rerankScores: make([]reranker.RerankScore, 0, 32),
		fusedScores:  make([]reranker.RerankScore, 0, 32),
		candRank:     make([]int, 0, 32),
		dictBridge:   db,
		userBridge:   ub,
	}
	e.applyConfigDefaultsAndBindings()
	return e, nil
}

func (e *engineImpl) applyConfigDefaultsAndBindings() {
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
		e.cfg.Keymap.ToggleCNEN = []string{"Shift_L", "Ctrl+Space"}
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

	// 1. Shift_L single-tap CN/EN toggle state tracking.
	if nk.canonName == "Shift_L" {
		if !nk.isRelease {
			if (nk.mods & ^(ModShift | ModLock)) == 0 {
				e.shiftPressedAlone = true
			} else {
				e.shiftPressedAlone = false
			}
			return e.makeForwardAction()
		}
		triggered := e.shiftPressedAlone &&
			(nk.mods&^(ModShift|ModRelease|ModLock)) == 0 &&
			e.hasShiftLSingleTapBinding()
		e.shiftPressedAlone = false
		if triggered {
			return e.ToggleMode()
		}
		return e.makeNoneAction()
	}

	// Ignore key release events for all other keys.
	if nk.isRelease {
		return e.makeNoneAction()
	}

	// Any other key press cancels Shift_L single-tap detection.
	e.shiftPressedAlone = false

	// Ignore pure modifier presses so they don't disturb composition or context.
	if isModifierKeyval(nk.keyval) {
		return e.makeForwardAction()
	}

	// 2. Global hotkeys.
	if matchesAnyBinding(nk, e.toggleCNENBinds) {
		return e.ToggleMode()
	}
	if e.hasTogglePunc && matchesBinding(nk, e.togglePuncBind) {
		return e.TogglePunc()
	}
	if e.hasToggleWidth && matchesBinding(nk, e.toggleWidthBind) {
		return e.ToggleWidth()
	}
	if e.hasReloadBind && matchesBinding(nk, e.reloadBind) {
		if e.cfg.Paths.ConfigPath != "" {
			if loaded, err := config.LoadConfig(e.cfg.Paths.ConfigPath); err == nil {
				if err := e.ReloadConfig(loaded); err == nil {
					act := e.makeModeChangedAction()
					act.StatusMessage = "配置已重新加载"
					return act
				}
			}
		}
		act := e.makeModeChangedAction()
		act.StatusMessage = "配置重载完成"
		return act
	}
	if matchesAnyBinding(nk, e.deleteWordBinds) {
		if e.isComposing() && len(e.candidates) > 0 {
			return e.DeleteSelectedUserWord(-1)
		}
		return e.makeForwardAction()
	}

	// 3. Pass through any remaining Ctrl/Alt/Super chords.
	if (nk.mods & (ModControl | ModAlt | ModSuper)) != 0 {
		return e.makeForwardAction()
	}

	// 4. English Mode handling.
	if e.mode == ModeEnglish {
		return e.processEnglishMode(nk)
	}

	// 5. Chinese Mode handling.
	return e.processChineseMode(nk)
}

func (e *engineImpl) processEnglishMode(nk normalizedKey) Action {
	switch nk.keyval {
	case keysymBackSpace:
		e.context.PopRune()
		e.resetAutoPhrase()
		return e.makeForwardAction()
	case keysymReturn, keysymKPEnter, keysymLeft, keysymRight, keysymUp, keysymDown, keysymHome, keysymEnd, keysymPageUp, keysymPageDown:
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardAction()
	}
	if e.width == WidthFull {
		if nk.char == ' ' {
			e.context.AppendCommitted("\u3000")
			e.resetAutoPhrase()
			return e.makeCommitAction("\u3000")
		}
		if nk.char >= 0x21 && nk.char <= 0x7E {
			fw := toFullWidth(byte(nk.char))
			e.context.AppendCommitted(fw)
			e.resetAutoPhrase()
			return e.makeCommitAction(fw)
		}
	}
	if nk.char >= 0x20 && nk.char <= 0x7E {
		e.context.AppendCommitted(string(nk.char))
		e.resetAutoPhrase()
	}
	return e.makeForwardAction()
}

func (e *engineImpl) processChineseMode(nk normalizedKey) Action {
	// Navigation & Editing keys
	switch nk.keyval {
	case keysymBackSpace:
		if e.isComposing() {
			e.rawASCII = e.rawASCII[:len(e.rawASCII)-1]
			e.pageIndex = 0
			e.cursorInPage = 0
			e.redecode()
			return e.makeUpdateAction()
		}
		e.context.PopRune()
		e.resetAutoPhrase()
		return e.makeForwardAction()

	case keysymEscape:
		if e.isComposing() {
			e.clearPreedit()
			return e.makeUpdateAction()
		}
		return e.makeForwardAction()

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
			e.clearPreedit()
			return e.makeCommitAction(text)
		}
		return e.makeForwardAction()

	case keysymLeft, keysymRight, keysymHome, keysymEnd:
		if e.isComposing() {
			return e.makeUpdateAction()
		}
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardAction()
	}

	// Commit key (Space)
	if e.isCommitKey(nk) {
		if e.isComposing() {
			if len(e.candidates) == 0 {
				raw := e.rawASCII
				e.context.AppendCommitted(raw)
				e.resetAutoPhrase()
				e.clearPreedit()
				return e.makeCommitAction(raw)
			}
			return e.SelectCandidate(e.cursorInPage)
		}
		e.resetAutoPhrase()
		if e.width == WidthFull {
			e.context.AppendCommitted("\u3000")
			return e.makeCommitAction("\u3000")
		}
		e.context.AppendCommitted(" ")
		return e.makeForwardAction()
	}

	// Page / Cursor navigation when composing
	if e.isComposing() {
		switch nk.keyval {
		case keysymUp:
			return e.CursorUp()
		case keysymDown:
			return e.CursorDown()
		case keysymPageUp:
			return e.PageUp()
		case keysymPageDown:
			return e.PageDown()
		}
		if matchesAnyBinding(nk, e.prevPageBinds) {
			return e.PageUp()
		}
		if matchesAnyBinding(nk, e.nextPageBinds) {
			return e.PageDown()
		}
	} else if nk.keyval == keysymUp || nk.keyval == keysymDown || nk.keyval == keysymPageUp || nk.keyval == keysymPageDown {
		e.context.Clear()
		e.resetAutoPhrase()
		return e.makeForwardAction()
	}

	// Candidate selection keys (e.g. '1'..'5') when composing
	if e.isComposing() && nk.char != 0 && (nk.mods&ModShift) == 0 {
		selLimit := e.pageSize
		if selLimit > len(e.cfg.Keymap.SelectKeys) {
			selLimit = len(e.cfg.Keymap.SelectKeys)
		}
		for i := 0; i < selLimit; i++ {
			if rune(e.cfg.Keymap.SelectKeys[i]) == nk.char {
				return e.SelectCandidate(i)
			}
		}
	}

	// Semicolon ';' final-vs-punctuation disambiguation (for MS / Ziguang)
	if nk.char == ';' && (nk.mods&ModShift) == 0 {
		if e.isComposing() && e.schemeTable.AcceptsTrailingSemicolon(e.rawASCII) {
			e.rawASCII += ";"
			e.pageIndex = 0
			e.cursorInPage = 0
			e.redecode()
			return e.makeUpdateAction()
		}
		return e.handlePrintableChar(';')
	}

	// Apostrophe '\'' explicit syllable separator when composing
	if nk.char == '\'' && (nk.mods&ModShift) == 0 {
		if e.isComposing() {
			if e.rawASCII[len(e.rawASCII)-1] != '\'' {
				e.rawASCII += "'"
				e.pageIndex = 0
				e.cursorInPage = 0
				e.redecode()
			}
			return e.makeUpdateAction()
		}
		return e.handlePrintableChar('\'')
	}

	// Lowercase Shuangpin letter input 'a'..'z'
	if nk.char >= 'a' && nk.char <= 'z' && (nk.mods&ModShift) == 0 {
		e.rawASCII += string(nk.char)
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecode()
		return e.makeUpdateAction()
	}

	// Printable ASCII (uppercase letters, digits not composing, punctuation)
	if nk.char >= 0x21 && nk.char <= 0x7E {
		return e.handlePrintableChar(byte(nk.char))
	}

	return e.makeForwardAction()
}

func (e *engineImpl) handlePrintableChar(b byte) Action {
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
		e.clearPreedit()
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
		return e.makeCommitAction(prefix + suffix)
	}

	e.resetAutoPhrase()
	if mapped {
		e.context.AppendCommitted(puncStr)
		return e.makeCommitAction(puncStr)
	}
	if e.width == WidthFull {
		fw := toFullWidth(b)
		e.context.AppendCommitted(fw)
		return e.makeCommitAction(fw)
	}
	e.context.AppendCommitted(string(b))
	return e.makeForwardAction()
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
	if index < 0 || index >= e.pageSize {
		if e.isComposing() {
			return e.makeUpdateAction()
		}
		return e.makeNoneAction()
	}
	return e.SelectAbsolute(e.pageIndex*e.pageSize + index)
}

func (e *engineImpl) SelectAbsolute(index int) Action {
	if !e.isComposing() {
		return e.makeNoneAction()
	}
	if index < 0 || index >= len(e.candidates) {
		return e.makeUpdateAction()
	}
	cand := e.candidates[index]
	rawEnd := len(e.rawASCII)
	if index < len(e.candMeta) && e.candMeta[index].RawEnd > 0 && e.candMeta[index].RawEnd <= len(e.rawASCII) {
		rawEnd = e.candMeta[index].RawEnd
	}
	e.recordCommit(cand)

	rem := strings.TrimLeft(e.rawASCII[rawEnd:], "'")
	if rem == "" {
		e.clearPreedit()
		return e.makeCommitAction(cand.Text)
	}
	e.rawASCII = rem
	e.pageIndex = 0
	e.cursorInPage = 0
	e.redecode()
	return e.makeCommitAction(cand.Text)
}

func (e *engineImpl) PageUp() Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneAction()
	}
	if e.pageIndex > 0 {
		e.pageIndex--
		e.cursorInPage = 0
	}
	return e.makeUpdateAction()
}

func (e *engineImpl) PageDown() Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneAction()
	}
	maxPage := (len(e.candidates) - 1) / e.pageSize
	if e.pageIndex < maxPage {
		e.pageIndex++
		e.cursorInPage = 0
	}
	return e.makeUpdateAction()
}

func (e *engineImpl) CursorUp() Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneAction()
	}
	total := len(e.candidates)
	abs := e.pageIndex*e.pageSize + e.cursorInPage - 1
	if abs < 0 {
		abs = total - 1
	}
	e.pageIndex = abs / e.pageSize
	e.cursorInPage = abs % e.pageSize
	return e.makeUpdateAction()
}

func (e *engineImpl) CursorDown() Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneAction()
	}
	total := len(e.candidates)
	abs := e.pageIndex*e.pageSize + e.cursorInPage + 1
	if abs >= total {
		abs = 0
	}
	e.pageIndex = abs / e.pageSize
	e.cursorInPage = abs % e.pageSize
	return e.makeUpdateAction()
}

func (e *engineImpl) DeleteSelectedUserWord(index int) Action {
	if !e.isComposing() || len(e.candidates) == 0 {
		return e.makeNoneAction()
	}
	absIdx := e.pageIndex*e.pageSize + e.cursorInPage
	if index >= 0 {
		absIdx = e.pageIndex*e.pageSize + index
	}
	if absIdx < 0 || absIdx >= len(e.candidates) {
		return e.makeUpdateAction()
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
	e.redecode()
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
	act := e.makeUpdateAction()
	act.StatusMessage = "已删除词条: " + cand.Text
	return act
}

func (e *engineImpl) CommitRaw() Action {
	if !e.isComposing() {
		return e.makeNoneAction()
	}
	raw := e.rawASCII
	e.context.AppendCommitted(raw)
	e.resetAutoPhrase()
	e.clearPreedit()
	return e.makeCommitAction(raw)
}

func (e *engineImpl) Reset() Action {
	wasComposing := e.isComposing()
	e.clearPreedit()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
	if wasComposing {
		return e.makeUpdateAction()
	}
	return e.makeNoneAction()
}

func (e *engineImpl) FocusIn(_ string) {
	e.clearPreedit()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
}

func (e *engineImpl) FocusOut(_ string) {
	e.clearPreedit()
	e.context.Clear()
	e.resetAutoPhrase()
	e.shiftPressedAlone = false
}

func (e *engineImpl) SetSurroundingText(text string, cursorPos int, anchorPos int) {
	e.context.SetSurroundingText(text, cursorPos, anchorPos)
}

func (e *engineImpl) SetMode(mode InputMode) Action {
	if e.mode == mode {
		return e.makeModeChangedAction()
	}
	var commitText string
	if mode == ModeEnglish && e.isComposing() {
		if e.cfg.Keymap.SendTextWhenSwitchEng {
			commitText = e.rawASCII
			e.context.AppendCommitted(commitText)
		}
		e.clearPreedit()
		e.resetAutoPhrase()
	}
	e.mode = mode
	if commitText != "" {
		return e.makeCommitAction(commitText)
	}
	return e.makeModeChangedAction()
}

func (e *engineImpl) ToggleMode() Action {
	if e.mode == ModeChinese {
		return e.SetMode(ModeEnglish)
	}
	return e.SetMode(ModeChinese)
}

func (e *engineImpl) TogglePunc() Action {
	if e.punc == PuncChinese {
		e.punc = PuncEnglish
	} else {
		e.punc = PuncChinese
	}
	return e.makeModeChangedAction()
}

func (e *engineImpl) ToggleWidth() Action {
	if e.width == WidthHalf {
		e.width = WidthFull
	} else {
		e.width = WidthHalf
	}
	return e.makeModeChangedAction()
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
	e.cfg.Scheme = s
	e.schemeTable = tbl
	if e.isComposing() {
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecode()
	}
	return nil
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
	e.cfg = cfg
	e.schemeTable = tbl
	e.context.Reconfigure(cfg.Context)
	e.decoder.Reconfigure(cfg.Decoder)
	e.applyConfigDefaultsAndBindings()
	if e.isComposing() {
		e.pageIndex = 0
		e.cursorInPage = 0
		e.redecode()
	}
	return nil
}

func (e *engineImpl) ContextSnapshot() ContextSnapshot {
	snap := e.context.Snapshot()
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
	return EngineState{
		Mode:       e.mode,
		Width:      e.width,
		Punc:       e.punc,
		SchemeName: e.schemeTable.Name,
		Composing:  e.isComposing(),
		PageIndex:  e.pageIndex,
		PageSize:   e.pageSize,
	}
}

func (e *engineImpl) Close() error {
	if e.deps.User != nil {
		_ = e.deps.User.Flush()
	}
	return nil
}

func (e *engineImpl) isComposing() bool {
	return len(e.rawASCII) > 0
}

func (e *engineImpl) clearPreedit() {
	e.rawASCII = ""
	e.display = ""
	e.segments = e.segments[:0]
	e.candidates = e.candidates[:0]
	e.candMeta = e.candMeta[:0]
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

func (e *engineImpl) recordCommit(cand Candidate) {
	if len(e.deletedLocal) > 0 {
		delete(e.deletedLocal, cand.SyllableKey+"\x00"+cand.Text)
	}
	if e.deps.User != nil && cand.Text != "" && cand.SyllableKey != "" {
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
	}
	e.context.AppendCommitted(cand.Text)
}

func (e *engineImpl) redecode() {
	if e.rawASCII == "" {
		e.clearPreedit()
		return
	}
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
	e.candidates = e.candidates[:0]
	e.candMeta = e.candMeta[:0]
	for i := range res.Candidates {
		c := res.Candidates[i]
		if hasDC && dc.IsDeleted(c.Text, c.SyllableKey) {
			continue
		}
		if len(e.deletedLocal) > 0 && e.deletedLocal[c.SyllableKey+"\x00"+c.Text] {
			continue
		}
		e.candidates = append(e.candidates, Candidate{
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
		e.candMeta = append(e.candMeta, res.Meta[i])
	}

	// Optional Reranker + score fusion (skipped with 0 allocs when disabled or noop).
	if e.cfg.Reranker.Enabled && e.deps.Reranker != nil && e.deps.Reranker.Name() != "noop" && len(e.candidates) > 0 {
		e.applyReranker(ctxPrefix)
	}
}

func (e *engineImpl) applyReranker(ctxPrefix string) {
	topK := e.cfg.Reranker.TopK
	if topK <= 0 || topK > len(e.candidates) {
		topK = len(e.candidates)
	}
	e.rerankCands = e.rerankCands[:0]
	for i := 0; i < topK; i++ {
		c := e.candidates[i]
		e.rerankCands = append(e.rerankCands, reranker.RerankCandidate{
			Index:       i,
			Text:        c.Text,
			SyllableKey: c.SyllableKey,
			BaseScore:   c.Score,
			LMScore:     c.Breakdown.LMScore,
			UserScore:   c.Breakdown.UserFreqScore,
		})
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

	ctx := stdctx.Background()
	var cancel stdctx.CancelFunc
	if e.cfg.Reranker.TimeoutMs > 0 {
		ctx, cancel = stdctx.WithTimeout(ctx, time.Duration(e.cfg.Reranker.TimeoutMs)*time.Millisecond)
		defer cancel()
	}
	scores, err := e.deps.Reranker.Rerank(ctx, req, e.rerankScores[:0])
	if err != nil {
		return
	}
	e.rerankScores = scores

	weights := reranker.FusionWeights{
		BaseWeight:   e.cfg.Reranker.BaseWeight,
		RerankWeight: e.cfg.Reranker.RerankWeight,
	}
	fused := reranker.FuseScores(e.rerankCands, scores, weights, e.fusedScores[:0])
	e.fusedScores = fused

	// Map raw rerank scores for Breakdown.RerankScore visibility.
	for i := 0; i < topK && i < len(fused); i++ {
		var rawRerank float64
		for _, s := range scores {
			if s.Index == i {
				rawRerank = s.Score
				break
			}
		}
		e.candidates[i].Breakdown.RerankScore = weights.RerankWeight * rawRerank
		e.candidates[i].Breakdown.TotalScore = fused[i].Score
		e.candidates[i].Score = fused[i].Score
	}

	// Stably sort the topK reranked slice (and keep remaining candMeta aligned).
	if topK > 1 {
		e.candRank = e.candRank[:0]
		for i := 0; i < topK; i++ {
			e.candRank = append(e.candRank, i)
		}
		slices.SortStableFunc(e.candRank, func(a, b int) int {
			if e.candidates[a].Score > e.candidates[b].Score {
				return -1
			}
			if e.candidates[a].Score < e.candidates[b].Score {
				return 1
			}
			return 0
		})
		// Reorder topK via temporary copies in preallocated scratch? Only topK <= 32,
		// use cycle permutation with negative sentinel on candRank or tiny stack copy.
		var tmpC [64]Candidate
		var tmpM [64]decoder.CandidateMeta
		if topK <= len(tmpC) {
			copy(tmpC[:topK], e.candidates[:topK])
			copy(tmpM[:topK], e.candMeta[:topK])
			for i := 0; i < topK; i++ {
				e.candidates[i] = tmpC[e.candRank[i]]
				e.candMeta[i] = tmpM[e.candRank[i]]
			}
		}
	}
}

func (e *engineImpl) currentPreedit() Preedit {
	return Preedit{
		RawASCII:  e.rawASCII,
		Display:   e.display,
		CursorPos: len(e.rawASCII),
		Segments:  e.segments,
	}
}

func (e *engineImpl) makeNoneAction() Action {
	return Action{
		Type:            ActionNone,
		Handled:         false,
		Preedit:         e.currentPreedit(),
		Candidates:      e.candidates,
		PageIndex:       e.pageIndex,
		PageSize:        e.pageSize,
		TotalCandidates: len(e.candidates),
		CursorInPage:    e.cursorInPage,
		Mode:            e.mode,
		Width:           e.width,
		Punc:            e.punc,
	}
}

func (e *engineImpl) makeForwardAction() Action {
	act := e.makeNoneAction()
	act.Type = ActionForward
	return act
}

func (e *engineImpl) makeUpdateAction() Action {
	act := e.makeNoneAction()
	act.Type = ActionUpdate
	act.Handled = true
	return act
}

func (e *engineImpl) makeCommitAction(text string) Action {
	act := e.makeNoneAction()
	act.Type = ActionCommit
	act.Handled = true
	act.CommitText = text
	return act
}

func (e *engineImpl) makeModeChangedAction() Action {
	act := e.makeNoneAction()
	act.Type = ActionModeChanged
	act.Handled = true
	return act
}

func (e *engineImpl) hasShiftLSingleTapBinding() bool {
	for _, b := range e.toggleCNENBinds {
		if b.canonName == "Shift_L" && !b.ctrl && !b.alt && !b.super {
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
	if b.canonName == "Shift_L" && !b.ctrl && !b.alt && !b.super && !b.shift {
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

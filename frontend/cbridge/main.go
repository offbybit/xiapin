package main

/*
#include <stdint.h>
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/userdb"
)

type engineSlot struct {
	mu             sync.Mutex
	eng            core.Engine
	lastAct        core.Action
	pageSize       int
	predictEnabled bool
}

var (
	globalMu     sync.Mutex
	globalInited bool
	globalCfg    config.Config
	globalDict   *dict.MmapDict
	globalUser   *userdb.Store

	handlesMu sync.RWMutex
	handles   = make(map[uint64]*engineSlot)
	nextID    atomic.Uint64
)

func goStringOrEmpty(cs *C.char) string {
	if cs == nil {
		return ""
	}
	return C.GoString(cs)
}

func copyToCString(s string, buf *C.char, cap int) C.int {
	if buf == nil || cap <= 0 {
		return 0
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(buf)), cap)
	n := len(s)
	if n >= cap {
		n = cap - 1
		// Avoid splitting a multi-byte UTF-8 rune at truncation boundary.
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
	}
	copy(dst[:n], s[:n])
	dst[n] = 0
	return C.int(n)
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func keyvalToRune(keyval uint32) rune {
	if keyval >= 0x0020 && keyval <= 0x007E {
		return rune(keyval)
	}
	switch keyval {
	case 0xFFAA:
		return '*'
	case 0xFFAB:
		return '+'
	case 0xFFAD:
		return '-'
	case 0xFFAE:
		return '.'
	case 0xFFAF:
		return '/'
	}
	if keyval >= 0xFFB0 && keyval <= 0xFFB9 {
		return rune('0' + (keyval - 0xFFB0))
	}
	if keyval >= 0x01000100 && keyval <= 0x0110FFFF {
		r := rune(keyval & 0x00FFFFFF)
		if utf8.ValidRune(r) {
			return r
		}
	}
	return 0
}

func keyvalToName(keyval uint32) string {
	switch keyval {
	case 0x0020:
		return "space"
	case 0x002D:
		return "minus"
	case 0x003D:
		return "equal"
	case 0x002E:
		return "period"
	case 0xFF08:
		return "BackSpace"
	case 0xFF09:
		return "Tab"
	case 0xFF0D, 0xFF8D:
		return "Return"
	case 0xFF1B:
		return "Escape"
	case 0xFF50:
		return "Home"
	case 0xFF51:
		return "Left"
	case 0xFF52:
		return "Up"
	case 0xFF53:
		return "Right"
	case 0xFF54:
		return "Down"
	case 0xFF55:
		return "Page_Up"
	case 0xFF56:
		return "Page_Down"
	case 0xFF57:
		return "End"
	case 0xFFFF:
		return "Delete"
	case 0xFFE1:
		return "Shift_L"
	case 0xFFE2:
		return "Shift_R"
	case 0xFFE3:
		return "Control_L"
	case 0xFFE4:
		return "Control_R"
	default:
		return ""
	}
}

func actionTypeToC(t core.ActionType) C.int {
	switch t {
	case core.ActionUpdate:
		return 1
	case core.ActionCommit:
		return 2
	case core.ActionForward:
		return 3
	case core.ActionModeChanged:
		return 4
	default:
		return 0
	}
}

func getSlot(h uint64) *engineSlot {
	handlesMu.RLock()
	slot := handles[h]
	handlesMu.RUnlock()
	return slot
}

func initGlobalGo(configPath, dictPath, userdbDir string) error {
	globalMu.Lock()
	defer globalMu.Unlock()
	if globalInited {
		return nil
	}

	cfg := config.DefaultConfig()
	targetCfg := configPath
	if targetCfg == "" {
		targetCfg = cfg.Paths.ConfigPath
	}
	if loaded, err := config.LoadConfig(targetCfg); err == nil {
		cfg = loaded
	} else if !errors.Is(err, os.ErrNotExist) && configPath != "" {
		return err
	}

	if dictPath != "" {
		cfg.Paths.DictPath = dictPath
	} else if !fileExists(cfg.Paths.DictPath) {
		if fileExists("data/shuangpin.dict") {
			cfg.Paths.DictPath = "data/shuangpin.dict"
		} else if home, err := os.UserHomeDir(); err == nil {
			cand := filepath.Join(home, ".local", "share", "xiapin", "shuangpin.dict")
			if fileExists(cand) {
				cfg.Paths.DictPath = cand
			}
		}
	}
	if userdbDir != "" {
		cfg.Paths.UserDBPath = userdbDir
	}

	d, err := dict.Open(cfg.Paths.DictPath)
	if err != nil {
		return err
	}

	var u *userdb.Store
	if cfg.Paths.UserDBPath != "" {
		if store, err := userdb.Open(cfg.Paths.UserDBPath); err == nil {
			u = store
		}
	}

	globalCfg = cfg
	globalDict = d
	globalUser = u
	globalInited = true
	return nil
}

func shutdownGlobalGo() {
	handlesMu.Lock()
	all := make([]*engineSlot, 0, len(handles))
	for k, v := range handles {
		all = append(all, v)
		delete(handles, k)
	}
	handlesMu.Unlock()

	for _, slot := range all {
		slot.mu.Lock()
		if slot.eng != nil {
			_ = slot.eng.Close()
			slot.eng = nil
		}
		slot.mu.Unlock()
	}

	globalMu.Lock()
	defer globalMu.Unlock()
	if globalUser != nil {
		_ = globalUser.Close()
		globalUser = nil
	}
	if globalDict != nil {
		_ = globalDict.Close()
		globalDict = nil
	}
	globalInited = false
}

//export spp_global_init
func spp_global_init(configPath *C.char, dictPath *C.char, userdbDir *C.char) C.int {
	if err := initGlobalGo(goStringOrEmpty(configPath), goStringOrEmpty(dictPath), goStringOrEmpty(userdbDir)); err != nil {
		return -1
	}
	return 0
}

//export spp_global_shutdown
func spp_global_shutdown() {
	shutdownGlobalGo()
}

//export spp_engine_create
func spp_engine_create() C.uint64_t {
	globalMu.Lock()
	inited := globalInited
	cfg := globalCfg
	d := globalDict
	u := globalUser
	globalMu.Unlock()

	if !inited || d == nil {
		if err := initGlobalGo("", "", ""); err != nil {
			return 0
		}
		globalMu.Lock()
		cfg = globalCfg
		d = globalDict
		u = globalUser
		globalMu.Unlock()
	}

	var userDict core.UserDict
	if u != nil {
		userDict = u
	}
	eng, err := core.NewEngine(cfg, core.EngineDeps{
		Dict: d,
		User: userDict,
	})
	if err != nil {
		return 0
	}

	ps := cfg.Keymap.PageSize
	if ps < 1 {
		ps = 5
	}
	id := nextID.Add(1)
	handlesMu.Lock()
	handles[id] = &engineSlot{
		eng:            eng,
		pageSize:       ps,
		predictEnabled: cfg.Predict.Enabled,
	}
	handlesMu.Unlock()
	return C.uint64_t(id)
}

//export spp_engine_destroy
func spp_engine_destroy(handle C.uint64_t) {
	handlesMu.Lock()
	slot, ok := handles[uint64(handle)]
	if ok {
		delete(handles, uint64(handle))
	}
	handlesMu.Unlock()
	if !ok || slot == nil {
		return
	}
	slot.mu.Lock()
	if slot.eng != nil {
		_ = slot.eng.Close()
		slot.eng = nil
	}
	slot.mu.Unlock()
}

const (
	cModShift   uint32 = 1 << 0
	cModLock    uint32 = 1 << 1
	cModControl uint32 = 1 << 2
	cModAlt     uint32 = 1 << 3
	cModSuper   uint32 = 1 << 4
	cModRelease uint32 = 1 << 5
)

func translateCMods(cmods uint32) uint32 {
	var mods uint32
	if (cmods & cModShift) != 0 {
		mods |= core.ModShift
	}
	if (cmods & cModLock) != 0 {
		mods |= core.ModLock
	}
	if (cmods & cModControl) != 0 {
		mods |= core.ModControl
	}
	if (cmods & cModAlt) != 0 {
		mods |= core.ModAlt
	}
	if (cmods & cModSuper) != 0 {
		mods |= core.ModSuper
	}
	if (cmods & cModRelease) != 0 {
		mods |= core.ModRelease
	}
	return mods
}

//export spp_engine_process_key
func spp_engine_process_key(handle C.uint64_t, keyval C.uint32_t, keycode C.uint32_t, modifiers C.uint32_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 3 // forward
	}
	mods := translateCMods(uint32(modifiers))
	ev := core.KeyEvent{
		Keyval:    uint32(keyval),
		Keycode:   uint32(keycode),
		Modifiers: mods,
		IsRelease: (mods & core.ModRelease) != 0,
		Char:      keyvalToRune(uint32(keyval)),
		Name:      keyvalToName(uint32(keyval)),
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return 3
	}
	slot.lastAct = slot.eng.ProcessKey(ev)
	return actionTypeToC(slot.lastAct.Type)
}

//export spp_engine_select_candidate
func spp_engine_select_candidate(handle C.uint64_t, pageIndex C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return 0
	}
	slot.lastAct = slot.eng.SelectCandidate(int(pageIndex))
	return actionTypeToC(slot.lastAct.Type)
}

//export spp_engine_focus_in
func spp_engine_focus_in(handle C.uint64_t, clientID *C.char) {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return
	}
	cid := goStringOrEmpty(clientID)
	slot.mu.Lock()
	if slot.eng != nil {
		slot.eng.FocusIn(cid)
	}
	slot.mu.Unlock()
}

//export spp_engine_focus_out
func spp_engine_focus_out(handle C.uint64_t) {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return
	}
	slot.mu.Lock()
	if slot.eng != nil {
		slot.eng.FocusOut("")
		slot.lastAct = core.Action{}
	}
	slot.mu.Unlock()
}

//export spp_engine_reset
func spp_engine_reset(handle C.uint64_t) {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return
	}
	slot.mu.Lock()
	if slot.eng != nil {
		slot.eng.Reset()
		slot.lastAct = core.Action{}
	}
	slot.mu.Unlock()
}

//export spp_engine_set_surrounding_text
func spp_engine_set_surrounding_text(handle C.uint64_t, textUTF8 *C.char, cursorRunes C.int, anchorRunes C.int) {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return
	}
	txt := goStringOrEmpty(textUTF8)
	slot.mu.Lock()
	if slot.eng != nil {
		slot.eng.SetSurroundingText(txt, int(cursorRunes), int(anchorRunes))
	}
	slot.mu.Unlock()
}

//export spp_engine_set_scheme
func spp_engine_set_scheme(handle C.uint64_t, schemeName *C.char) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	name := goStringOrEmpty(schemeName)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return -1
	}
	if err := slot.eng.SetScheme(name); err != nil {
		return -1
	}
	return 0
}

//export spp_engine_reload_config
func spp_engine_reload_config(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	globalMu.Lock()
	cfgPath := globalCfg.Paths.ConfigPath
	globalMu.Unlock()
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		return -1
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return -1
	}
	if err := slot.eng.ReloadConfig(cfg); err != nil {
		return -1
	}
	if cfg.Keymap.PageSize >= 1 {
		slot.pageSize = cfg.Keymap.PageSize
	}
	slot.predictEnabled = cfg.Predict.Enabled
	if !cfg.Predict.Enabled && !slot.eng.State().Composing {
		slot.lastAct.Candidates = nil
		slot.lastAct.AuxText = ""
	}
	globalMu.Lock()
	globalCfg = cfg
	globalMu.Unlock()
	return 0
}

//export spp_engine_get_predict_enabled
func spp_engine_get_predict_enabled(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	en := slot.predictEnabled
	slot.mu.Unlock()
	if en {
		return 1
	}
	return 0
}

func applyPredictOptions(handle uint64, enabled bool, commitOnSpace *bool, maxCandidates *int) C.int {
	slot := getSlot(handle)
	if slot == nil {
		return -1
	}
	globalMu.Lock()
	cfg := globalCfg
	cfgPath := cfg.Paths.ConfigPath
	cfg.Predict.Enabled = enabled
	if commitOnSpace != nil {
		cfg.Predict.CommitOnSpace = *commitOnSpace
	}
	if maxCandidates != nil {
		mc := *maxCandidates
		if mc < 1 {
			mc = 1
		} else if mc > 32 {
			mc = 32
		}
		cfg.Predict.MaxCandidates = mc
	}
	globalCfg = cfg
	globalMu.Unlock()

	slot.mu.Lock()
	if slot.eng == nil {
		slot.mu.Unlock()
		return -1
	}
	err := slot.eng.ReloadConfig(cfg)
	if err == nil {
		slot.predictEnabled = cfg.Predict.Enabled
		if !cfg.Predict.Enabled && !slot.eng.State().Composing {
			slot.lastAct.Candidates = nil
			slot.lastAct.AuxText = ""
		}
	}
	slot.mu.Unlock()
	if err != nil {
		return -1
	}
	if cfgPath != "" {
		_ = config.SaveMenuConfig(cfgPath, nil, &cfg.Predict.Enabled, commitOnSpace, maxCandidates, nil)
	}
	return 0
}

//export spp_engine_set_predict_select_modifier
func spp_engine_set_predict_select_modifier(handle C.uint64_t, modifier *C.char) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	norm := config.NormalizePredictSelectModifier(goStringOrEmpty(modifier))
	globalMu.Lock()
	cfg := globalCfg
	cfgPath := cfg.Paths.ConfigPath
	cfg.Predict.SelectModifier = norm
	globalCfg = cfg
	globalMu.Unlock()

	slot.mu.Lock()
	if slot.eng == nil {
		slot.mu.Unlock()
		return -1
	}
	err := slot.eng.ReloadConfig(cfg)
	slot.mu.Unlock()
	if err != nil {
		return -1
	}
	if cfgPath != "" {
		_ = config.SaveMenuConfig(cfgPath, nil, nil, nil, nil, &norm)
	}
	return 0
}

//export spp_engine_set_predict_enabled
func spp_engine_set_predict_enabled(handle C.uint64_t, enabled C.int) C.int {
	return applyPredictOptions(uint64(handle), enabled != 0, nil, nil)
}

//export spp_engine_set_predict_options
func spp_engine_set_predict_options(handle C.uint64_t, enabled C.int, commitOnSpace C.int, maxCandidates C.int) C.int {
	var cosPtr *bool
	if commitOnSpace >= 0 {
		v := commitOnSpace != 0
		cosPtr = &v
	}
	var mcPtr *int
	if maxCandidates > 0 {
		v := int(maxCandidates)
		mcPtr = &v
	}
	return applyPredictOptions(uint64(handle), enabled != 0, cosPtr, mcPtr)
}

//export spp_engine_set_page_size
func spp_engine_set_page_size(handle C.uint64_t, pageSize C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	ps := int(pageSize)
	if ps < 1 {
		ps = 1
	} else if ps > 10 {
		ps = 10
	}
	globalMu.Lock()
	cfg := globalCfg
	cfgPath := cfg.Paths.ConfigPath
	cfg.Keymap.PageSize = ps
	globalCfg = cfg
	globalMu.Unlock()

	slot.mu.Lock()
	if slot.eng == nil {
		slot.mu.Unlock()
		return -1
	}
	err := slot.eng.ReloadConfig(cfg)
	if err == nil {
		slot.pageSize = ps
	}
	slot.mu.Unlock()
	if err != nil {
		return -1
	}
	if cfgPath != "" {
		_ = config.SaveMenuConfig(cfgPath, &ps, nil, nil, nil, nil)
	}
	return 0
}

//export spp_engine_get_config_mtime
func spp_engine_get_config_mtime(handle C.uint64_t) C.int64_t {
	if getSlot(uint64(handle)) == nil {
		return 0
	}
	globalMu.Lock()
	cfgPath := globalCfg.Paths.ConfigPath
	globalMu.Unlock()
	if cfgPath == "" {
		return 0
	}
	st, err := os.Stat(cfgPath)
	if err != nil {
		return 0
	}
	return C.int64_t(st.ModTime().Unix())
}

//export spp_engine_get_mode
func spp_engine_get_mode(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return 0
	}
	return C.int(slot.eng.State().Mode)
}

//export spp_engine_toggle_mode
func spp_engine_toggle_mode(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return 0
	}
	slot.lastAct = slot.eng.ToggleMode()
	return actionTypeToC(slot.lastAct.Type)
}

//export spp_engine_get_punc
func spp_engine_get_punc(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil {
		return 0
	}
	return C.int(slot.eng.State().Punc)
}

//export spp_engine_is_composing
func spp_engine_is_composing(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.eng == nil || !slot.eng.State().Composing {
		return 0
	}
	return 1
}

//export spp_engine_get_page_size
func spp_engine_get_page_size(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 5
	}
	slot.mu.Lock()
	ps := slot.pageSize
	slot.mu.Unlock()
	return C.int(ps)
}

//export spp_engine_get_page_index
func spp_engine_get_page_index(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	idx := slot.lastAct.PageIndex
	slot.mu.Unlock()
	return C.int(idx)
}

//export spp_engine_get_total_candidates
func spp_engine_get_total_candidates(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	tot := len(slot.lastAct.Candidates)
	slot.mu.Unlock()
	return C.int(tot)
}

//export spp_engine_get_cursor_in_page
func spp_engine_get_cursor_in_page(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	cur := slot.lastAct.CursorInPage
	slot.mu.Unlock()
	return C.int(cur)
}

//export spp_engine_copy_commit_text
func spp_engine_copy_commit_text(handle C.uint64_t, buf *C.char, bufCap C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	slot.mu.Lock()
	txt := slot.lastAct.CommitText
	slot.mu.Unlock()
	return copyToCString(txt, buf, int(bufCap))
}

//export spp_engine_copy_preedit
func spp_engine_copy_preedit(handle C.uint64_t, buf *C.char, bufCap C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	slot.mu.Lock()
	txt := slot.lastAct.Preedit.Display
	if txt == "" {
		txt = slot.lastAct.Preedit.RawASCII
	}
	slot.mu.Unlock()
	return copyToCString(txt, buf, int(bufCap))
}

//export spp_engine_copy_raw_ascii
func spp_engine_copy_raw_ascii(handle C.uint64_t, buf *C.char, bufCap C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	slot.mu.Lock()
	txt := slot.lastAct.Preedit.RawASCII
	slot.mu.Unlock()
	return copyToCString(txt, buf, int(bufCap))
}

//export spp_engine_copy_aux_text
func spp_engine_copy_aux_text(handle C.uint64_t, buf *C.char, bufCap C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	slot.mu.Lock()
	txt := slot.lastAct.AuxText
	if txt == "" {
		txt = slot.lastAct.StatusMessage
	}
	slot.mu.Unlock()
	return copyToCString(txt, buf, int(bufCap))
}

//export spp_engine_get_page_candidate_count
func spp_engine_get_page_candidate_count(handle C.uint64_t) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	cands := slot.lastAct.Candidates
	if len(cands) == 0 {
		return 0
	}
	ps := slot.pageSize
	if ps < 1 {
		ps = 5
	}
	start := slot.lastAct.PageIndex * ps
	if start >= len(cands) {
		return 0
	}
	end := start + ps
	if end > len(cands) {
		end = len(cands)
	}
	return C.int(end - start)
}

//export spp_engine_copy_page_candidate
func spp_engine_copy_page_candidate(handle C.uint64_t, idxInPage C.int, buf *C.char, bufCap C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return -1
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	cands := slot.lastAct.Candidates
	ps := slot.pageSize
	if ps < 1 {
		ps = 5
	}
	abs := slot.lastAct.PageIndex*ps + int(idxInPage)
	if abs < 0 || abs >= len(cands) {
		return copyToCString("", buf, int(bufCap))
	}
	return copyToCString(cands[abs].Text, buf, int(bufCap))
}

//export spp_engine_get_page_candidate_kind
func spp_engine_get_page_candidate_kind(handle C.uint64_t, idxInPage C.int) C.int {
	slot := getSlot(uint64(handle))
	if slot == nil {
		return 0
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	cands := slot.lastAct.Candidates
	ps := slot.pageSize
	if ps < 1 {
		ps = 5
	}
	abs := slot.lastAct.PageIndex*ps + int(idxInPage)
	if abs < 0 || abs >= len(cands) {
		return 0
	}
	c := cands[abs]
	if c.Source == core.SourcePredict {
		return 2 // SPP_CAND_KIND_AI_PREDICT
	}
	if c.AIPromoted {
		return 1 // SPP_CAND_KIND_AI_RERANKED
	}
	return 0 // SPP_CAND_KIND_NORMAL
}

func main() {}

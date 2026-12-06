package ibus

import (
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"

	"shuangpin/config"
	"shuangpin/core"
)

type emittedSignal struct {
	Path   dbus.ObjectPath
	Name   string
	Values []interface{}
}

type mockExportConn struct {
	exports map[string]interface{}
	signals []emittedSignal
}

func newMockExportConn() *mockExportConn {
	return &mockExportConn{
		exports: make(map[string]interface{}),
	}
}

func (m *mockExportConn) Export(v interface{}, path dbus.ObjectPath, iface string) error {
	key := string(path) + "|" + iface
	if v == nil {
		delete(m.exports, key)
		return nil
	}
	m.exports[key] = v
	return nil
}

func (m *mockExportConn) Emit(path dbus.ObjectPath, name string, values ...interface{}) error {
	m.signals = append(m.signals, emittedSignal{
		Path:   path,
		Name:   name,
		Values: values,
	})
	return nil
}

func (m *mockExportConn) clearSignals() {
	m.signals = nil
}

func (m *mockExportConn) findSignals(suffix string) []emittedSignal {
	var out []emittedSignal
	for _, s := range m.signals {
		if s.Name == suffix {
			out = append(out, s)
		}
	}
	return out
}

type mockCoreEngine struct {
	lastKey         core.KeyEvent
	nextAction      core.Action
	surroundingText string
	surroundingCur  int
	surroundingAnc  int
	focusInClient   string
	focusOutClient  string
	pageUpCalls     int
	pageDownCalls   int
	cursorUpCalls   int
	cursorDownCalls int
	selectIdx       int
	resetCalls      int
	closed          bool
	state           core.EngineState
}

func newMockCoreEngine() *mockCoreEngine {
	return &mockCoreEngine{
		selectIdx: -1,
		state: core.EngineState{
			Mode:       core.ModeChinese,
			Punc:       core.PuncChinese,
			SchemeName: "ziranma",
			PageSize:   5,
		},
	}
}

func (e *mockCoreEngine) ProcessKey(ev core.KeyEvent) core.Action {
	e.lastKey = ev
	return e.nextAction
}

func (e *mockCoreEngine) SelectCandidate(index int) core.Action {
	e.selectIdx = index
	return e.nextAction
}

func (e *mockCoreEngine) SelectAbsolute(index int) core.Action {
	e.selectIdx = index
	return e.nextAction
}

func (e *mockCoreEngine) PageUp() core.Action {
	e.pageUpCalls++
	return e.nextAction
}

func (e *mockCoreEngine) PageDown() core.Action {
	e.pageDownCalls++
	return e.nextAction
}

func (e *mockCoreEngine) CursorUp() core.Action {
	e.cursorUpCalls++
	return e.nextAction
}

func (e *mockCoreEngine) CursorDown() core.Action {
	e.cursorDownCalls++
	return e.nextAction
}

func (e *mockCoreEngine) DeleteSelectedUserWord(index int) core.Action { return core.Action{} }
func (e *mockCoreEngine) CommitRaw() core.Action                       { return core.Action{} }

func (e *mockCoreEngine) Reset() core.Action {
	e.resetCalls++
	return core.Action{Type: core.ActionUpdate, Handled: true}
}

func (e *mockCoreEngine) FocusIn(clientID string)  { e.focusInClient = clientID }
func (e *mockCoreEngine) FocusOut(clientID string) { e.focusOutClient = clientID }

func (e *mockCoreEngine) SetSurroundingText(text string, cursorPos int, anchorPos int) {
	e.surroundingText = text
	e.surroundingCur = cursorPos
	e.surroundingAnc = anchorPos
}

func (e *mockCoreEngine) SetMode(mode core.InputMode) core.Action {
	e.state.Mode = mode
	return core.Action{Type: core.ActionModeChanged, Mode: mode, Punc: e.state.Punc}
}

func (e *mockCoreEngine) ToggleMode() core.Action {
	if e.state.Mode == core.ModeChinese {
		e.state.Mode = core.ModeEnglish
	} else {
		e.state.Mode = core.ModeChinese
	}
	return core.Action{Type: core.ActionModeChanged, Handled: true, Mode: e.state.Mode, Punc: e.state.Punc}
}

func (e *mockCoreEngine) TogglePunc() core.Action {
	if e.state.Punc == core.PuncChinese {
		e.state.Punc = core.PuncEnglish
	} else {
		e.state.Punc = core.PuncChinese
	}
	return core.Action{Type: core.ActionModeChanged, Handled: true, Mode: e.state.Mode, Punc: e.state.Punc}
}

func (e *mockCoreEngine) ToggleWidth() core.Action { return core.Action{} }

func (e *mockCoreEngine) SetScheme(schemeName string) error {
	if _, ok := config.GetScheme(schemeName); !ok {
		return fmt.Errorf("unknown scheme %q", schemeName)
	}
	e.state.SchemeName = schemeName
	return nil
}

func (e *mockCoreEngine) ReloadConfig(cfg config.Config) error  { return nil }
func (e *mockCoreEngine) ContextSnapshot() core.ContextSnapshot { return core.ContextSnapshot{} }
func (e *mockCoreEngine) State() core.EngineState               { return e.state }
func (e *mockCoreEngine) Close() error                          { e.closed = true; return nil }

func TestFactoryAndActiveSurroundingProperty(t *testing.T) {
	conn := newMockExportConn()
	mockEng := newMockCoreEngine()
	f := NewFactory(conn, func(name string) (core.Engine, error) {
		return mockEng, nil
	}, false, nil)
	if err := f.Export(); err != nil {
		t.Fatalf("Factory.Export() error: %v", err)
	}

	path, derr := f.CreateEngine("ShuangPingPro")
	if derr != nil {
		t.Fatalf("CreateEngine() error: %v", derr)
	}
	if path != "/org/freedesktop/IBus/Engine/1" {
		t.Fatalf("CreateEngine() path = %q, want /org/freedesktop/IBus/Engine/1", path)
	}

	propsObj, ok := conn.exports[string(path)+"|"+dbusPropsIface].(*engineProperties)
	if !ok {
		t.Fatalf("missing exported org.freedesktop.DBus.Properties on %s", path)
	}
	v, derr := propsObj.Get(ibusEngineIface, "ActiveSurroundingText")
	if derr != nil {
		t.Fatalf("Properties.Get(ActiveSurroundingText) error: %v", derr)
	}
	if v.Signature().String() != "(b)" {
		t.Fatalf("ActiveSurroundingText signature = %q, want (b)", v.Signature().String())
	}
	tuple, ok := v.Value().(activeSurroundingTuple)
	if !ok || !tuple.Active {
		t.Fatalf("ActiveSurroundingText value = %#v, want {Active:true}", v.Value())
	}

	f.Close()
	if !mockEng.closed {
		t.Fatal("expected Factory.Close() to close underlying core.Engine")
	}
}

func TestEngineLifecycleAndSurroundingText(t *testing.T) {
	conn := newMockExportConn()
	mockEng := newMockCoreEngine()
	svc := NewEngineService("/org/freedesktop/IBus/Engine/1", conn, mockEng, false, nil)

	if derr := svc.Enable(); derr != nil {
		t.Fatalf("Enable() error: %v", derr)
	}
	reqSigs := conn.findSignals("org.freedesktop.IBus.Engine.RequireSurroundingText")
	if len(reqSigs) != 1 {
		t.Fatalf("Enable() RequireSurroundingText count = %d, want 1", len(reqSigs))
	}
	regProps := conn.findSignals("org.freedesktop.IBus.Engine.RegisterProperties")
	if len(regProps) != 1 {
		t.Fatalf("Enable() RegisterProperties count = %d, want 1", len(regProps))
	}
	plist, ok := regProps[0].Values[0].(dbus.Variant).Value().(IBusPropList)
	if !ok || len(plist.Properties) != 3 {
		t.Fatalf("RegisterProperties unexpected payload: %#v", regProps[0].Values)
	}

	conn.clearSignals()
	if derr := svc.FocusInId("/org/freedesktop/IBus/InputContext_1", "gedit"); derr != nil {
		t.Fatalf("FocusInId() error: %v", derr)
	}
	if mockEng.focusInClient != "gedit" {
		t.Fatalf("FocusIn clientID = %q, want gedit", mockEng.focusInClient)
	}
	if len(conn.findSignals("org.freedesktop.IBus.Engine.RequireSurroundingText")) != 1 {
		t.Fatal("expected FocusInId to emit RequireSurroundingText")
	}

	decodedText := dbus.MakeVariant([]interface{}{
		"IBusText",
		map[string]dbus.Variant{},
		"我想输入双拼",
		dbus.MakeVariant(NewIBusAttrList()),
	})
	if derr := svc.SetSurroundingText(decodedText, 4, 4); derr != nil {
		t.Fatalf("SetSurroundingText() error: %v", derr)
	}
	if mockEng.surroundingText != "我想输入双拼" || mockEng.surroundingCur != 4 || mockEng.surroundingAnc != 4 {
		t.Fatalf("SetSurroundingText forwarded (%q, %d, %d)", mockEng.surroundingText, mockEng.surroundingCur, mockEng.surroundingAnc)
	}
}

func TestProcessKeyEventAndActionPaging(t *testing.T) {
	conn := newMockExportConn()
	mockEng := newMockCoreEngine()
	svc := NewEngineService("/org/freedesktop/IBus/Engine/1", conn, mockEng, false, nil)

	cands := make([]core.Candidate, 8)
	for i := range cands {
		cands[i] = core.Candidate{Text: fmt.Sprintf("词%d", i+1)}
	}
	mockEng.nextAction = core.Action{
		Type:    core.ActionUpdate,
		Handled: true,
		Preedit: core.Preedit{
			RawASCII:  "udpn",
			Display:   "shuang'pin",
			CursorPos: 10,
		},
		Candidates:      cands,
		PageIndex:       1,
		PageSize:        5,
		TotalCandidates: 8,
		CursorInPage:    2,
		AuxText:         "1/2",
	}

	handled, derr := svc.ProcessKeyEvent('u', 22, IBusShiftMask)
	if derr != nil {
		t.Fatalf("ProcessKeyEvent() error: %v", derr)
	}
	if !handled {
		t.Fatal("expected handled=true")
	}
	if mockEng.lastKey.Keyval != 'u' || mockEng.lastKey.Char != 'u' || mockEng.lastKey.Modifiers != core.ModShift || mockEng.lastKey.IsRelease {
		t.Fatalf("unexpected translated KeyEvent: %+v", mockEng.lastKey)
	}

	preedits := conn.findSignals("org.freedesktop.IBus.Engine.UpdatePreeditText")
	if len(preedits) != 1 || preedits[0].Values[2] != true {
		t.Fatalf("expected visible UpdatePreeditText, got %#v", preedits)
	}

	tables := conn.findSignals("org.freedesktop.IBus.Engine.UpdateLookupTable")
	if len(tables) != 1 || tables[0].Values[1] != true {
		t.Fatalf("expected visible UpdateLookupTable, got %#v", tables)
	}
	tbl := tables[0].Values[0].(dbus.Variant).Value().(IBusLookupTable)
	if len(tbl.Candidates) != 3 || tbl.CursorPos != 2 || tbl.PageSize != 5 {
		t.Fatalf("paged lookup table = len:%d cursor:%d pageSize:%d, want len:3 cursor:2 pageSize:5", len(tbl.Candidates), tbl.CursorPos, tbl.PageSize)
	}
	cand0, err := UnwrapIBusText(tbl.Candidates[0])
	if err != nil || cand0 != "词6" {
		t.Fatalf("first candidate on page 1 = %q (err=%v), want 词6", cand0, err)
	}

	aux := conn.findSignals("org.freedesktop.IBus.Engine.UpdateAuxiliaryText")
	if len(aux) != 1 || aux[0].Values[1] != true {
		t.Fatalf("expected visible UpdateAuxiliaryText, got %#v", aux)
	}

	// Test release mask and commit hiding preedit/lookup/aux
	conn.clearSignals()
	mockEng.nextAction = core.Action{
		Type:       core.ActionCommit,
		Handled:    true,
		CommitText: "双拼",
	}
	handled, derr = svc.ProcessKeyEvent(0xFFE1, 50, IBusShiftMask|IBusReleaseMask)
	if derr != nil || !handled {
		t.Fatalf("release ProcessKeyEvent = (%t, %v)", handled, derr)
	}
	if !mockEng.lastKey.IsRelease || mockEng.lastKey.Modifiers&core.ModRelease == 0 || mockEng.lastKey.Name != "Shift_L" {
		t.Fatalf("expected release Shift_L KeyEvent, got %+v", mockEng.lastKey)
	}
	commits := conn.findSignals("org.freedesktop.IBus.Engine.CommitText")
	if len(commits) != 1 {
		t.Fatalf("expected 1 CommitText signal, got %d", len(commits))
	}
	committed, err := UnwrapIBusText(commits[0].Values[0].(dbus.Variant))
	if err != nil || committed != "双拼" {
		t.Fatalf("CommitText = (%q, %v), want 双拼", committed, err)
	}
	if preedits := conn.findSignals("org.freedesktop.IBus.Engine.UpdatePreeditText"); len(preedits) != 1 || preedits[0].Values[2] != false {
		t.Fatalf("expected preedit hidden after commit, got %#v", preedits)
	}
	if tables := conn.findSignals("org.freedesktop.IBus.Engine.UpdateLookupTable"); len(tables) != 1 || tables[0].Values[1] != false {
		t.Fatalf("expected lookup table hidden after commit, got %#v", tables)
	}
	if aux := conn.findSignals("org.freedesktop.IBus.Engine.UpdateAuxiliaryText"); len(aux) != 1 || aux[0].Values[1] != false {
		t.Fatalf("expected aux text hidden after commit, got %#v", aux)
	}
}

func TestNavigationAndPropertyActivate(t *testing.T) {
	conn := newMockExportConn()
	mockEng := newMockCoreEngine()
	svc := NewEngineService("/org/freedesktop/IBus/Engine/1", conn, mockEng, false, nil)
	_ = svc.Enable()
	conn.clearSignals()

	_ = svc.PageUp()
	_ = svc.PageDown()
	_ = svc.CursorUp()
	_ = svc.CursorDown()
	_ = svc.CandidateClicked(2, 1, 0)
	if mockEng.pageUpCalls != 1 || mockEng.pageDownCalls != 1 || mockEng.cursorUpCalls != 1 || mockEng.cursorDownCalls != 1 || mockEng.selectIdx != 2 {
		t.Fatalf("navigation forwarding mismatch: up=%d down=%d cup=%d cdown=%d sel=%d",
			mockEng.pageUpCalls, mockEng.pageDownCalls, mockEng.cursorUpCalls, mockEng.cursorDownCalls, mockEng.selectIdx)
	}

	_ = svc.PropertyActivate("InputMode", IBusPropStateUnchecked)
	if mockEng.state.Mode != core.ModeEnglish {
		t.Fatalf("expected ModeEnglish after InputMode activate, got %v", mockEng.state.Mode)
	}
	if len(conn.findSignals("org.freedesktop.IBus.Engine.UpdateProperty")) == 0 {
		t.Fatal("expected UpdateProperty on InputMode toggle")
	}

	conn.clearSignals()
	_ = svc.PropertyActivate("Punctuation", IBusPropStateUnchecked)
	if mockEng.state.Punc != core.PuncEnglish {
		t.Fatalf("expected PuncEnglish after Punctuation activate, got %v", mockEng.state.Punc)
	}

	conn.clearSignals()
	_ = svc.PropertyActivate("ShuangpinScheme:xiaohe", IBusPropStateChecked)
	if mockEng.state.SchemeName != "xiaohe" {
		t.Fatalf("expected scheme xiaohe, got %q", mockEng.state.SchemeName)
	}
	if len(conn.findSignals("org.freedesktop.IBus.Engine.RegisterProperties")) != 1 {
		t.Fatal("expected RegisterProperties after scheme change")
	}
}

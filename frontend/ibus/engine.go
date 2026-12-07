package ibus

import (
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"shuangpin/core"
)

const (
	ibusFactoryPath   = dbus.ObjectPath("/org/freedesktop/IBus/Factory")
	ibusEnginePrefix  = "/org/freedesktop/IBus/Engine/"
	ibusFactoryIface  = "org.freedesktop.IBus.Factory"
	ibusEngineIface   = "org.freedesktop.IBus.Engine"
	ibusServiceIface  = "org.freedesktop.IBus.Service"
	dbusPropsIface    = "org.freedesktop.DBus.Properties"
	dbusIntrospectIfc = "org.freedesktop.DBus.Introspectable"
)

// SignalEmitter abstracts D-Bus signal emission (*dbus.Conn satisfies this directly).
type SignalEmitter interface {
	Emit(path dbus.ObjectPath, name string, values ...interface{}) error
}

// EngineFactoryFunc constructs a fresh core.Engine instance for CreateEngine.
type EngineFactoryFunc func(name string) (core.Engine, error)

// ExportConn abstracts D-Bus object export (*dbus.Conn satisfies this directly).
type ExportConn interface {
	SignalEmitter
	Export(v interface{}, path dbus.ObjectPath, iface string) error
}

// Factory implements org.freedesktop.IBus.Factory and org.freedesktop.IBus.Service.
type Factory struct {
	conn      ExportConn
	newEngine EngineFactoryFunc
	debug     bool
	logger    *log.Logger

	nextID  atomic.Uint64
	mu      sync.Mutex
	engines map[dbus.ObjectPath]*EngineService
}

// NewFactory creates an IBus Factory bound to conn.
func NewFactory(conn ExportConn, newEngine EngineFactoryFunc, debug bool, logger *log.Logger) *Factory {
	if logger == nil {
		logger = log.New(os.Stderr, "[ibus-shuangpin] ", log.LstdFlags|log.Lmicroseconds)
	}
	return &Factory{
		conn:      conn,
		newEngine: newEngine,
		debug:     debug,
		logger:    logger,
		engines:   make(map[dbus.ObjectPath]*EngineService),
	}
}

// Export registers the factory on /org/freedesktop/IBus/Factory.
func (f *Factory) Export() error {
	if err := f.conn.Export(f, ibusFactoryPath, ibusFactoryIface); err != nil {
		return fmt.Errorf("ibus: export Factory: %w", err)
	}
	if err := f.conn.Export(&factoryService{f: f}, ibusFactoryPath, ibusServiceIface); err != nil {
		return fmt.Errorf("ibus: export Factory Service: %w", err)
	}
	if err := f.conn.Export(introspect.Introspectable(factoryIntrospectXML), ibusFactoryPath, dbusIntrospectIfc); err != nil {
		return fmt.Errorf("ibus: export Factory Introspectable: %w", err)
	}
	return nil
}

// CreateEngine implements org.freedesktop.IBus.Factory.CreateEngine(name string) -> o.
func (f *Factory) CreateEngine(name string) (dbus.ObjectPath, *dbus.Error) {
	if f.newEngine == nil {
		return "", dbus.MakeFailedError(fmt.Errorf("no engine factory configured"))
	}
	eng, err := f.newEngine(name)
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}

	id := f.nextID.Add(1)
	objPath := dbus.ObjectPath(fmt.Sprintf("%s%d", ibusEnginePrefix, id))
	svc := NewEngineService(objPath, f.conn, eng, f.debug, f.logger)
	svc.onDestroy = func(p dbus.ObjectPath) {
		f.removeEngine(p)
	}

	if err := svc.Export(f.conn); err != nil {
		_ = eng.Close()
		return "", dbus.MakeFailedError(err)
	}

	f.mu.Lock()
	f.engines[objPath] = svc
	f.mu.Unlock()

	if f.debug {
		f.logger.Printf("CreateEngine name=%q path=%s", name, objPath)
	}
	return objPath, nil
}

func (f *Factory) removeEngine(p dbus.ObjectPath) {
	f.mu.Lock()
	delete(f.engines, p)
	f.mu.Unlock()
}

// Close destroys all active engine instances.
func (f *Factory) Close() {
	f.mu.Lock()
	list := make([]*EngineService, 0, len(f.engines))
	for _, svc := range f.engines {
		list = append(list, svc)
	}
	f.engines = make(map[dbus.ObjectPath]*EngineService)
	f.mu.Unlock()

	for _, svc := range list {
		svc.closeInternal()
	}
}

type factoryService struct {
	f *Factory
}

func (fs *factoryService) Destroy() *dbus.Error {
	fs.f.Close()
	return nil
}

// EngineService wraps a core.Engine and exposes org.freedesktop.IBus.Engine,
// org.freedesktop.IBus.Service, and org.freedesktop.DBus.Properties.
type EngineService struct {
	path      dbus.ObjectPath
	emitter   SignalEmitter
	core      core.Engine
	debug     bool
	logger    *log.Logger
	onDestroy func(dbus.ObjectPath)

	mu                sync.Mutex
	enabled           bool
	hasFocus          bool
	caps              uint32
	contentPurpose    uint32
	contentHints      uint32
	wasPreeditVisible bool
	wasLookupVisible  bool
	wasAuxVisible     bool
	lastMode          core.InputMode
	lastPunc          core.PuncMode
	lastScheme        string
	lastRawASCII      string
	lastComposeGen    uint64
	propsRegistered   bool
	closed            bool
}

// NewEngineService creates an EngineService bound to a core.Engine.
func NewEngineService(path dbus.ObjectPath, emitter SignalEmitter, eng core.Engine, debug bool, logger *log.Logger) *EngineService {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	st := eng.State()
	var gen uint64
	if gp, ok := eng.(core.ComposeGenProvider); ok {
		gen = gp.ComposeGen()
	}
	svc := &EngineService{
		path:           path,
		emitter:        emitter,
		core:           eng,
		debug:          debug,
		logger:         logger,
		lastMode:       st.Mode,
		lastPunc:       st.Punc,
		lastScheme:     st.SchemeName,
		lastComposeGen: gen,
	}
	if notifier, ok := eng.(core.AsyncUpdateNotifier); ok {
		notifier.SetAsyncUpdateHandler(svc.handleAsyncUpdate)
	}
	return svc
}

// Export registers all IBus engine interfaces at e.path on conn.
func (e *EngineService) Export(conn ExportConn) error {
	if err := conn.Export(e, e.path, ibusEngineIface); err != nil {
		return fmt.Errorf("ibus: export Engine %s: %w", e.path, err)
	}
	if err := conn.Export(&engineServiceAdapter{e: e}, e.path, ibusServiceIface); err != nil {
		return fmt.Errorf("ibus: export Service %s: %w", e.path, err)
	}
	if err := conn.Export(&engineProperties{e: e}, e.path, dbusPropsIface); err != nil {
		return fmt.Errorf("ibus: export Properties %s: %w", e.path, err)
	}
	if err := conn.Export(introspect.Introspectable(engineIntrospectXML), e.path, dbusIntrospectIfc); err != nil {
		return fmt.Errorf("ibus: export Introspectable %s: %w", e.path, err)
	}
	return nil
}

func (e *EngineService) unexport(conn ExportConn) {
	_ = conn.Export(nil, e.path, ibusEngineIface)
	_ = conn.Export(nil, e.path, ibusServiceIface)
	_ = conn.Export(nil, e.path, dbusPropsIface)
	_ = conn.Export(nil, e.path, dbusIntrospectIfc)
}

type engineServiceAdapter struct {
	e *EngineService
}

func (a *engineServiceAdapter) Destroy() *dbus.Error {
	return a.e.Destroy()
}

// Destroy implements org.freedesktop.IBus.Service.Destroy.
func (e *EngineService) Destroy() *dbus.Error {
	e.closeInternal()
	if e.onDestroy != nil {
		e.onDestroy(e.path)
	}
	if ec, ok := e.emitter.(ExportConn); ok {
		e.unexport(ec)
	}
	return nil
}

func (e *EngineService) closeInternal() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.core != nil {
		_ = e.core.Close()
	}
}

// activeSurroundingTuple matches IBus property signature (b).
type activeSurroundingTuple struct {
	Active bool
}

// focusIDTuple matches IBus property signature (b).
type focusIDTuple struct {
	Active bool
}

type engineProperties struct {
	e *EngineService
}

func (p *engineProperties) Get(iface, property string) (dbus.Variant, *dbus.Error) {
	if iface != ibusEngineIface {
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Properties.Error.InterfaceNotFound", nil)
	}
	switch property {
	case "ActiveSurroundingText":
		return dbus.MakeVariant(activeSurroundingTuple{Active: true}), nil
	case "FocusId":
		return dbus.MakeVariant(focusIDTuple{Active: true}), nil
	default:
		return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Properties.Error.PropertyNotFound", nil)
	}
}

func (p *engineProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != ibusEngineIface {
		return nil, dbus.NewError("org.freedesktop.DBus.Properties.Error.InterfaceNotFound", nil)
	}
	return map[string]dbus.Variant{
		"ActiveSurroundingText": dbus.MakeVariant(activeSurroundingTuple{Active: true}),
		"FocusId":               dbus.MakeVariant(focusIDTuple{Active: true}),
	}, nil
}

func (p *engineProperties) Set(iface, property string, value dbus.Variant) *dbus.Error {
	if iface != ibusEngineIface {
		return dbus.NewError("org.freedesktop.DBus.Properties.Error.InterfaceNotFound", nil)
	}
	if property != "ContentType" {
		return dbus.NewError("org.freedesktop.DBus.Properties.Error.ReadOnly", nil)
	}
	vals, ok := value.Value().([]interface{})
	if !ok || len(vals) < 2 {
		return &dbus.ErrMsgInvalidArg
	}
	purpose, ok1 := vals[0].(uint32)
	hints, ok2 := vals[1].(uint32)
	if !ok1 || !ok2 {
		return &dbus.ErrMsgInvalidArg
	}
	p.e.mu.Lock()
	p.e.contentPurpose = purpose
	p.e.contentHints = hints
	p.e.mu.Unlock()
	if p.e.debug {
		p.e.logger.Printf("ContentType purpose=%d hints=%d", purpose, hints)
	}
	return nil
}

// Enable implements org.freedesktop.IBus.Engine.Enable().
func (e *EngineService) Enable() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.enabled = true
	e.emitRequireSurroundingTextLocked()
	e.emitRegisterPropertiesLocked()
	if e.debug {
		e.logger.Printf("Enable path=%s", e.path)
	}
	return nil
}

// Disable implements org.freedesktop.IBus.Engine.Disable().
func (e *EngineService) Disable() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.enabled = false
	act := e.core.Reset()
	e.applyActionLocked(act)
	if e.debug {
		e.logger.Printf("Disable path=%s", e.path)
	}
	return nil
}

// FocusIn implements org.freedesktop.IBus.Engine.FocusIn().
func (e *EngineService) FocusIn() *dbus.Error {
	return e.FocusInId("", "")
}

// FocusInId implements org.freedesktop.IBus.Engine.FocusInId(object_path, client).
func (e *EngineService) FocusInId(objectPath, client string) *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasFocus = true
	clientID := client
	if clientID == "" {
		clientID = objectPath
	}
	e.core.FocusIn(clientID)
	e.lastRawASCII = ""
	if gp, ok := e.core.(core.ComposeGenProvider); ok {
		e.lastComposeGen = gp.ComposeGen()
	}
	e.emitRequireSurroundingTextLocked()
	e.emitRegisterPropertiesLocked()
	if e.debug {
		e.logger.Printf("FocusIn client=%q obj=%q", client, objectPath)
	}
	return nil
}

// FocusOut implements org.freedesktop.IBus.Engine.FocusOut().
func (e *EngineService) FocusOut() *dbus.Error {
	return e.FocusOutId("")
}

// FocusOutId implements org.freedesktop.IBus.Engine.FocusOutId(object_path).
func (e *EngineService) FocusOutId(objectPath string) *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasFocus = false
	e.core.FocusOut(objectPath)
	e.lastRawASCII = ""
	if gp, ok := e.core.(core.ComposeGenProvider); ok {
		e.lastComposeGen = gp.ComposeGen()
	}
	e.hideUILocked()
	if e.debug {
		e.logger.Printf("FocusOut obj=%q", objectPath)
	}
	return nil
}

// Reset implements org.freedesktop.IBus.Engine.Reset().
func (e *EngineService) Reset() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	act := e.core.Reset()
	e.applyActionLocked(act)
	if e.debug {
		e.logger.Printf("Reset path=%s", e.path)
	}
	return nil
}

// SetCapabilities implements org.freedesktop.IBus.Engine.SetCapabilities(caps).
func (e *EngineService) SetCapabilities(caps uint32) *dbus.Error {
	e.mu.Lock()
	e.caps = caps
	e.mu.Unlock()
	if e.debug {
		e.logger.Printf("SetCapabilities caps=0x%x preedit=%t aux=%t lookup=%t surrounding=%t",
			caps,
			caps&IBusCapPreeditText != 0,
			caps&IBusCapAuxiliaryText != 0,
			caps&IBusCapLookupTable != 0,
			caps&IBusCapSurroundingText != 0,
		)
	}
	return nil
}

// SetCursorLocation implements org.freedesktop.IBus.Engine.SetCursorLocation(x, y, w, h).
func (e *EngineService) SetCursorLocation(x, y, w, h int32) *dbus.Error {
	return nil
}

// ProcessHandWritingEvent implements org.freedesktop.IBus.Engine.ProcessHandWritingEvent.
func (e *EngineService) ProcessHandWritingEvent(coordinates []float64) *dbus.Error {
	return nil
}

// CancelHandWriting implements org.freedesktop.IBus.Engine.CancelHandWriting.
func (e *EngineService) CancelHandWriting(nStrokes uint32) *dbus.Error {
	return nil
}

// SetSurroundingText implements org.freedesktop.IBus.Engine.SetSurroundingText(text, cursor_pos, anchor_pos).
func (e *EngineService) SetSurroundingText(text dbus.Variant, cursorPos, anchorPos uint32) *dbus.Error {
	str, err := UnwrapIBusText(text)
	if err != nil {
		if e.debug {
			e.logger.Printf("SetSurroundingText unwrap error: %v", err)
		}
		return &dbus.ErrMsgInvalidArg
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.core.SetSurroundingText(str, int(cursorPos), int(anchorPos))
	if e.debug {
		e.logger.Printf("SetSurroundingText runes=%d cursor=%d anchor=%d",
			utf8.RuneCountInString(str), cursorPos, anchorPos)
	}
	return nil
}

// ProcessKeyEvent implements org.freedesktop.IBus.Engine.ProcessKeyEvent(keyval, keycode, state) -> handled.
func (e *EngineService) ProcessKeyEvent(keyval, keycode, state uint32) (bool, *dbus.Error) {
	start := time.Now()
	ev := translateKeyEvent(keyval, keycode, state)

	e.mu.Lock()
	defer e.mu.Unlock()

	act := e.core.ProcessKey(ev)
	e.applyActionLocked(act)

	if e.debug {
		elapsedUs := time.Since(start).Microseconds()
		e.logger.Printf("ProcessKeyEvent keyval=0x%x state=0x%x release=%t handled=%t type=%d cands=%d latency_us=%d",
			keyval, state, ev.IsRelease, act.Handled, act.Type, len(act.Candidates), elapsedUs)
	}
	return act.Handled, nil
}

// PageUp implements org.freedesktop.IBus.Engine.PageUp().
func (e *EngineService) PageUp() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	act := e.core.PageUp()
	e.applyActionLocked(act)
	return nil
}

// PageDown implements org.freedesktop.IBus.Engine.PageDown().
func (e *EngineService) PageDown() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	act := e.core.PageDown()
	e.applyActionLocked(act)
	return nil
}

// CursorUp implements org.freedesktop.IBus.Engine.CursorUp().
func (e *EngineService) CursorUp() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	act := e.core.CursorUp()
	e.applyActionLocked(act)
	return nil
}

// CursorDown implements org.freedesktop.IBus.Engine.CursorDown().
func (e *EngineService) CursorDown() *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	act := e.core.CursorDown()
	e.applyActionLocked(act)
	return nil
}

// CandidateClicked implements org.freedesktop.IBus.Engine.CandidateClicked(index, button, state).
func (e *EngineService) CandidateClicked(index, button, state uint32) *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()
	// Button 1 (left click) or 0 selects candidate on the current page.
	if button == 0 || button == 1 {
		act := e.core.SelectCandidate(int(index))
		e.applyActionLocked(act)
	}
	return nil
}

// PropertyActivate implements org.freedesktop.IBus.Engine.PropertyActivate(name, state).
func (e *EngineService) PropertyActivate(name string, state uint32) *dbus.Error {
	e.mu.Lock()
	defer e.mu.Unlock()

	switch {
	case name == "InputMode":
		act := e.core.ToggleMode()
		e.applyActionLocked(act)
	case name == "Punctuation":
		act := e.core.TogglePunc()
		e.applyActionLocked(act)
	case strings.HasPrefix(name, "ShuangpinScheme:"):
		if state == IBusPropStateChecked {
			scheme := strings.TrimPrefix(name, "ShuangpinScheme:")
			if err := e.core.SetScheme(scheme); err != nil {
				if e.debug {
					e.logger.Printf("SetScheme(%q) error: %v", scheme, err)
				}
				return dbus.MakeFailedError(err)
			}
			if !e.core.State().Composing {
				e.lastRawASCII = ""
			}
			if gp, ok := e.core.(core.ComposeGenProvider); ok {
				e.lastComposeGen = gp.ComposeGen()
			}
			e.emitRegisterPropertiesLocked()
		}
	}
	return nil
}

// PropertyShow implements org.freedesktop.IBus.Engine.PropertyShow(name).
func (e *EngineService) PropertyShow(name string) *dbus.Error {
	return nil
}

// PropertyHide implements org.freedesktop.IBus.Engine.PropertyHide(name).
func (e *EngineService) PropertyHide(name string) *dbus.Error {
	return nil
}

func (e *EngineService) emitRequireSurroundingTextLocked() {
	if e.emitter == nil {
		return
	}
	if err := e.emitter.Emit(e.path, ibusEngineIface+".RequireSurroundingText"); err != nil && e.debug {
		e.logger.Printf("Emit RequireSurroundingText error: %v", err)
	}
}

func (e *EngineService) emit(signal string, args ...interface{}) {
	if e.emitter == nil {
		return
	}
	if err := e.emitter.Emit(e.path, ibusEngineIface+"."+signal, args...); err != nil && e.debug {
		e.logger.Printf("Emit %s error: %v", signal, err)
	}
}

func (e *EngineService) handleAsyncUpdate(act core.Action) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closed || e.core == nil {
		return
	}
	if act.Type != core.ActionUpdate || act.Preedit.RawASCII == "" {
		return
	}
	if !e.core.State().Composing {
		return
	}
	if act.Preedit.RawASCII != e.lastRawASCII {
		return
	}
	if gp, ok := e.core.(core.ComposeGenProvider); ok {
		curGen := gp.ComposeGen()
		if act.ComposeGen != e.lastComposeGen || act.ComposeGen != curGen {
			return
		}
	}
	e.applyActionLocked(act)
}

func (e *EngineService) applyActionLocked(act core.Action) {
	e.lastRawASCII = act.Preedit.RawASCII
	if gp, ok := e.core.(core.ComposeGenProvider); ok {
		e.lastComposeGen = gp.ComposeGen()
	} else {
		e.lastComposeGen = act.ComposeGen
	}

	if act.CommitText != "" {
		e.emit("CommitText", NewIBusTextVariant(act.CommitText))
	}

	// Preedit update
	preeditDisplay := act.Preedit.Display
	if preeditDisplay != "" {
		runeLen := utf8.RuneCountInString(preeditDisplay)
		cursor := act.Preedit.CursorPos
		if cursor < 0 {
			cursor = 0
		}
		if cursor > runeLen {
			cursor = runeLen
		}
		attr := NewIBusAttribute(IBusAttrTypeUnderline, IBusAttrUnderlineSingle, 0, uint32(runeLen))
		e.emit("UpdatePreeditText", NewIBusTextVariant(preeditDisplay, attr), uint32(cursor), true, IBusPreeditClear)
		e.wasPreeditVisible = true
	} else if e.wasPreeditVisible {
		e.emit("UpdatePreeditText", NewIBusTextVariant(""), uint32(0), false, IBusPreeditClear)
		e.wasPreeditVisible = false
	}

	// Lookup table update (paged by PageIndex / PageSize)
	pageSize := act.PageSize
	if pageSize <= 0 {
		pageSize = 5
	}
	pageIndex := act.PageIndex
	if pageIndex < 0 {
		pageIndex = 0
	}
	start := pageIndex * pageSize
	var pageCands []string
	var pageLabels []string
	if start < len(act.Candidates) {
		end := start + pageSize
		if end > len(act.Candidates) {
			end = len(act.Candidates)
		}
		slice := act.Candidates[start:end]
		pageCands = make([]string, len(slice))
		pageLabels = make([]string, len(slice))
		for i, c := range slice {
			pageCands[i] = c.Text
			pageLabels[i] = fmt.Sprintf("%d", i+1)
		}
	}

	if len(pageCands) > 0 {
		cursorInPage := act.CursorInPage
		if cursorInPage < 0 {
			cursorInPage = 0
		}
		if cursorInPage >= len(pageCands) {
			cursorInPage = len(pageCands) - 1
		}
		tbl := NewIBusLookupTable(
			uint32(pageSize),
			uint32(cursorInPage),
			true,
			true,
			IBusOrientationHorizontal,
			pageCands,
			pageLabels,
		)
		e.emit("UpdateLookupTable", dbus.MakeVariant(tbl), true)
		e.wasLookupVisible = true
	} else if e.wasLookupVisible {
		tbl := NewIBusLookupTable(uint32(pageSize), 0, false, true, IBusOrientationHorizontal, nil, nil)
		e.emit("UpdateLookupTable", dbus.MakeVariant(tbl), false)
		e.wasLookupVisible = false
	}

	// Auxiliary text update
	aux := act.AuxText
	if aux == "" {
		aux = act.StatusMessage
	}
	if aux != "" {
		e.emit("UpdateAuxiliaryText", NewIBusTextVariant(aux), true)
		e.wasAuxVisible = true
	} else if e.wasAuxVisible {
		e.emit("UpdateAuxiliaryText", NewIBusTextVariant(""), false)
		e.wasAuxVisible = false
	}

	// Property updates when mode/punc/scheme changes
	st := e.core.State()
	if act.Type == core.ActionModeChanged || st.Mode != e.lastMode {
		e.lastMode = st.Mode
		if e.propsRegistered {
			e.emit("UpdateProperty", dbus.MakeVariant(buildInputModeProp(st.Mode)))
		}
	}
	if act.Type == core.ActionModeChanged || st.Punc != e.lastPunc {
		e.lastPunc = st.Punc
		if e.propsRegistered {
			e.emit("UpdateProperty", dbus.MakeVariant(buildPuncProp(st.Punc)))
		}
	}
	if st.SchemeName != "" && st.SchemeName != e.lastScheme {
		e.lastScheme = st.SchemeName
		if e.propsRegistered {
			e.emit("UpdateProperty", dbus.MakeVariant(buildSchemeMenuProp(st.SchemeName)))
		}
	}
}

func (e *EngineService) hideUILocked() {
	if e.wasPreeditVisible {
		e.emit("UpdatePreeditText", NewIBusTextVariant(""), uint32(0), false, IBusPreeditClear)
		e.wasPreeditVisible = false
	}
	if e.wasLookupVisible {
		tbl := NewIBusLookupTable(5, 0, false, true, IBusOrientationHorizontal, nil, nil)
		e.emit("UpdateLookupTable", dbus.MakeVariant(tbl), false)
		e.wasLookupVisible = false
	}
	if e.wasAuxVisible {
		e.emit("UpdateAuxiliaryText", NewIBusTextVariant(""), false)
		e.wasAuxVisible = false
	}
}

func (e *EngineService) emitRegisterPropertiesLocked() {
	st := e.core.State()
	e.lastMode = st.Mode
	e.lastPunc = st.Punc
	e.lastScheme = st.SchemeName
	plist := NewIBusPropList(
		buildInputModeProp(st.Mode),
		buildPuncProp(st.Punc),
		buildSchemeMenuProp(st.SchemeName),
	)
	e.emit("RegisterProperties", dbus.MakeVariant(plist))
	e.propsRegistered = true
}

func buildInputModeProp(mode core.InputMode) IBusProperty {
	if mode == core.ModeEnglish {
		return NewIBusProperty(
			"InputMode",
			IBusPropTypeToggle,
			"ShuangPingPro · 英文模式",
			"",
			"ShuangPingPro 切换中/英文输入 (Shift / Ctrl+Space)",
			true,
			true,
			IBusPropStateUnchecked,
			NewIBusPropList(),
			"Pro英",
		)
	}
	return NewIBusProperty(
		"InputMode",
		IBusPropTypeToggle,
		"ShuangPingPro · 中文模式",
		"",
		"ShuangPingPro 切换中/英文输入 (Shift / Ctrl+Space)",
		true,
		true,
		IBusPropStateChecked,
		NewIBusPropList(),
		"Pro中",
	)
}

func buildPuncProp(punc core.PuncMode) IBusProperty {
	if punc == core.PuncEnglish {
		return NewIBusProperty(
			"Punctuation",
			IBusPropTypeToggle,
			"英文标点",
			"",
			"切换中/英文标点 (Ctrl+.)",
			true,
			true,
			IBusPropStateUnchecked,
			NewIBusPropList(),
			".",
		)
	}
	return NewIBusProperty(
		"Punctuation",
		IBusPropTypeToggle,
		"中文标点",
		"",
		"切换中/英文标点 (Ctrl+.)",
		true,
		true,
		IBusPropStateChecked,
		NewIBusPropList(),
		"。",
	)
}

type schemeMenuItem struct {
	id    string
	label string
}

var schemeMenuItems = []schemeMenuItem{
	{id: "ziranma", label: "自然码 (Ziranma)"},
	{id: "xiaohe", label: "小鹤 (XiaoHe)"},
	{id: "ms", label: "微软 (MS)"},
	{id: "ziguang", label: "紫光 (Ziguang)"},
	{id: "abc", label: "智能ABC (ABC)"},
	{id: "zwzx", label: "中文之星 (ZWZX)"},
	{id: "pyjj", label: "拼音加加 (PYJJ)"},
}

func buildSchemeMenuProp(activeScheme string) IBusProperty {
	normActive := strings.ToLower(strings.TrimSpace(activeScheme))
	activeLabel := activeScheme
	sub := make([]IBusProperty, 0, len(schemeMenuItems))
	for _, item := range schemeMenuItems {
		st := IBusPropStateUnchecked
		if normActive == item.id {
			st = IBusPropStateChecked
			activeLabel = item.label
		}
		sub = append(sub, NewIBusProperty(
			"ShuangpinScheme:"+item.id,
			IBusPropTypeRadio,
			item.label,
			"",
			item.label,
			true,
			true,
			st,
			NewIBusPropList(),
			"",
		))
	}
	if activeLabel == "" {
		activeLabel = "自然码 (Ziranma)"
	}
	return NewIBusProperty(
		"ShuangpinScheme",
		IBusPropTypeMenu,
		"ShuangPingPro 方案: "+activeLabel,
		"",
		"选择 ShuangPingPro 双拼方案",
		true,
		true,
		IBusPropStateUnchecked,
		NewIBusPropList(sub...),
		"Pro",
	)
}

func translateKeyEvent(keyval, keycode, state uint32) core.KeyEvent {
	var mods uint32
	if state&IBusShiftMask != 0 {
		mods |= core.ModShift
	}
	if state&IBusLockMask != 0 {
		mods |= core.ModLock
	}
	if state&IBusControlMask != 0 {
		mods |= core.ModControl
	}
	if state&IBusMod1Mask != 0 {
		mods |= core.ModAlt
	}
	if state&IBusSuperMask != 0 {
		mods |= core.ModSuper
	}
	isRelease := state&IBusReleaseMask != 0
	if isRelease {
		mods |= core.ModRelease
	}

	return core.KeyEvent{
		Keyval:    keyval,
		Keycode:   keycode,
		Modifiers: mods,
		IsRelease: isRelease,
		Char:      keyvalToRune(keyval),
		Name:      keyvalToName(keyval),
	}
}

func keyvalToRune(keyval uint32) rune {
	if keyval >= 0x0020 && keyval <= 0x007E {
		return rune(keyval)
	}
	// X11 keypad digits & operators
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
	// Unicode keysyms (0x01000000 + codepoint)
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
	case 0xFF0D:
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
	case 0xFFE9:
		return "Alt_L"
	case 0xFFEA:
		return "Alt_R"
	case 0xFFEB:
		return "Super_L"
	case 0xFFEC:
		return "Super_R"
	case 0xFF8D:
		return "KP_Enter"
	}
	if keyval >= 0x0021 && keyval <= 0x007E {
		return string(rune(keyval))
	}
	return ""
}

const factoryIntrospectXML = `<node>
  <interface name="org.freedesktop.IBus.Factory">
    <method name="CreateEngine">
      <arg direction="in" type="s" name="name"/>
      <arg direction="out" type="o"/>
    </method>
  </interface>
  <interface name="org.freedesktop.IBus.Service">
    <method name="Destroy"/>
  </interface>
</node>`

const engineIntrospectXML = `<node>
  <interface name="org.freedesktop.IBus.Engine">
    <method name="ProcessKeyEvent">
      <arg direction="in" type="u" name="keyval"/>
      <arg direction="in" type="u" name="keycode"/>
      <arg direction="in" type="u" name="state"/>
      <arg direction="out" type="b"/>
    </method>
    <method name="SetCursorLocation">
      <arg direction="in" type="i" name="x"/>
      <arg direction="in" type="i" name="y"/>
      <arg direction="in" type="i" name="w"/>
      <arg direction="in" type="i" name="h"/>
    </method>
    <method name="ProcessHandWritingEvent">
      <arg direction="in" type="ad" name="coordinates"/>
    </method>
    <method name="CancelHandWriting">
      <arg direction="in" type="u" name="n_strokes"/>
    </method>
    <method name="SetCapabilities">
      <arg direction="in" type="u" name="caps"/>
    </method>
    <method name="PropertyActivate">
      <arg direction="in" type="s" name="name"/>
      <arg direction="in" type="u" name="state"/>
    </method>
    <method name="PropertyShow">
      <arg direction="in" type="s" name="name"/>
    </method>
    <method name="PropertyHide">
      <arg direction="in" type="s" name="name"/>
    </method>
    <method name="CandidateClicked">
      <arg direction="in" type="u" name="index"/>
      <arg direction="in" type="u" name="button"/>
      <arg direction="in" type="u" name="state"/>
    </method>
    <method name="FocusIn"/>
    <method name="FocusInId">
      <arg direction="in" type="s" name="object_path"/>
      <arg direction="in" type="s" name="client"/>
    </method>
    <method name="FocusOut"/>
    <method name="FocusOutId">
      <arg direction="in" type="s" name="object_path"/>
    </method>
    <method name="Reset"/>
    <method name="Enable"/>
    <method name="Disable"/>
    <method name="PageUp"/>
    <method name="PageDown"/>
    <method name="CursorUp"/>
    <method name="CursorDown"/>
    <method name="SetSurroundingText">
      <arg direction="in" type="v" name="text"/>
      <arg direction="in" type="u" name="cursor_pos"/>
      <arg direction="in" type="u" name="anchor_pos"/>
    </method>
    <signal name="CommitText">
      <arg type="v" name="text"/>
    </signal>
    <signal name="UpdatePreeditText">
      <arg type="v" name="text"/>
      <arg type="u" name="cursor_pos"/>
      <arg type="b" name="visible"/>
      <arg type="u" name="mode"/>
    </signal>
    <signal name="UpdateAuxiliaryText">
      <arg type="v" name="text"/>
      <arg type="b" name="visible"/>
    </signal>
    <signal name="UpdateLookupTable">
      <arg type="v" name="table"/>
      <arg type="b" name="visible"/>
    </signal>
    <signal name="RegisterProperties">
      <arg type="v" name="props"/>
    </signal>
    <signal name="UpdateProperty">
      <arg type="v" name="prop"/>
    </signal>
    <signal name="ForwardKeyEvent">
      <arg type="u" name="keyval"/>
      <arg type="u" name="keycode"/>
      <arg type="u" name="state"/>
    </signal>
    <signal name="RequireSurroundingText"/>
    <property name="ContentType" type="(uu)" access="write"/>
    <property name="FocusId" type="(b)" access="read"/>
    <property name="ActiveSurroundingText" type="(b)" access="read"/>
  </interface>
  <interface name="org.freedesktop.IBus.Service">
    <method name="Destroy"/>
  </interface>
</node>`

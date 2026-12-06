package ibus

import (
	"fmt"

	"github.com/godbus/dbus/v5"
)

// IBus modifier masks from /usr/include/ibus-1.0/ibustypes.h.
const (
	IBusShiftMask   uint32 = 1 << 0
	IBusLockMask    uint32 = 1 << 1
	IBusControlMask uint32 = 1 << 2
	IBusMod1Mask    uint32 = 1 << 3
	IBusMod2Mask    uint32 = 1 << 4
	IBusMod3Mask    uint32 = 1 << 5
	IBusMod4Mask    uint32 = 1 << 6
	IBusMod5Mask    uint32 = 1 << 7
	IBusSuperMask   uint32 = 1 << 26
	IBusHyperMask   uint32 = 1 << 27
	IBusMetaMask    uint32 = 1 << 28
	IBusReleaseMask uint32 = 1 << 30
)

// IBus client capability flags from /usr/include/ibus-1.0/ibustypes.h.
const (
	IBusCapPreeditText     uint32 = 1 << 0
	IBusCapAuxiliaryText   uint32 = 1 << 1
	IBusCapLookupTable     uint32 = 1 << 2
	IBusCapFocus           uint32 = 1 << 3
	IBusCapProperty        uint32 = 1 << 4
	IBusCapSurroundingText uint32 = 1 << 5
	IBusCapOSK             uint32 = 1 << 6
	IBusCapSyncProcessKey  uint32 = 1 << 7
)

// IBusPreeditFocusMode values.
const (
	IBusPreeditClear  uint32 = 0
	IBusPreeditCommit uint32 = 1
)

// IBusOrientation values.
const (
	IBusOrientationHorizontal int32 = 0
	IBusOrientationVertical   int32 = 1
	IBusOrientationSystem     int32 = 2
)

// IBusAttrType and underline constants from /usr/include/ibus-1.0/ibusattribute.h.
const (
	IBusAttrTypeUnderline  uint32 = 1
	IBusAttrTypeForeground uint32 = 2
	IBusAttrTypeBackground uint32 = 3

	IBusAttrUnderlineNone   uint32 = 0
	IBusAttrUnderlineSingle uint32 = 1
	IBusAttrUnderlineDouble uint32 = 2
	IBusAttrUnderlineLow    uint32 = 3
	IBusAttrUnderlineError  uint32 = 4
)

// IBusPropType and IBusPropState from /usr/include/ibus-1.0/ibusproperty.h.
const (
	IBusPropTypeNormal    uint32 = 0
	IBusPropTypeToggle    uint32 = 1
	IBusPropTypeRadio     uint32 = 2
	IBusPropTypeMenu      uint32 = 3
	IBusPropTypeSeparator uint32 = 4

	IBusPropStateUnchecked    uint32 = 0
	IBusPropStateChecked      uint32 = 1
	IBusPropStateInconsistent uint32 = 2
)

// IBusAttribute matches GVariant signature (sa{sv}uuuu).
type IBusAttribute struct {
	TypeName   string
	Attrs      map[string]dbus.Variant
	AttrType   uint32
	Value      uint32
	StartIndex uint32
	EndIndex   uint32
}

// NewIBusAttribute constructs a serialized IBusAttribute.
func NewIBusAttribute(attrType, value, startIndex, endIndex uint32) IBusAttribute {
	return IBusAttribute{
		TypeName:   "IBusAttribute",
		Attrs:      map[string]dbus.Variant{},
		AttrType:   attrType,
		Value:      value,
		StartIndex: startIndex,
		EndIndex:   endIndex,
	}
}

// IBusAttrList matches GVariant signature (sa{sv}av).
type IBusAttrList struct {
	TypeName   string
	Attrs      map[string]dbus.Variant
	Attributes []dbus.Variant
}

// NewIBusAttrList constructs an IBusAttrList from attributes.
func NewIBusAttrList(attrs ...IBusAttribute) IBusAttrList {
	items := make([]dbus.Variant, len(attrs))
	for i, a := range attrs {
		items[i] = dbus.MakeVariant(a)
	}
	return IBusAttrList{
		TypeName:   "IBusAttrList",
		Attrs:      map[string]dbus.Variant{},
		Attributes: items,
	}
}

// IBusText matches GVariant signature (sa{sv}sv).
type IBusText struct {
	TypeName string
	Attrs    map[string]dbus.Variant
	Text     string
	AttrList dbus.Variant
}

// NewIBusText constructs an IBusText with optional attributes.
func NewIBusText(text string, attrs ...IBusAttribute) IBusText {
	return IBusText{
		TypeName: "IBusText",
		Attrs:    map[string]dbus.Variant{},
		Text:     text,
		AttrList: dbus.MakeVariant(NewIBusAttrList(attrs...)),
	}
}

// NewIBusTextVariant returns a dbus.Variant wrapping an IBusText.
func NewIBusTextVariant(text string, attrs ...IBusAttribute) dbus.Variant {
	return dbus.MakeVariant(NewIBusText(text, attrs...))
}

// UnwrapIBusText extracts the UTF-8 string (field [2]) from an IBusText dbus.Variant.
func UnwrapIBusText(v dbus.Variant) (string, error) {
	val := v.Value()
	if val == nil {
		return "", fmt.Errorf("ibus: nil variant for IBusText")
	}
	for {
		nested, ok := val.(dbus.Variant)
		if !ok {
			break
		}
		val = nested.Value()
	}

	switch x := val.(type) {
	case IBusText:
		if x.TypeName != "" && x.TypeName != "IBusText" {
			return "", fmt.Errorf("ibus: unexpected type name %q, want IBusText", x.TypeName)
		}
		return x.Text, nil
	case *IBusText:
		if x == nil {
			return "", fmt.Errorf("ibus: nil *IBusText")
		}
		if x.TypeName != "" && x.TypeName != "IBusText" {
			return "", fmt.Errorf("ibus: unexpected type name %q, want IBusText", x.TypeName)
		}
		return x.Text, nil
	case []interface{}:
		if len(x) < 3 {
			return "", fmt.Errorf("ibus: IBusText tuple too short (%d fields)", len(x))
		}
		if typeName, ok := x[0].(string); ok && typeName != "IBusText" {
			return "", fmt.Errorf("ibus: unexpected type name %q, want IBusText", typeName)
		}
		text, ok := x[2].(string)
		if !ok {
			return "", fmt.Errorf("ibus: IBusText field [2] has type %T, want string", x[2])
		}
		return text, nil
	default:
		return "", fmt.Errorf("ibus: unsupported IBusText variant value %T", val)
	}
}

// IBusLookupTable matches GVariant signature (sa{sv}uubbiavav).
type IBusLookupTable struct {
	TypeName      string
	Attrs         map[string]dbus.Variant
	PageSize      uint32
	CursorPos     uint32
	CursorVisible bool
	Round         bool
	Orientation   int32
	Candidates    []dbus.Variant
	Labels        []dbus.Variant
}

// NewIBusLookupTable constructs a serialized IBusLookupTable.
func NewIBusLookupTable(
	pageSize, cursorPos uint32,
	cursorVisible, round bool,
	orientation int32,
	candidates []string,
	labels []string,
) IBusLookupTable {
	candVars := make([]dbus.Variant, len(candidates))
	for i, c := range candidates {
		candVars[i] = NewIBusTextVariant(c)
	}
	labelVars := make([]dbus.Variant, len(labels))
	for i, l := range labels {
		labelVars[i] = NewIBusTextVariant(l)
	}
	return IBusLookupTable{
		TypeName:      "IBusLookupTable",
		Attrs:         map[string]dbus.Variant{},
		PageSize:      pageSize,
		CursorPos:     cursorPos,
		CursorVisible: cursorVisible,
		Round:         round,
		Orientation:   orientation,
		Candidates:    candVars,
		Labels:        labelVars,
	}
}

// IBusPropList matches GVariant signature (sa{sv}av).
type IBusPropList struct {
	TypeName   string
	Attrs      map[string]dbus.Variant
	Properties []dbus.Variant
}

// NewIBusPropList constructs a serialized IBusPropList.
func NewIBusPropList(props ...IBusProperty) IBusPropList {
	items := make([]dbus.Variant, len(props))
	for i, p := range props {
		items[i] = dbus.MakeVariant(p)
	}
	return IBusPropList{
		TypeName:   "IBusPropList",
		Attrs:      map[string]dbus.Variant{},
		Properties: items,
	}
}

// IBusProperty matches GVariant signature (sa{sv}suvsvbbuvv).
type IBusProperty struct {
	TypeName  string
	Attrs     map[string]dbus.Variant
	Key       string
	PropType  uint32
	Label     dbus.Variant
	Icon      string
	Tooltip   dbus.Variant
	Sensitive bool
	Visible   bool
	State     uint32
	SubProps  dbus.Variant
	Symbol    dbus.Variant
}

// NewIBusProperty constructs a serialized IBusProperty.
func NewIBusProperty(
	key string,
	propType uint32,
	label string,
	icon string,
	tooltip string,
	sensitive, visible bool,
	state uint32,
	subProps IBusPropList,
	symbol string,
) IBusProperty {
	if subProps.TypeName == "" {
		subProps = NewIBusPropList()
	}
	return IBusProperty{
		TypeName:  "IBusProperty",
		Attrs:     map[string]dbus.Variant{},
		Key:       key,
		PropType:  propType,
		Label:     NewIBusTextVariant(label),
		Icon:      icon,
		Tooltip:   NewIBusTextVariant(tooltip),
		Sensitive: sensitive,
		Visible:   visible,
		State:     state,
		SubProps:  dbus.MakeVariant(subProps),
		Symbol:    NewIBusTextVariant(symbol),
	}
}

// IBusEngineDesc matches GVariant signature (sa{sv}ssssssssussssssss).
type IBusEngineDesc struct {
	TypeName      string
	Attrs         map[string]dbus.Variant
	Name          string
	LongName      string
	Description   string
	Language      string
	License       string
	Author        string
	Icon          string
	Layout        string
	Rank          uint32
	Hotkeys       string
	Symbol        string
	Setup         string
	LayoutVariant string
	LayoutOption  string
	Version       string
	TextDomain    string
	IconPropKey   string
}

// IBusComponent matches GVariant signature (sa{sv}ssssssssavav).
type IBusComponent struct {
	TypeName      string
	Attrs         map[string]dbus.Variant
	Name          string
	Description   string
	Version       string
	License       string
	Author        string
	Homepage      string
	Exec          string
	TextDomain    string
	ObservedPaths []dbus.Variant
	Engines       []dbus.Variant
}

// NewShuangpinComponent builds the IBusComponent descriptor used for standalone registration.
func NewShuangpinComponent(execCmd string) IBusComponent {
	eng := IBusEngineDesc{
		TypeName:    "IBusEngineDesc",
		Attrs:       map[string]dbus.Variant{},
		Name:        "ShuangPingPro",
		LongName:    "ShuangPingPro (双拼Pro)",
		Description: "ShuangPingPro - Pure-Go Chinese Shuangpin Input Method",
		Language:    "zh",
		License:     "MIT",
		Author:      "ShuangPingPro",
		Layout:      "us",
		Rank:        99,
		Symbol:      "Pro",
		Version:     "0.1.0",
		TextDomain:  "shuangpingpro",
		IconPropKey: "InputMode",
	}
	return IBusComponent{
		TypeName:      "IBusComponent",
		Attrs:         map[string]dbus.Variant{},
		Name:          "org.freedesktop.IBus.ShuangPingPro",
		Description:   "ShuangPingPro Pure-Go Input Method Component",
		Version:       "0.1.0",
		License:       "MIT",
		Author:        "ShuangPingPro",
		Exec:          execCmd,
		TextDomain:    "shuangpingpro",
		ObservedPaths: []dbus.Variant{},
		Engines:       []dbus.Variant{dbus.MakeVariant(eng)},
	}
}

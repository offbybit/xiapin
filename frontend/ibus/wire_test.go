package ibus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestWireSignaturesMatchLibIBus(t *testing.T) {
	attr := NewIBusAttribute(IBusAttrTypeUnderline, IBusAttrUnderlineSingle, 0, 5)
	if got, want := dbus.SignatureOf(attr).String(), "(sa{sv}uuuu)"; got != want {
		t.Fatalf("IBusAttribute signature = %q, want %q", got, want)
	}

	attrList := NewIBusAttrList(attr)
	if got, want := dbus.SignatureOf(attrList).String(), "(sa{sv}av)"; got != want {
		t.Fatalf("IBusAttrList signature = %q, want %q", got, want)
	}

	txt := NewIBusText("hello", attr)
	if got, want := dbus.SignatureOf(txt).String(), "(sa{sv}sv)"; got != want {
		t.Fatalf("IBusText signature = %q, want %q", got, want)
	}

	tbl := NewIBusLookupTable(5, 0, true, true, IBusOrientationHorizontal, []string{"双拼"}, []string{"1"})
	if got, want := dbus.SignatureOf(tbl).String(), "(sa{sv}uubbiavav)"; got != want {
		t.Fatalf("IBusLookupTable signature = %q, want %q", got, want)
	}

	prop := NewIBusProperty("InputMode", IBusPropTypeToggle, "中文模式", "", "Switch", true, true, IBusPropStateChecked, NewIBusPropList(), "中")
	if got, want := dbus.SignatureOf(prop).String(), "(sa{sv}suvsvbbuvv)"; got != want {
		t.Fatalf("IBusProperty signature = %q, want %q", got, want)
	}

	plist := NewIBusPropList(prop)
	if got, want := dbus.SignatureOf(plist).String(), "(sa{sv}av)"; got != want {
		t.Fatalf("IBusPropList signature = %q, want %q", got, want)
	}

	comp := NewShuangpinComponent("/usr/local/bin/ibus-engine-shuangpin --ibus")
	if got, want := dbus.SignatureOf(comp).String(), "(sa{sv}ssssssssavav)"; got != want {
		t.Fatalf("IBusComponent signature = %q, want %q", got, want)
	}
	if len(comp.Engines) != 1 {
		t.Fatalf("expected 1 engine in component, got %d", len(comp.Engines))
	}
	if got, want := comp.Engines[0].Signature().String(), "(sa{sv}ssssssssussssssss)"; got != want {
		t.Fatalf("IBusEngineDesc signature = %q, want %q", got, want)
	}
}

func TestUnwrapIBusText(t *testing.T) {
	v := NewIBusTextVariant("测试文本")
	got, err := UnwrapIBusText(v)
	if err != nil || got != "测试文本" {
		t.Fatalf("UnwrapIBusText(struct) = (%q, %v), want (%q, nil)", got, err, "测试文本")
	}

	// Simulate godbus wire-decoded tuple ([]interface{})
	decoded := dbus.MakeVariant([]interface{}{
		"IBusText",
		map[string]dbus.Variant{},
		"光标前文本",
		dbus.MakeVariant([]interface{}{"IBusAttrList", map[string]dbus.Variant{}, []dbus.Variant{}}),
	})
	got, err = UnwrapIBusText(decoded)
	if err != nil || got != "光标前文本" {
		t.Fatalf("UnwrapIBusText(tuple) = (%q, %v), want (%q, nil)", got, err, "光标前文本")
	}

	// Nested variant
	nested := dbus.MakeVariant(decoded)
	got, err = UnwrapIBusText(nested)
	if err != nil || got != "光标前文本" {
		t.Fatalf("UnwrapIBusText(nested) = (%q, %v), want (%q, nil)", got, err, "光标前文本")
	}

	// Error cases
	if _, err := UnwrapIBusText(dbus.Variant{}); err == nil {
		t.Fatal("expected error for zero dbus.Variant")
	}
	badType := dbus.MakeVariant([]interface{}{"IBusLookupTable", map[string]dbus.Variant{}, "abc"})
	if _, err := UnwrapIBusText(badType); err == nil {
		t.Fatal("expected error for wrong IBus type name")
	}
	badField := dbus.MakeVariant([]interface{}{"IBusText", map[string]dbus.Variant{}, uint32(123)})
	if _, err := UnwrapIBusText(badField); err == nil {
		t.Fatal("expected error for non-string field [2]")
	}
}

func TestDiscoverAddressFromEnvAndDir(t *testing.T) {
	t.Setenv("IBUS_ADDRESS", "unix:abstract=/tmp/ibus-test")
	addr, err := DiscoverAddress()
	if err != nil || addr != "unix:abstract=/tmp/ibus-test" {
		t.Fatalf("DiscoverAddress() with env = (%q, %v)", addr, err)
	}

	dir := t.TempDir()
	machineID := "abc123456789"
	busFile0 := filepath.Join(dir, machineID+"-unix-0")
	busFile1 := filepath.Join(dir, machineID+"-unix-1")
	pid := os.Getpid()
	content0 := "IBUS_ADDRESS='unix:path=/tmp/ibus-0'\nIBUS_DAEMON_PID=" + itoa(pid) + "\n"
	content1 := "IBUS_ADDRESS=unix:path=/tmp/ibus-1\nIBUS_DAEMON_PID=99999999\n"
	if err := os.WriteFile(busFile0, []byte(content0), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(busFile1, []byte(content1), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := discoverAddressFromDir(dir, machineID, ":0")
	if err != nil || got != "unix:path=/tmp/ibus-0" {
		t.Fatalf("discoverAddressFromDir() = (%q, %v), want unix:path=/tmp/ibus-0", got, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

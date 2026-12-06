package acceptance_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
	_ "github.com/mattn/go-sqlite3"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/userdb"
)

type fileFingerprint struct {
	sha256  [32]byte
	size    int64
	modTime time.Time
}

func fingerprintFile(t *testing.T, path string) fileFingerprint {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return fileFingerprint{
		sha256:  sha256.Sum256(data),
		size:    info.Size(),
		modTime: info.ModTime(),
	}
}

func assertFingerprintUnchanged(t *testing.T, path string, before fileFingerprint) {
	t.Helper()
	after := fingerprintFile(t, path)
	if after.sha256 != before.sha256 || after.size != before.size || !after.modTime.Equal(before.modTime) {
		t.Fatalf("source/system file %s was modified! before=%+v after=%+v", path, before, after)
	}
}

// runMigrate discovers CLI flags from `tools/migrate -h` and executes migration
// into userDir without touching srcPath.
func runMigrate(t *testing.T, root, format, srcPath, userDir string) {
	t.Helper()
	helpCmd := exec.Command("go", "run", "./tools/migrate", "-h")
	helpCmd.Dir = root
	helpCmd.Env = append(os.Environ(), "GOPROXY=off")
	helpOutBytes, _ := helpCmd.CombinedOutput()
	helpText := string(helpOutBytes)

	hasFlag := func(name string) bool {
		return strings.Contains(helpText, "-"+name)
	}

	var args []string
	// Output userdb directory flag.
	switch {
	case hasFlag("userdb"):
		args = append(args, "-userdb", userDir)
	case hasFlag("out"):
		args = append(args, "-out", userDir)
	case hasFlag("dir"):
		args = append(args, "-dir", userDir)
	case hasFlag("dest"):
		args = append(args, "-dest", userDir)
	}

	// Source & format flags.
	switch {
	case hasFlag(format):
		args = append(args, "-"+format, srcPath)
	case hasFlag("format") && hasFlag("src"):
		args = append(args, "-format", format, "-src", srcPath)
	case hasFlag("format") && hasFlag("in"):
		args = append(args, "-format", format, "-in", srcPath)
	case hasFlag("format") && hasFlag("input"):
		args = append(args, "-format", format, "-input", srcPath)
	case hasFlag("type") && hasFlag("src"):
		args = append(args, "-type", format, "-src", srcPath)
	case hasFlag("type") && hasFlag("in"):
		args = append(args, "-type", format, "-in", srcPath)
	case hasFlag("type") && hasFlag("input"):
		args = append(args, "-type", format, "-input", srcPath)
	case hasFlag("from") && hasFlag("src"):
		args = append(args, "-from", format, "-src", srcPath)
	default:
		args = append(args, srcPath)
	}

	cmd := exec.Command("go", append([]string{"run", "./tools/migrate"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOPROXY=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tools/migrate %v failed: %v\noutput:\n%s\nhelp:\n%s", args, err, string(out), helpText)
	}
}

func TestLosslessMigrationUntouchedSourcesAndTop1Ranking(t *testing.T) {
	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	srcDir := t.TempDir()
	userDir := t.TempDir()

	// 1. Create synthetic Rime userdb fixture with a high-frequency custom phrase.
	rimePath := filepath.Join(srcDir, "luna_pinyin.userdb.txt")
	rimeContent := strings.Join([]string{
		"# Rime user dictionary",
		"#@/db_name\tluna_pinyin",
		"ce shi\t测式迁移\tc=9999 d=9999 t=1700000000",
		"shuang pin\t双拼迁移\tc=8888 d=8888 t=1700000000",
		"",
	}, "\n")
	if err := os.WriteFile(rimePath, []byte(rimeContent), 0o600); err != nil {
		t.Fatal(err)
	}
	rimeFP := fingerprintFile(t, rimePath)

	// 2. Create synthetic IBus-Pinyin SQLite user.db fixture matching android.db py_phrase_1 schema.
	// Verified (s, y) IDs from /usr/share/pyzy/db/android.db: ce=(2,29), shi=(17,34).
	ibusDBPath := filepath.Join(srcDir, "ibus-user.db")
	db, err := sql.Open("sqlite3", ibusDBPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE py_phrase_1 (phrase TEXT, freq INTEGER, s0 INTEGER, y0 INTEGER, s1 INTEGER, y1 INTEGER);
INSERT INTO py_phrase_1 (phrase, freq, s0, y0, s1, y1) VALUES ('伊布迁词', 5000, 2, 29, 17, 34);`)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ibusFP := fingerprintFile(t, ibusDBPath)

	// Also fingerprint real host IM files to verify zero collateral modification.
	var hostCheck []struct {
		path string
		fp   fileFingerprint
	}
	for _, p := range []string{
		"/usr/share/fcitx/pinyin/sp.dat",
		"/usr/share/pyzy/db/android.db",
		"/usr/share/ibus/component/pinyin.xml",
	} {
		if _, err := os.Stat(p); err == nil {
			hostCheck = append(hostCheck, struct {
				path string
				fp   fileFingerprint
			}{path: p, fp: fingerprintFile(t, p)})
		}
	}

	// Run Rime migration twice (verify idempotency + source untouched).
	runMigrate(t, root, "rime", rimePath, userDir)
	assertFingerprintUnchanged(t, rimePath, rimeFP)

	u1, err := userdb.Open(userDir)
	if err != nil {
		t.Fatalf("userdb.Open after rime migrate: %v", err)
	}
	entries := u1.Lookup("shuang pin", 16, nil)
	foundMigrated := false
	for _, e := range entries {
		if e.Text == "双拼迁移" && e.Freq > 0 {
			foundMigrated = true
		}
	}
	if !foundMigrated {
		t.Fatalf("migrated Rime phrase \"双拼迁移\" not found in userdb: %+v", entries)
	}
	statsBefore := u1.Stats()
	_ = u1.Close()

	// Re-run Rime migration to verify idempotency.
	runMigrate(t, root, "rime", rimePath, userDir)
	assertFingerprintUnchanged(t, rimePath, rimeFP)

	// Run IBus-Pinyin SQLite migration.
	runMigrate(t, root, "ibus", ibusDBPath, userDir)
	assertFingerprintUnchanged(t, ibusDBPath, ibusFP)

	u2, err := userdb.Open(userDir)
	if err != nil {
		t.Fatalf("userdb.Open after ibus migrate: %v", err)
	}
	defer u2.Close()
	statsAfter := u2.Stats()
	if statsAfter.EntryCount < statsBefore.EntryCount {
		t.Errorf("unexpected entry count drop after idempotent+ibus migrate: before=%d after=%d", statsBefore.EntryCount, statsAfter.EntryCount)
	}

	// Verify migrated high-frequency phrase ranks Top-1 in the real Engine!
	d, err := dict.Open(dictPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userDir
	eng, err := core.NewEngine(cfg, core.EngineDeps{Dict: d, User: u2})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	act := typeASCII(eng, "udpn")
	if len(act.Candidates) == 0 || act.Candidates[0].Text != "双拼迁移" {
		var top []string
		for i := 0; i < len(act.Candidates) && i < 5; i++ {
			top = append(top, act.Candidates[i].Text)
		}
		t.Errorf("migrated Rime phrase \"双拼迁移\" did not rank Top-1 for \"udpn\"; top=%v", top)
	}

	eng.Reset()
	act2 := typeASCII(eng, "ceui")
	if candidateIndex(act2.Candidates, "测式迁移") < 0 {
		t.Errorf("migrated Rime phrase \"测式迁移\" missing for \"ceui\"")
	}
	if candidateIndex(act2.Candidates, "伊布迁词") < 0 {
		t.Errorf("migrated IBus-Pinyin SQLite phrase \"伊布迁词\" missing for \"ceui\"")
	}

	for _, hc := range hostCheck {
		assertFingerprintUnchanged(t, hc.path, hc.fp)
	}
}

func TestIBusXMLAndNonDestructiveInstallUninstall(t *testing.T) {
	root := repoRoot(t)
	_ = ensureDictPath(t) // ensure dictbuild works; Makefile dict may also exist

	// Ensure scripts/*.sh exist and pass bash -n syntax validation.
	scriptsDir := filepath.Join(root, "scripts")
	entries, err := os.ReadDir(scriptsDir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", scriptsDir, err)
	}
	shCount := 0
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".sh") {
			shCount++
			p := filepath.Join(scriptsDir, ent.Name())
			cmd := exec.Command("bash", "-n", p)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("bash -n %s failed: %v\n%s", p, err, string(out))
			}
		}
	}
	if shCount == 0 {
		t.Errorf("expected at least one .sh coexistence script in %s", scriptsDir)
	}

	// Build binaries via `make build`.
	buildCmd := exec.Command("make", "build")
	buildCmd.Dir = root
	buildCmd.Env = append(os.Environ(), "GOPROXY=off")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("make build failed: %v\n%s", err, string(out))
	}
	for _, bin := range []string{"dictbuild", "migrate", "ime-cli", "ibus-engine-shuangpin"} {
		binPath := filepath.Join(root, "bin", bin)
		info, err := os.Stat(binPath)
		if err != nil {
			t.Fatalf("missing built binary %s: %v", binPath, err)
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("binary %s is not executable", binPath)
		}
	}

	// Pre-populate fake existing IM configs in isolated fakeHome and verify install/uninstall
	// leave every single pre-existing file untouched.
	fakeHome := t.TempDir()
	preserved := []string{
		filepath.Join(fakeHome, ".config", "ibus", "bus", "existing.conf"),
		filepath.Join(fakeHome, ".config", "fcitx", "config"),
		filepath.Join(fakeHome, ".local", "share", "fcitx", "pinyin", "pyusrphrase.mb"),
		filepath.Join(fakeHome, ".xinputrc"),
	}
	fps := make(map[string]fileFingerprint, len(preserved))
	for _, p := range preserved {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("existing-im-data-"+filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
		fps[p] = fingerprintFile(t, p)
	}

	// If data/shuangpin.dict doesn't exist yet, symlink or pass dict; `make install` may expect data/shuangpin.dict.
	dataDict := filepath.Join(root, "data", "shuangpin.dict")
	if _, err := os.Stat(dataDict); err != nil {
		if err := os.MkdirAll(filepath.Dir(dataDict), 0o755); err == nil {
			if srcBytes, rerr := os.ReadFile(ensureDictPath(t)); rerr == nil {
				_ = os.WriteFile(dataDict, srcBytes, 0o644)
			}
		}
	}

	env := append(os.Environ(), "GOPROXY=off", "HOME="+fakeHome)
	installCmd := exec.Command("make", "install")
	installCmd.Dir = root
	installCmd.Env = env
	if out, err := installCmd.CombinedOutput(); err != nil {
		t.Fatalf("make install failed: %v\n%s", err, string(out))
	}

	installedBin := filepath.Join(fakeHome, ".local", "bin", "ibus-engine-shuangpin")
	if info, err := os.Stat(installedBin); err != nil || info.Mode()&0o111 == 0 {
		t.Errorf("installed binary missing or not executable at %s: %v", installedBin, err)
	}

	xmlPath := filepath.Join(fakeHome, ".local", "share", "ibus", "component", "shuangpingpro.xml")
	xmlBytes, err := os.ReadFile(xmlPath)
	if err != nil {
		t.Fatalf("missing installed component XML %s: %v", xmlPath, err)
	}
	var comp struct {
		XMLName xml.Name `xml:"component"`
		Name    string   `xml:"name"`
		Exec    string   `xml:"exec"`
		Engines struct {
			Engine []struct {
				Name     string `xml:"name"`
				Language string `xml:"language"`
				Layout   string `xml:"layout"`
			} `xml:"engine"`
		} `xml:"engines"`
	}
	if err := xml.Unmarshal(xmlBytes, &comp); err != nil {
		t.Fatalf("invalid shuangpingpro.xml: %v\n%s", err, string(xmlBytes))
	}
	if !strings.Contains(comp.Exec, "ibus-engine-shuangpin") {
		t.Errorf("shuangpingpro.xml <exec> = %q, expected ibus-engine-shuangpin", comp.Exec)
	}
	if len(comp.Engines.Engine) == 0 || comp.Engines.Engine[0].Name != "ShuangPingPro" {
		t.Errorf("shuangpingpro.xml missing ShuangPingPro engine entry: %+v", comp.Engines.Engine)
	}

	for _, p := range preserved {
		assertFingerprintUnchanged(t, p, fps[p])
	}

	// Uninstall and verify clean removal + preserved files still untouched.
	uninstallCmd := exec.Command("make", "uninstall")
	uninstallCmd.Dir = root
	uninstallCmd.Env = env
	if out, err := uninstallCmd.CombinedOutput(); err != nil {
		t.Fatalf("make uninstall failed: %v\n%s", err, string(out))
	}
	if _, err := os.Stat(xmlPath); !os.IsNotExist(err) {
		t.Errorf("expected %s removed after make uninstall", xmlPath)
	}
	if _, err := os.Stat(installedBin); !os.IsNotExist(err) {
		t.Errorf("expected %s removed after make uninstall", installedBin)
	}
	for _, p := range preserved {
		assertFingerprintUnchanged(t, p, fps[p])
	}
}

type mockIBusRoot struct{}

func (m *mockIBusRoot) RegisterComponent(_ dbus.Variant) *dbus.Error {
	return nil
}

func TestIBusDBusWireAndSurroundingTextHook(t *testing.T) {
	if _, err := exec.LookPath("dbus-daemon"); err != nil {
		t.Skip("dbus-daemon not installed")
	}

	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	binPath := filepath.Join(root, "bin", "ibus-engine-shuangpin")
	if _, err := os.Stat(binPath); err != nil {
		buildCmd := exec.Command("make", "build")
		buildCmd.Dir = root
		buildCmd.Env = append(os.Environ(), "GOPROXY=off")
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("make build: %v\n%s", err, string(out))
		}
	}

	tmpDir := t.TempDir()
	busAddr := fmt.Sprintf("unix:path=%s/ibus-test-bus", tmpDir)
	dbusCmd := exec.Command("dbus-daemon", "--session", "--nopidfile", "--nofork", "--address="+busAddr)
	if err := dbusCmd.Start(); err != nil {
		t.Fatalf("start private dbus-daemon: %v", err)
	}
	defer func() {
		if dbusCmd.Process != nil {
			_ = dbusCmd.Process.Kill()
			_ = dbusCmd.Wait()
		}
	}()

	// Wait for bus socket.
	var clientConn *dbus.Conn
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c, err := dbus.Dial(busAddr)
		if err == nil {
			if err = c.Auth(nil); err == nil {
				if err = c.Hello(); err == nil {
					clientConn = c
					break
				}
			}
			_ = c.Close()
		}
		time.Sleep(25 * time.Millisecond)
	}
	if clientConn == nil {
		t.Fatalf("failed to connect to private dbus-daemon at %s", busAddr)
	}
	defer clientConn.Close()

	// Export minimal mock org.freedesktop.IBus in case engine invokes RegisterComponent.
	_, _ = clientConn.RequestName("org.freedesktop.IBus", 0)
	_ = clientConn.Export(&mockIBusRoot{}, "/org/freedesktop/IBus", "org.freedesktop.IBus")

	// Prepare isolated HOME with shuangpin.dict at default path.
	fakeHome := filepath.Join(tmpDir, "home")
	defaultDictDst := filepath.Join(fakeHome, ".local", "share", "shuangpin", "shuangpin.dict")
	if err := os.MkdirAll(filepath.Dir(defaultDictDst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dictPath, defaultDictDst); err != nil {
		t.Fatal(err)
	}

	// Check if --ibus flag is accepted.
	var engArgs []string
	helpOut, _ := exec.Command(binPath, "-h").CombinedOutput()
	if bytes.Contains(helpOut, []byte("ibus")) {
		engArgs = append(engArgs, "--ibus")
	}

	var stderrBuf bytes.Buffer
	engCmd := exec.Command(binPath, engArgs...)
	engCmd.Env = append(os.Environ(), "HOME="+fakeHome, "IBUS_ADDRESS="+busAddr)
	engCmd.Stderr = &stderrBuf
	if err := engCmd.Start(); err != nil {
		t.Fatalf("start ibus-engine-shuangpin: %v", err)
	}
	defer func() {
		if engCmd.Process != nil {
			_ = engCmd.Process.Kill()
			_ = engCmd.Wait()
		}
	}()

	// Wait for org.freedesktop.IBus.ShuangPingPro on the private bus.
	const serviceName = "org.freedesktop.IBus.ShuangPingPro"
	registered := false
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var names []string
		if err := clientConn.BusObject().Call("org.freedesktop.DBus.ListNames", 0).Store(&names); err == nil {
			for _, n := range names {
				if n == serviceName {
					registered = true
					break
				}
			}
		}
		if registered {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !registered {
		t.Fatalf("%s did not register on private IBus D-Bus; stderr:\n%s", serviceName, stderrBuf.String())
	}

	// CreateEngine via IBus Factory.
	var enginePath dbus.ObjectPath
	factoryObj := clientConn.Object(serviceName, "/org/freedesktop/IBus/Factory")
	if err := factoryObj.Call("org.freedesktop.IBus.Factory.CreateEngine", 0, "ShuangPingPro").Store(&enginePath); err != nil {
		t.Fatalf("Factory.CreateEngine: %v", err)
	}
	if enginePath == "" {
		t.Fatalf("empty engine object path returned")
	}

	if err := clientConn.AddMatchSignal(dbus.WithMatchObjectPath(enginePath)); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	sigCh := make(chan *dbus.Signal, 64)
	clientConn.Signal(sigCh)

	engObj := clientConn.Object(serviceName, enginePath)

	// Enable() should emit RequireSurroundingText.
	if err := engObj.Call("org.freedesktop.IBus.Engine.Enable", 0).Err; err != nil {
		t.Fatalf("Engine.Enable: %v", err)
	}
	waitSignal := func(member string) *dbus.Signal {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			select {
			case s := <-sigCh:
				if strings.HasSuffix(s.Name, "."+member) {
					return s
				}
			case <-timer.C:
				t.Fatalf("timed out waiting for signal %s", member)
				return nil
			}
		}
	}
	waitSignal("RequireSurroundingText")

	// ActiveSurroundingText D-Bus property check.
	var propVal dbus.Variant
	if err := engObj.Call("org.freedesktop.DBus.Properties.Get", 0, "org.freedesktop.IBus.Engine", "ActiveSurroundingText").Store(&propVal); err != nil {
		t.Fatalf("Properties.Get(ActiveSurroundingText): %v", err)
	}
	switch v := propVal.Value().(type) {
	case bool:
		if !v {
			t.Errorf("ActiveSurroundingText = false, want true")
		}
	case []interface{}:
		if len(v) == 0 || v[0] != true {
			t.Errorf("ActiveSurroundingText tuple = %#v, want [true]", v)
		}
	default:
		t.Errorf("unexpected ActiveSurroundingText variant type %T (%#v)", propVal.Value(), propVal.Value())
	}

	if err := engObj.Call("org.freedesktop.IBus.Engine.FocusIn", 0).Err; err != nil {
		t.Fatalf("Engine.FocusIn: %v", err)
	}

	// Send SetSurroundingText with standard libibus IBusText GVariant struct (sa{sv}sv).
	type wireAttrList struct {
		Name  string
		Attrs map[string]dbus.Variant
		List  []dbus.Variant
	}
	type wireIBusText struct {
		Name  string
		Attrs map[string]dbus.Variant
		Text  string
		AttrL dbus.Variant
	}
	attrList := dbus.MakeVariant(wireAttrList{
		Name:  "IBusAttrList",
		Attrs: map[string]dbus.Variant{},
		List:  []dbus.Variant{},
	})
	ibusText := dbus.MakeVariant(wireIBusText{
		Name:  "IBusText",
		Attrs: map[string]dbus.Variant{},
		Text:  "我想",
		AttrL: attrList,
	})
	if err := engObj.Call("org.freedesktop.IBus.Engine.SetSurroundingText", 0, ibusText, uint32(2), uint32(2)).Err; err != nil {
		t.Fatalf("SetSurroundingText: %v", err)
	}

	// ProcessKeyEvent: 'u', 'd', 'p', 'n', then ' ' to commit.
	for _, kv := range []uint32{'u', 'd', 'p', 'n'} {
		var handled bool
		if err := engObj.Call("org.freedesktop.IBus.Engine.ProcessKeyEvent", 0, kv, uint32(0), uint32(0)).Store(&handled); err != nil {
			t.Fatalf("ProcessKeyEvent(%c): %v", kv, err)
		}
		if !handled {
			t.Errorf("ProcessKeyEvent(%c) returned handled=false", kv)
		}
	}
	waitSignal("UpdateLookupTable")

	var spaceHandled bool
	if err := engObj.Call("org.freedesktop.IBus.Engine.ProcessKeyEvent", 0, uint32(' '), uint32(0), uint32(0)).Store(&spaceHandled); err != nil {
		t.Fatalf("ProcessKeyEvent(space): %v", err)
	}
	if !spaceHandled {
		t.Errorf("ProcessKeyEvent(space) returned handled=false")
	}
	commitSig := waitSignal("CommitText")
	if len(commitSig.Body) == 0 {
		t.Fatalf("CommitText signal had empty body")
	}
	committed := extractTextFromDBusVariant(commitSig.Body[0])
	if committed == "" || !utf8.ValidString(committed) {
		t.Errorf("unexpected CommitText wire payload: %#v -> %q", commitSig.Body[0], committed)
	}
}

func extractTextFromDBusVariant(v interface{}) string {
	if dv, ok := v.(dbus.Variant); ok {
		v = dv.Value()
	}
	if fields, ok := v.([]interface{}); ok && len(fields) >= 3 {
		if s, ok := fields[2].(string); ok {
			return s
		}
	}
	return ""
}

package ibus

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/godbus/dbus/v5"
)

const (
	// BusServiceName is the well-known D-Bus name owned by this component on the IBus private bus.
	BusServiceName = "org.freedesktop.IBus.ShuangPingPro"

	ibusDaemonService = "org.freedesktop.IBus"
	ibusDaemonPath    = dbus.ObjectPath("/org/freedesktop/IBus")
)

// DiscoverAddress finds the IBus private D-Bus address using:
//  1. $IBUS_ADDRESS
//  2. ~/.config/ibus/bus/<machine-id>-*
//  3. `ibus address` command fallback
func DiscoverAddress() (string, error) {
	if addr := strings.TrimSpace(os.Getenv("IBUS_ADDRESS")); addr != "" {
		return addr, nil
	}

	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		if addr, err := discoverAddressFromDir(filepath.Join(home, ".config", "ibus", "bus"), readMachineID(), os.Getenv("DISPLAY")); err == nil && addr != "" {
			return addr, nil
		}
	}

	if out, err := exec.Command("ibus", "address").Output(); err == nil {
		if addr := strings.TrimSpace(string(out)); addr != "" {
			return addr, nil
		}
	}

	return "", errors.New("ibus: could not discover IBus bus address ($IBUS_ADDRESS unset, no active ~/.config/ibus/bus/* entry, and `ibus address` failed)")
}

func readMachineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		b, err := os.ReadFile(p)
		if err == nil {
			if id := strings.TrimSpace(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}

func discoverAddressFromDir(busDir, machineID, display string) (string, error) {
	entries, err := os.ReadDir(busDir)
	if err != nil {
		return "", err
	}

	type candidate struct {
		path    string
		addr    string
		pid     int
		alive   bool
		modTime int64
		dispHit bool
	}

	dispSuffix := ""
	if display != "" {
		// DISPLAY is typically ":0" or ":0.0" -> IBus bus filenames end with "-0" or "-unix-0"
		d := strings.TrimPrefix(display, ":")
		if idx := strings.IndexByte(d, '.'); idx >= 0 {
			d = d[:idx]
		}
		if d != "" {
			dispSuffix = "-" + d
		}
	}

	var cands []candidate
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if machineID != "" && !strings.HasPrefix(name, machineID+"-") {
			continue
		}
		fullPath := filepath.Join(busDir, name)
		addr, pid, err := parseBusFile(fullPath)
		if err != nil || addr == "" {
			continue
		}
		info, err := ent.Info()
		var mtime int64
		if err == nil {
			mtime = info.ModTime().UnixNano()
		}
		alive := pid <= 0 || processAlive(pid)
		dispHit := dispSuffix != "" && strings.HasSuffix(name, dispSuffix)
		cands = append(cands, candidate{
			path:    fullPath,
			addr:    addr,
			pid:     pid,
			alive:   alive,
			modTime: mtime,
			dispHit: dispHit,
		})
	}

	if len(cands) == 0 {
		return "", fmt.Errorf("no matching bus file in %s", busDir)
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].alive != cands[j].alive {
			return cands[i].alive
		}
		if cands[i].dispHit != cands[j].dispHit {
			return cands[i].dispHit
		}
		return cands[i].modTime > cands[j].modTime
	})

	return cands[0].addr, nil
}

func parseBusFile(path string) (addr string, pid int, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "IBUS_ADDRESS=") {
			v := strings.TrimPrefix(line, "IBUS_ADDRESS=")
			addr = strings.Trim(strings.TrimSpace(v), `"'`)
		} else if strings.HasPrefix(line, "IBUS_DAEMON_PID=") {
			v := strings.TrimPrefix(line, "IBUS_DAEMON_PID=")
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if n, convErr := strconv.Atoi(v); convErr == nil {
				pid = n
			}
		}
	}
	return addr, pid, sc.Err()
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ConnectBus connects to the IBus private D-Bus daemon, authenticates, and performs Hello.
func ConnectBus(addr string) (*dbus.Conn, error) {
	if addr == "" {
		var err error
		addr, err = DiscoverAddress()
		if err != nil {
			return nil, err
		}
	}

	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, fmt.Errorf("ibus: dial %q: %w", addr, err)
	}
	if err := conn.Auth(nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ibus: auth %q: %w", addr, err)
	}
	if err := conn.Hello(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ibus: hello %q: %w", addr, err)
	}
	return conn, nil
}

// RequestBusName acquires the component's well-known bus name on the IBus daemon.
func RequestBusName(conn *dbus.Conn, name string) error {
	if name == "" {
		name = BusServiceName
	}
	reply, err := conn.RequestName(name, dbus.NameFlagDoNotQueue)
	if err != nil {
		return fmt.Errorf("ibus: RequestName(%q): %w", name, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner && reply != dbus.RequestNameReplyAlreadyOwner {
		return fmt.Errorf("ibus: RequestName(%q) failed with reply=%d", name, reply)
	}
	return nil
}

// RegisterComponentStandalone calls org.freedesktop.IBus.RegisterComponent when started manually
// outside ibus-daemon (i.e. without --ibus).
func RegisterComponentStandalone(conn *dbus.Conn, execCmd string) error {
	if execCmd == "" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			execCmd = exe + " --ibus"
		} else {
			execCmd = "ibus-engine-shuangpin --ibus"
		}
	}
	comp := NewShuangpinComponent(execCmd)
	obj := conn.Object(ibusDaemonService, ibusDaemonPath)
	if err := obj.Call(ibusDaemonService+".RegisterComponent", 0, dbus.MakeVariant(comp)).Err; err != nil {
		return fmt.Errorf("ibus: RegisterComponent: %w", err)
	}
	return nil
}

//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode"
)

func defaultConfigDir() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "rclone-cloud-drive")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "rclone-cloud-drive")
	}
	return "."
}

func defaultRclonePath() string {
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "rclone")
		if st, stErr := os.Stat(candidate); stErr == nil && !st.IsDir() {
			return candidate
		}
	}
	if st, err := os.Stat("/usr/lib/rclone-cloud-drive/rclone"); err == nil && !st.IsDir() {
		return "/usr/lib/rclone-cloud-drive/rclone"
	}
	return "rclone"
}

func mountOpenPath(driveTarget string) string {
	return filepath.Clean(strings.TrimSpace(driveTarget))
}

func prepareMountPoint(mountTarget, label string) error {
	cleaned := filepath.Clean(strings.TrimSpace(mountTarget))
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return errors.New("thư mục gắn ổ không hợp lệ")
	}
	if err := os.MkdirAll(cleaned, 0755); err != nil {
		return fmt.Errorf("không tạo được thư mục %s: %w", cleaned, err)
	}
	ensureGTKBookmark(cleaned, label)
	return nil
}

func cleanupMountPoint(mountTarget string) {
	cleaned := filepath.Clean(strings.TrimSpace(mountTarget))
	if cleaned == "" || cleaned == "." || cleaned == "/" {
		return
	}
	for _, bin := range []string{"fusermount3", "fusermount"} {
		if p, err := exec.LookPath(bin); err == nil {
			_ = exec.Command(p, "-u", "-z", cleaned).Run()
			return
		}
	}
}

func sanitizeLinuxFolderName(label string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(label) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == ' ':
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "Drive"
	}
	return out
}

func nextDefaultMountTarget(label string, _ []string, usedTargets map[string]bool) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		home = os.TempDir()
	}
	baseRoot := filepath.Join(home, "CloudDrive")
	slug := sanitizeLinuxFolderName(label)
	candidate := filepath.Join(baseRoot, slug)
	for i := 2; usedTargets[strings.ToLower(candidate)]; i++ {
		candidate = filepath.Join(baseRoot, fmt.Sprintf("%s-%d", slug, i))
	}
	return candidate, nil
}

func validateMountTargetOS(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00") {
		return "", false
	}
	dl := strings.ToUpper(trimmed)
	if driveLetterRe.MatchString(dl) {
		return dl, true
	}
	if strings.HasPrefix(trimmed, "/") {
		cleaned := filepath.Clean(trimmed)
		if cleaned != "/" && cleaned != "." {
			return cleaned, true
		}
	}
	return "", false
}

// ensureGTKBookmark adds the mounted Linux folder to Nemo/Nautilus sidebar bookmarks.
func ensureGTKBookmark(mountPath, label string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	bmDir := filepath.Join(home, ".config", "gtk-3.0")
	_ = os.MkdirAll(bmDir, 0700)
	bmPath := filepath.Join(bmDir, "bookmarks")

	uri := (&url.URL{Scheme: "file", Path: mountPath}).String()
	display := strings.TrimSpace(label)
	line := uri
	if display != "" {
		line = uri + " " + strings.ReplaceAll(display, "\n", " ")
	}

	raw, _ := os.ReadFile(bmPath)
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for _, existing := range lines {
		if strings.HasPrefix(strings.TrimSpace(existing), uri) {
			return
		}
	}
	var out []string
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	out = append(out, line)
	_ = os.WriteFile(bmPath, []byte(strings.Join(out, "\n")+"\n"), 0600)
}

func linuxWakeSocketPath() string {
	return filepath.Join(defaultConfigDir(), "wake.sock")
}

// AcquireSingleInstanceMutex locks ~/.config/rclone-cloud-drive/app.lock on Linux.
// If another instance is already running, it signals it to raise the UI window.
func AcquireSingleInstanceMutex() (uintptr, bool, error) {
	dir := defaultConfigDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, false, err
	}
	lockPath := filepath.Join(dir, "app.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return 0, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if conn, dErr := net.Dial("unix", linuxWakeSocketPath()); dErr == nil {
			_, _ = conn.Write([]byte("OPEN_UI\n"))
			_ = conn.Close()
		}
		return 0, false, nil
	}
	return uintptr(f.Fd()), true, nil
}

const linuxTrayScript = `
import os, sys, threading, gi
gi.require_version("Gtk", "3.0")
try:
    gi.require_version("AyatanaAppIndicator3", "0.1")
    from gi.repository import AyatanaAppIndicator3 as AppIndicator3
except ValueError:
    gi.require_version("AppIndicator3", "0.1")
    from gi.repository import AppIndicator3
from gi.repository import Gtk, GLib

icon_path = sys.argv[1]
icon_name = "rclone-cloud-drive"
if icon_path and os.path.isfile(icon_path):
    icon_name = icon_path

ind = AppIndicator3.Indicator.new(
    "rclone-cloud-drive",
    icon_name,
    AppIndicator3.IndicatorCategory.APPLICATION_STATUS,
)
ind.set_status(AppIndicator3.IndicatorStatus.ACTIVE)
ind.set_title("rClone Cloud Drive")

menu = Gtk.Menu()

status_item = Gtk.MenuItem(label="rClone Cloud Drive")
status_item.set_sensitive(False)
menu.append(status_item)

menu.append(Gtk.SeparatorMenuItem())

def emit(cmd):
    try:
        sys.stdout.write(cmd + "\n")
        sys.stdout.flush()
    except Exception:
        pass

open_item = Gtk.MenuItem(label="Mở bảng điều khiển")
open_item.connect("activate", lambda *_: emit("OPEN_UI"))
menu.append(open_item)

folder_item = Gtk.MenuItem(label="Mở thư mục CloudDrive")
folder_item.connect("activate", lambda *_: emit("OPEN_FOLDER"))
menu.append(folder_item)

menu.append(Gtk.SeparatorMenuItem())

quit_item = Gtk.MenuItem(label="Thoát ứng dụng")
quit_item.connect("activate", lambda *_: (emit("QUIT"), Gtk.main_quit()))
menu.append(quit_item)

menu.show_all()
ind.set_menu(menu)

def read_stdin():
    for line in sys.stdin:
        line = line.strip()
        if line == "EXIT":
            GLib.idle_add(Gtk.main_quit)
            break
        if line.startswith("STATUS "):
            text = line[7:].strip()
            GLib.idle_add(status_item.set_label, text)
    GLib.idle_add(Gtk.main_quit)

threading.Thread(target=read_stdin, daemon=True).start()
Gtk.main()
`

// TrayHost runs a native Linux AppIndicator3 system tray icon alongside the wake-socket listener.
type TrayHost struct {
	mgr        *Manager
	sec        *SecurityManager
	listenAddr string
	onQuit     func()

	mu         sync.Mutex
	ln         net.Listener
	trayCmd    *exec.Cmd
	trayStdin  io.WriteCloser
	quitCh     chan struct{}
	LastPairID string
	LastCode   string
}

// NewTrayHost constructs a Linux desktop tray and wake-socket host.
func NewTrayHost(mgr *Manager, sec *SecurityManager, listenAddr string, onQuit func()) *TrayHost {
	return &TrayHost{
		mgr:        mgr,
		sec:        sec,
		listenAddr: listenAddr,
		onQuit:     onQuit,
		quitCh:     make(chan struct{}),
	}
}

// RequestPairingApproval auto-approves local browser session pairing.
func (th *TrayHost) RequestPairingApproval(pairingID, code string) {
	th.mu.Lock()
	th.LastPairID = pairingID
	th.LastCode = code
	th.mu.Unlock()
	if th.sec != nil && pairingID != "" {
		_ = th.sec.ApprovePairing(pairingID)
	}
}

func (th *TrayHost) statusSummaryText() string {
	if th.mgr == nil {
		return "rClone Cloud Drive"
	}
	_, runtimes, sum := th.mgr.Snapshot()
	return fmt.Sprintf("rClone Cloud Drive · %d/%d đang bật", sum.ActiveMounts, len(runtimes))
}

// Refresh updates the Linux system tray status line.
func (th *TrayHost) Refresh() {
	th.mu.Lock()
	stdin := th.trayStdin
	th.mu.Unlock()
	if stdin != nil {
		_, _ = fmt.Fprintf(stdin, "STATUS %s\n", th.statusSummaryText())
	}
}

func (th *TrayHost) startIndicatorProcess() {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		return
	}
	iconPath := "/usr/share/pixmaps/rclone-cloud-drive.png"
	cmd := exec.Command(py, "-c", linuxTrayScript, iconPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return
	}

	th.mu.Lock()
	th.trayCmd = cmd
	th.trayStdin = stdin
	th.mu.Unlock()
	_, _ = fmt.Fprintf(stdin, "STATUS %s\n", th.statusSummaryText())

	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			switch strings.TrimSpace(scanner.Text()) {
			case "OPEN_UI":
				_ = LaunchDashboardWindow(th.listenAddr)
			case "OPEN_FOLDER":
				home, _ := os.UserHomeDir()
				target := filepath.Join(home, "CloudDrive")
				_ = os.MkdirAll(target, 0755)
				_ = OpenDriveFolder(target)
			case "QUIT":
				if th.onQuit != nil {
					go th.onQuit()
				}
				return
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		th.mu.Lock()
		if th.trayCmd == cmd {
			th.trayCmd = nil
			th.trayStdin = nil
		}
		th.mu.Unlock()
	}()
}

// Close shuts down the tray indicator and wake socket and unblocks Run.
func (th *TrayHost) Close() {
	th.mu.Lock()
	defer th.mu.Unlock()
	if th.trayStdin != nil {
		_, _ = io.WriteString(th.trayStdin, "EXIT\n")
		_ = th.trayStdin.Close()
		th.trayStdin = nil
	}
	if th.trayCmd != nil && th.trayCmd.Process != nil {
		_ = th.trayCmd.Process.Kill()
		th.trayCmd = nil
	}
	if th.ln != nil {
		_ = th.ln.Close()
		th.ln = nil
	}
	select {
	case <-th.quitCh:
	default:
		close(th.quitCh)
	}
}

// Run serves local OPEN_UI requests over wake.sock and hosts the Linux tray indicator until Close is called.
func (th *TrayHost) Run() error {
	th.startIndicatorProcess()
	sock := linuxWakeSocketPath()
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		<-th.quitCh
		return nil
	}
	_ = os.Chmod(sock, 0600)

	th.mu.Lock()
	th.ln = ln
	th.mu.Unlock()

	defer func() {
		_ = ln.Close()
		_ = os.Remove(sock)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			return nil
		}
		_ = conn.Close()
		_ = LaunchDashboardWindow(th.listenAddr)
	}
}

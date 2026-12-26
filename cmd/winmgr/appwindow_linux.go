//go:build linux

package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var (
	webkitProbeOnce sync.Once
	webkitAvailable bool
)

const linuxWebKitWindowScript = `
import os, sys, gi
gi.require_version("Gtk", "3.0")
try:
    gi.require_version("WebKit2", "4.1")
except ValueError:
    gi.require_version("WebKit2", "4.0")
from gi.repository import Gtk, WebKit2

target_url = sys.argv[1]
cookie_dir = sys.argv[2]
icon_path = sys.argv[3]
os.makedirs(cookie_dir, exist_ok=True)

win = Gtk.Window(title="rClone Cloud Drive")
win.set_default_size(1060, 680)
win.set_position(Gtk.WindowPosition.CENTER)
if icon_path and os.path.isfile(icon_path):
    try:
        win.set_icon_from_file(icon_path)
    except Exception:
        pass
else:
    win.set_icon_name("rclone-cloud-drive")

data_mgr = WebKit2.WebsiteDataManager(
    base_data_directory=os.path.join(cookie_dir, "data"),
    base_cache_directory=os.path.join(cookie_dir, "cache"),
)
ctx = WebKit2.WebContext.new_with_website_data_manager(data_mgr)
cm = ctx.get_cookie_manager()
cm.set_persistent_storage(
    os.path.join(cookie_dir, "cookies.sqlite"),
    WebKit2.CookiePersistentStorage.SQLITE,
)

view = WebKit2.WebView.new_with_context(ctx)
settings = view.get_settings()
settings.set_enable_javascript(True)
settings.set_enable_html5_local_storage(True)

win.add(view)
win.connect("destroy", Gtk.main_quit)
view.load_uri(target_url)
win.show_all()
Gtk.main()
`

func hasLinuxWebKitGUI() bool {
	webkitProbeOnce.Do(func() {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		py, err := exec.LookPath("python3")
		if err != nil {
			return
		}
		check := `import gi; gi.require_version("Gtk","3.0");
try: gi.require_version("WebKit2","4.1")
except ValueError: gi.require_version("WebKit2","4.0")
from gi.repository import Gtk, WebKit2`
		if exec.Command(py, "-c", check).Run() == nil {
			webkitAvailable = true
		}
	})
	return webkitAvailable
}

func findLinuxAppBrowser() string {
	for _, candidate := range []string{
		"google-chrome",
		"google-chrome-stable",
		"chromium",
		"chromium-browser",
		"microsoft-edge",
		"brave-browser",
		"vivaldi",
	} {
		if p, err := exec.LookPath(candidate); err == nil {
			return p
		}
	}
	return ""
}

// LaunchDashboardWindow opens a native WebKit2GTK window when available, falling back to browser App Mode or xdg-open.
func LaunchDashboardWindow(listenAddr string) error {
	targetURL := fmt.Sprintf("http://%s/", listenAddr)
	if hasLinuxWebKitGUI() {
		cookieDir := filepath.Join(defaultConfigDir(), "ui-webkit")
		_ = os.MkdirAll(cookieDir, 0700)
		iconPath := "/usr/share/pixmaps/rclone-cloud-drive.png"
		cmd := exec.Command("python3", "-c", linuxWebKitWindowScript, targetURL, cookieDir, iconPath)
		cmd.Env = os.Environ()
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return nil
		}
	}
	if browser := findLinuxAppBrowser(); browser != "" {
		profileDir := filepath.Join(defaultConfigDir(), "ui-profile")
		_ = os.MkdirAll(profileDir, 0700)
		args := []string{
			"--app=" + targetURL,
			"--user-data-dir=" + profileDir,
			"--window-size=1060,680",
		}
		if err := exec.Command(browser, args...).Start(); err == nil {
			return nil
		}
	}
	return exec.Command("xdg-open", targetURL).Start()
}

// OpenDriveFolder opens a mounted Linux folder in the desktop file manager (Nemo/Nautilus).
func OpenDriveFolder(targetPath string) error {
	cleaned := filepath.Clean(strings.TrimSpace(targetPath))
	if cleaned == "" || cleaned == "." {
		return errors.New("empty path")
	}
	return exec.Command("xdg-open", cleaned).Start()
}

// OpenRecycleBinFolder opens the desktop Trash folder via xdg-open.
func OpenRecycleBinFolder() error {
	return exec.Command("xdg-open", "trash:///").Start()
}

// OpenApprovedURL validates explicit HTTPS URLs before launching via xdg-open.
func OpenApprovedURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return errors.New("only explicit https URLs with a valid host are allowed")
	}
	return exec.Command("xdg-open", u.String()).Start()
}

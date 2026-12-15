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
)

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

// LaunchDashboardWindow opens Chrome/Chromium/Edge in App Mode, falling back to xdg-open.
func LaunchDashboardWindow(listenAddr string) error {
	targetURL := fmt.Sprintf("http://%s/", listenAddr)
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

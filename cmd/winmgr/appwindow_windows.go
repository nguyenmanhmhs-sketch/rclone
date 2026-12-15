//go:build windows

package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procShellExecuteW = modShell32.NewProc("ShellExecuteW")

func findEdgeExecutable() string {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("LocalAppData"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		return p
	}
	return ""
}

// LaunchDashboardWindow opens Edge App Mode without URL secrets, falling back to default browser if Edge is missing.
func LaunchDashboardWindow(listenAddr string) error {
	targetURL := fmt.Sprintf("http://%s/", listenAddr)
	if edge := findEdgeExecutable(); edge != "" {
		profileDir := filepath.Join(os.Getenv("LocalAppData"), "rclone-winmgr", "ui-profile")
		_ = os.MkdirAll(profileDir, 0700)
		args := []string{
			"--app=" + targetURL,
			"--user-data-dir=" + profileDir,
			"--window-size=1060,680",
		}
		if err := exec.Command(edge, args...).Start(); err == nil {
			return nil
		}
	}
	// D6 fallback: default browser uses the exact same tray-approved session pairing flow.
	return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", targetURL).Start()
}

// OpenDriveFolder opens a verified local mount drive or folder in Windows Explorer.
func OpenDriveFolder(targetPath string) error {
	cleaned := filepath.Clean(strings.TrimSpace(targetPath))
	if cleaned == "" || cleaned == "." {
		return errors.New("empty path")
	}
	verb, err := windows.UTF16PtrFromString("open")
	if err == nil {
		exe, exeErr := windows.UTF16PtrFromString("explorer.exe")
		arg, argErr := windows.UTF16PtrFromString(cleaned)
		if exeErr == nil && argErr == nil {
			const swShowNormal = 1
			ret, _, callErr := procShellExecuteW.Call(
				0,
				uintptr(unsafe.Pointer(verb)),
				uintptr(unsafe.Pointer(exe)),
				uintptr(unsafe.Pointer(arg)),
				0,
				swShowNormal,
			)
			if ret > 32 {
				return nil
			}
			_ = callErr
		}
	}
	return exec.Command("explorer.exe", cleaned).Start()
}

// OpenRecycleBinFolder opens Windows Recycle Bin in File Explorer.
func OpenRecycleBinFolder() error {
	return exec.Command("explorer.exe", "shell:RecycleBinFolder").Start()
}

// OpenApprovedURL launches a validated HTTPS cloud URL (e.g. SharePoint/OneDrive recycle bin).
func OpenApprovedURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return errors.New("only explicit https URLs with a valid host are allowed")
	}
	return exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u.String()).Start()
}

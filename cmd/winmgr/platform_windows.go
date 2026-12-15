//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func defaultConfigDir() string {
	if appData := os.Getenv("LocalAppData"); appData != "" {
		return filepath.Join(appData, "rclone-winmgr")
	}
	return "."
}

func defaultRclonePath() string {
	exe, err := os.Executable()
	if err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "rclone.exe")
		if st, stErr := os.Stat(candidate); stErr == nil && !st.IsDir() {
			return candidate
		}
	}
	if appData := os.Getenv("LocalAppData"); appData != "" {
		candidate := filepath.Join(appData, "rclone-winmgr", "rclone.exe")
		if st, stErr := os.Stat(candidate); stErr == nil && !st.IsDir() {
			return candidate
		}
	}
	return "rclone"
}

func mountOpenPath(driveTarget string) string {
	dl := strings.TrimSpace(driveTarget)
	if len(dl) == 2 && dl[1] == ':' {
		return dl + `\`
	}
	return filepath.Clean(dl)
}

func prepareMountPoint(mountTarget, label string) error {
	return nil
}

func cleanupMountPoint(mountTarget string) {}

func nextDefaultMountTarget(label string, freeLetters []string, usedTargets map[string]bool) (string, error) {
	if len(freeLetters) == 0 {
		return "", errors.New("không còn ký tự ổ đĩa trống trên máy")
	}
	return freeLetters[0], nil
}

func validateMountTargetOS(raw string) (string, bool) {
	dl := strings.ToUpper(strings.TrimSpace(raw))
	if !driveLetterRe.MatchString(dl) {
		return "", false
	}
	return dl, true
}

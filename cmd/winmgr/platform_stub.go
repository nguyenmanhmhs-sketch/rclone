//go:build !windows && !linux

package main

import (
	"errors"
	"path/filepath"
	"strings"
)

func defaultConfigDir() string { return "." }

func defaultRclonePath() string { return "rclone" }

func mountOpenPath(driveTarget string) string {
	return filepath.Clean(strings.TrimSpace(driveTarget))
}

func prepareMountPoint(mountTarget, label string) error { return nil }

func cleanupMountPoint(mountTarget string) {}

func nextDefaultMountTarget(label string, freeLetters []string, usedTargets map[string]bool) (string, error) {
	if len(freeLetters) == 0 {
		return "", errors.New("no drive targets available")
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

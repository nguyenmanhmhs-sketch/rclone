//go:build !windows

package main

import (
	"errors"
	"net/url"
	"strings"
)

var errWindowsOnly = errors.New("desktop window integration is only supported on Windows")

// LaunchDashboardWindow is unavailable on non-Windows hosts.
func LaunchDashboardWindow(listenAddr string) error {
	return errWindowsOnly
}

// OpenDriveFolder is unavailable on non-Windows hosts.
func OpenDriveFolder(targetPath string) error {
	return errWindowsOnly
}

// OpenRecycleBinFolder is unavailable on non-Windows hosts.
func OpenRecycleBinFolder() error {
	return errWindowsOnly
}

// OpenApprovedURL validates HTTPS URLs before returning platform-unsupported on non-Windows.
func OpenApprovedURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return errors.New("only explicit https URLs with a valid host are allowed")
	}
	return errWindowsOnly
}

//go:build !windows && !linux

package main

import (
	"errors"
	"net/url"
	"strings"
)

var errUnsupportedPlatform = errors.New("desktop window integration is only supported on Windows and Linux")

// LaunchDashboardWindow is unavailable on non-Windows/non-Linux hosts.
func LaunchDashboardWindow(listenAddr string) error {
	return errUnsupportedPlatform
}

// OpenDriveFolder is unavailable on non-Windows/non-Linux hosts.
func OpenDriveFolder(targetPath string) error {
	return errUnsupportedPlatform
}

// OpenRecycleBinFolder is unavailable on non-Windows/non-Linux hosts.
func OpenRecycleBinFolder() error {
	return errUnsupportedPlatform
}

// OpenApprovedURL validates HTTPS URLs before returning platform-unsupported on other hosts.
func OpenApprovedURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return errors.New("only explicit https URLs with a valid host are allowed")
	}
	return errUnsupportedPlatform
}

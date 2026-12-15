//go:build !windows && !linux

package main

import "errors"

func launchDownloadedUpdater(installerPath string) error {
	return errors.New("self-update is only supported on Windows and Linux")
}

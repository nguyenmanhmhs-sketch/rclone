//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func launchDownloadedUpdater(installerPath string) error {
	cleaned := filepath.Clean(installerPath)
	// On Linux Mint/Ubuntu, install the downloaded .deb with pkexec (GUI password prompt once)
	// and ask the newly upgraded binary to relaunch after installation completes.
	script := fmt.Sprintf(
		`pkexec sh -c 'apt-get install -y "$1" || (dpkg -i "$1" && apt-get install -f -y)' _ %q && rm -f %q && nohup /usr/lib/rclone-cloud-drive/rclone-cloud-drive --open-ui >/dev/null 2>&1 &`,
		cleaned, cleaned,
	)
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir = os.TempDir()
	return cmd.Start()
}

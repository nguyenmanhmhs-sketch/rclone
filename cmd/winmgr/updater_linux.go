//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

func launchDownloadedUpdater(installerPath string) error {
	cleaned := filepath.Clean(installerPath)
	oldPID := strconv.Itoa(os.Getpid())
	// Install via pkexec, stop the old instance so app.lock is released, clean up the temp .deb, and relaunch.
	const script = `
deb="$1"
oldpid="$2"
pkexec sh -c 'apt-get install -y "$1" || (dpkg -i "$1" && apt-get install -f -y)' _ "$deb" || exit $?
rm -f "$deb"
if [ -n "$oldpid" ]; then
  kill -TERM "$oldpid" 2>/dev/null || true
  i=0
  while [ "$i" -lt 20 ] && kill -0 "$oldpid" 2>/dev/null; do
    sleep 0.25
    i=$((i + 1))
  done
fi
nohup /usr/lib/rclone-cloud-drive/rclone-cloud-drive --open-ui >/dev/null 2>&1 &
`
	cmd := exec.Command("sh", "-c", script, "_", cleaned, oldPID)
	cmd.Dir = os.TempDir()
	return cmd.Start()
}

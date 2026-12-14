//go:build cmount && windows

package cmount

import (
	"context"
	"testing"

	"github.com/rclone/rclone/cmd/mountlib"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fstest"
	"github.com/rclone/rclone/vfs"
	"github.com/stretchr/testify/assert"
)

func TestFusePathToWindowsPath(t *testing.T) {
	assert.Equal(t, `X:\VA\file.txt`, fusePathToWindowsPath(`X:`, `/VA/file.txt`))
	assert.Equal(t, `X:\`, fusePathToWindowsPath(`X:\`, `/`))
	assert.Equal(t, `C:\mnt\drive\a\b`, fusePathToWindowsPath(`C:\mnt\drive`, `/a/b`))
	assert.Equal(t, ``, fusePathToWindowsPath(``, `/a/b`))
}

func TestNotifierLifecycle(t *testing.T) {
	r := fstest.NewRunIndividual(t)
	v := vfs.New(context.Background(), r.Fremote, nil)
	defer v.Shutdown()

	fsys := NewFS(v, &mountlib.Opt)
	fsys.mountpoint = `X:`

	fsys.startNotifier()
	fsys.notifyRemoteChange("sub/file.txt", fs.EntryObject)
	fsys.notifyRemoteChange("", fs.EntryDirectory)

	// Calling startNotifier again must be a safe no-op.
	fsys.startNotifier()

	fsys.stopNotifier()
	fsys.notifyRemoteChange("after-stop.txt", fs.EntryObject)

	// Calling stopNotifier again must be idempotent.
	fsys.stopNotifier()
	assert.Nil(t, fsys.notifyCh)
}

//go:build cmount && windows

package cmount

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFusePathToWindowsPath(t *testing.T) {
	assert.Equal(t, `X:\VA\file.txt`, fusePathToWindowsPath(`X:`, `/VA/file.txt`))
	assert.Equal(t, `X:\`, fusePathToWindowsPath(`X:\`, `/`))
	assert.Equal(t, `C:\mnt\drive\a\b`, fusePathToWindowsPath(`C:\mnt\drive`, `/a/b`))
	assert.Equal(t, ``, fusePathToWindowsPath(``, `/a/b`))
}

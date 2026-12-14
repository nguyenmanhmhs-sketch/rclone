//go:build windows && amd64

package vfscache

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
)

func TestSHFileOpStructSizeAMD64(t *testing.T) {
	// Win64 SHFILEOPSTRUCTW is 56 bytes with 8-byte alignment.
	assert.Equal(t, uintptr(56), unsafe.Sizeof(shFileOpStructW{}))
}

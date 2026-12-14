//go:build windows && amd64

package main

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
)

func TestWin32TrayStructSizesAMD64(t *testing.T) {
	assert.Equal(t, uintptr(976), unsafe.Sizeof(notifyIconDataW{}))
}

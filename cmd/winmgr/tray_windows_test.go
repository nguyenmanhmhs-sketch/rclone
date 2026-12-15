//go:build windows && amd64

package main

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWin32TrayStructSizesAMD64(t *testing.T) {
	assert.Equal(t, uintptr(976), unsafe.Sizeof(notifyIconDataW{}))
}

func TestTrayLogoStatusIcons(t *testing.T) {
	logo := loadTrayLogo()
	require.NotNil(t, logo)
	assert.Equal(t, 64, logo.Bounds().Dx())
	assert.Equal(t, 64, logo.Bounds().Dy())

	const size = 32
	pixels := make([]uint32, size*size)
	fillStatusLogoPixels(pixels, logo, "yellow", size)

	// Logo pixels outside the bottom-right status dot must preserve the app logo colors,
	// while the center of the bottom-right badge must render the opaque yellow status color.
	dotCenterPx := pixels[25*size+25]
	yellow := statusNRGBA("yellow")
	wantDot := uint32(yellow.A)<<24 | uint32(yellow.R)<<16 | uint32(yellow.G)<<8 | uint32(yellow.B)
	assert.Equal(t, wantDot, dotCenterPx)

	// Confirm the pure logo icon has non-transparent logo pixels and differs from the badged icon.
	purePixels := make([]uint32, size*size)
	fillStatusLogoPixels(purePixels, logo, "", size)
	assert.NotEqual(t, purePixels[25*size+25], dotCenterPx)

	hasOpaqueLogo := false
	for _, px := range purePixels {
		if (px >> 24) == 255 {
			hasOpaqueLogo = true
			break
		}
	}
	assert.True(t, hasOpaqueLogo)

	for _, c := range []string{"", "red", "yellow", "blue", "green", "gray"} {
		h := createStatusHICON(c, size)
		assert.NotZero(t, h, "color=%q", c)
		destroyHICON(h)
	}
}

func TestTrayStateLabel(t *testing.T) {
	assert.Equal(t, "Đang hoạt động", trayStateLabel(StateHealthy))
	assert.Equal(t, "Cần đăng nhập lại", trayStateLabel(StateNeedsAuth))
	assert.Equal(t, "Đã tạm tháo", trayStateLabel(StateStopped))
	assert.Equal(t, "Đang kiểm tra", trayStateLabel(StateUnknown))
}

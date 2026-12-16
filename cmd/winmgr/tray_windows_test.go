//go:build windows && amd64

package main

import (
	"testing"
	"time"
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

func TestTrayBalloonPolicyAndCooldown(t *testing.T) {
	th := NewTrayHost(nil, nil, "127.0.0.1:5588", nil)
	t0 := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

	nonCritical := AggregateSummary{
		Color:         "yellow",
		Reason:        `Y:: RC unavailable: Post "http://127.0.0.1:5573/vfs/stats": dial tcp connectex`,
		TrayReason:    "Y: Đang kết nối lại bộ nhớ đệm nền...",
		CriticalAlert: false,
		AlertKey:      "yellow|rc_transient|y",
	}
	criticalRed := AggregateSummary{
		Color:         "red",
		Reason:        "X:: token expired",
		TrayReason:    "X: Phiên đăng nhập hết hạn — mở Cloud Drive để đăng nhập lại.",
		CriticalAlert: true,
		AlertKey:      "red|NEEDS_AUTH|x",
	}

	// Default "critical" mode ignores transient yellow warnings completely.
	_, _, emit := th.shouldEmitBalloon("critical", nonCritical, t0)
	assert.False(t, emit)

	// "off" suppresses every balloon including critical alerts.
	_, _, emit = th.shouldEmitBalloon("off", criticalRed, t0)
	assert.False(t, emit)

	// "critical" allows actionable red alerts once, then deduplicates within cooldown.
	body, flags, emit := th.shouldEmitBalloon("critical", criticalRed, t0)
	assert.True(t, emit)
	assert.Equal(t, uint32(niifError), flags)
	assert.Equal(t, criticalRed.TrayReason, body)

	_, _, emit = th.shouldEmitBalloon("critical", criticalRed, t0.Add(2*time.Minute))
	assert.False(t, emit)

	_, _, emit = th.shouldEmitBalloon("critical", criticalRed, t0.Add(11*time.Minute))
	assert.True(t, emit)

	// "all" enforces cooldown on normalized AlertKey even if raw Reason varies.
	tAll := t0.Add(25 * time.Minute)
	body, flags, emit = th.shouldEmitBalloon("all", nonCritical, tAll)
	assert.True(t, emit)
	assert.Equal(t, uint32(niifWarning), flags)
	assert.Equal(t, nonCritical.TrayReason, body)

	variantMsg := nonCritical
	variantMsg.Reason = `Y:: RC unavailable: context deadline exceeded`
	_, _, emit = th.shouldEmitBalloon("all", variantMsg, tAll.Add(2*time.Minute))
	assert.False(t, emit)
}

//go:build windows

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modGdi32               = windows.NewLazySystemDLL("gdi32.dll")
	procCreateDIBSection   = modGdi32.NewProc("CreateDIBSection")
	procCreateBitmap       = modGdi32.NewProc("CreateBitmap")
	procDeleteObject       = modGdi32.NewProc("DeleteObject")
	procCreateIconIndirect = modUser32.NewProc("CreateIconIndirect")
	procDestroyIcon        = modUser32.NewProc("DestroyIcon")
)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type iconInfo struct {
	fIcon    int32
	xHotspot uint32
	yHotspot uint32
	hbmMask  windows.Handle
	hbmColor windows.Handle
}

func statusNRGBA(colorName string) color.NRGBA {
	switch colorName {
	case "red":
		return color.NRGBA{R: 220, G: 38, B: 38, A: 255}
	case "yellow":
		return color.NRGBA{R: 234, G: 179, B: 8, A: 255}
	case "blue":
		return color.NRGBA{R: 37, G: 99, B: 235, A: 255}
	case "green":
		return color.NRGBA{R: 22, G: 163, B: 74, A: 255}
	default:
		return color.NRGBA{R: 107, G: 114, B: 128, A: 255}
	}
}

var (
	trayLogoOnce sync.Once
	trayLogoImg  image.Image
)

func loadTrayLogo() image.Image {
	trayLogoOnce.Do(func() {
		raw, err := embeddedUI.ReadFile("ui/favicon.png")
		if err != nil {
			return
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return
		}
		trayLogoImg = img
	})
	return trayLogoImg
}

func clamp01(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func fillStatusLogoPixels(pixels []uint32, logo image.Image, colorName string, size int) {
	if logo == nil {
		fillFallbackCirclePixels(pixels, colorName, size)
		return
	}

	b := logo.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	if srcW <= 0 || srcH <= 0 {
		fillFallbackCirclePixels(pixels, colorName, size)
		return
	}

	// Place a subtle corner health dot over the official app logo when a status color is supplied.
	drawBadge := colorName != ""
	fill := statusNRGBA(colorName)
	badgeCX := float64(size) * 0.78
	badgeCY := float64(size) * 0.78
	dotR := math.Max(2.2, float64(size)*0.16)
	ringR := dotR + math.Max(1.0, float64(size)*0.045)

	for y := range size {
		y0 := b.Min.Y + (y*srcH)/size
		y1 := b.Min.Y + ((y+1)*srcH)/size
		if y1 <= y0 {
			y1 = y0 + 1
		}
		if y1 > b.Max.Y {
			y1 = b.Max.Y
		}

		for x := range size {
			x0 := b.Min.X + (x*srcW)/size
			x1 := b.Min.X + ((x+1)*srcW)/size
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if x1 > b.Max.X {
				x1 = b.Max.X
			}

			var sumR, sumG, sumB, sumA, count uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					sr, sg, sb, sa := logo.At(sx, sy).RGBA()
					sumR += uint64(sr)
					sumG += uint64(sg)
					sumB += uint64(sb)
					sumA += uint64(sa)
					count++
				}
			}

			// image.Color.RGBA returns premultiplied 16-bit channels; scale to 8-bit premultiplied BGRA.
			var outR, outG, outB, outA float64
			if count > 0 {
				scale := float64(count) * 257.0
				outR = float64(sumR) / scale
				outG = float64(sumG) / scale
				outB = float64(sumB) / scale
				outA = float64(sumA) / scale
			}

			if drawBadge {
				dist := math.Hypot(float64(x)+0.5-badgeCX, float64(y)+0.5-badgeCY)
				if ringAlpha := clamp01(ringR + 0.5 - dist); ringAlpha > 0 {
					inv := 1.0 - ringAlpha
					outR = 255.0*ringAlpha + outR*inv
					outG = 255.0*ringAlpha + outG*inv
					outB = 255.0*ringAlpha + outB*inv
					outA = 255.0*ringAlpha + outA*inv
				}
				if dotAlpha := clamp01(dotR + 0.5 - dist); dotAlpha > 0 {
					inv := 1.0 - dotAlpha
					outR = float64(fill.R)*dotAlpha + outR*inv
					outG = float64(fill.G)*dotAlpha + outG*inv
					outB = float64(fill.B)*dotAlpha + outB*inv
					outA = 255.0*dotAlpha + outA*inv
				}
			}

			a8 := clampByte(outA)
			r8 := clampByte(outR)
			g8 := clampByte(outG)
			b8 := clampByte(outB)
			if r8 > a8 {
				r8 = a8
			}
			if g8 > a8 {
				g8 = a8
			}
			if b8 > a8 {
				b8 = a8
			}
			pixels[y*size+x] = uint32(a8)<<24 | uint32(r8)<<16 | uint32(g8)<<8 | uint32(b8)
		}
	}
}

func fillFallbackCirclePixels(pixels []uint32, colorName string, size int) {
	fill := statusNRGBA(colorName)
	center := float64(size-1) / 2.0
	outerR := float64(size)/2.0 - 1.0
	innerR := outerR - 1.5

	for y := range size {
		for x := range size {
			dx := float64(x) - center
			dy := float64(y) - center
			distSq := dx*dx + dy*dy
			var px uint32
			if distSq <= innerR*innerR {
				px = uint32(fill.A)<<24 | uint32(fill.R)<<16 | uint32(fill.G)<<8 | uint32(fill.B)
			} else if distSq <= outerR*outerR {
				// Crisp white ring so status icons stay legible on both dark and light taskbars.
				px = 0xFFFFFFFF
			}
			pixels[y*size+x] = px
		}
	}
}

func createStatusHICON(colorName string, size int) windows.Handle {
	if size <= 0 {
		size = 16
	}
	hdr := bitmapInfoHeader{
		biSize:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:    int32(size),
		biHeight:   -int32(size),
		biPlanes:   1,
		biBitCount: 32,
	}
	var bitsPtr unsafe.Pointer
	hColor, _, _ := procCreateDIBSection.Call(
		0,
		uintptr(unsafe.Pointer(&hdr)),
		0, // DIB_RGB_COLORS
		uintptr(unsafe.Pointer(&bitsPtr)),
		0,
		0,
	)
	if hColor == 0 || bitsPtr == nil {
		return 0
	}
	defer func() { _, _, _ = procDeleteObject.Call(hColor) }()

	pixels := unsafe.Slice((*uint32)(bitsPtr), size*size)
	fillStatusLogoPixels(pixels, loadTrayLogo(), colorName, size)

	hMask, _, _ := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	if hMask == 0 {
		return 0
	}
	defer func() { _, _, _ = procDeleteObject.Call(hMask) }()

	ii := iconInfo{
		fIcon:    1,
		hbmMask:  windows.Handle(hMask),
		hbmColor: windows.Handle(hColor),
	}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return windows.Handle(hIcon)
}

func destroyHICON(h windows.Handle) {
	if h != 0 {
		_, _, _ = procDestroyIcon.Call(uintptr(h))
	}
}

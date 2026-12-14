//go:build windows

package main

import (
	"image/color"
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

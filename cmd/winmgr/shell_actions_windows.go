//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmSetFont  = 0x0030
	wmSetIcon  = 0x0080
	wmClose    = 0x0010
	wmShareDone = 0x8000 + 10

	wsVisible     = 0x10000000
	wsChild       = 0x40000000
	wsTabStop     = 0x00010000
	wsBorder      = 0x00800000
	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsExTopMost   = 0x00000008
	wsExClientEdg = 0x00000200

	esAutoHScroll = 0x0080
	esReadOnly    = 0x0800
	emSetSel      = 0x00B1
	bsDefPushBtn  = 0x0001

	swShow      = 5
	colorBtnFace = 15

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	foDelete          = 0x0003
	fofSilent         = 0x0004
	fofNoConfirmation = 0x0010
	fofAllowUndo      = 0x0040

	mbOK          = 0x00000000
	mbIconInfo    = 0x00000040
	mbIconError   = 0x00000010
	iconSmall     = 0
	iconBig       = 1
	imageIcon     = 1
	lrLoadFromFile = 0x0010
	lrDefaultSize = 0x0040

	smCxScreen = 0
	smCyScreen = 1

	idEditURL  = 201
	idBtnCopy  = 202
	idBtnOpen  = 203
	idBtnClose = 204
)

var (
	modKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalAlloc         = modKernel32.NewProc("GlobalAlloc")
	procGlobalLock          = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock        = modKernel32.NewProc("GlobalUnlock")
	procGlobalFree          = modKernel32.NewProc("GlobalFree")
	procRtlMoveMemory       = modKernel32.NewProc("RtlMoveMemory")
	procOpenClipboard       = modUser32.NewProc("OpenClipboard")
	procEmptyClipboard      = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData    = modUser32.NewProc("SetClipboardData")
	procCloseClipboard      = modUser32.NewProc("CloseClipboard")
	procSetWindowTextW      = modUser32.NewProc("SetWindowTextW")
	procEnableWindow        = modUser32.NewProc("EnableWindow")
	procSetFocus            = modUser32.NewProc("SetFocus")
	procSendMessageW        = modUser32.NewProc("SendMessageW")
	procShowWindow          = modUser32.NewProc("ShowWindow")
	procUpdateWindow        = modUser32.NewProc("UpdateWindow")
	procGetSystemMetrics    = modUser32.NewProc("GetSystemMetrics")
	procIsDialogMessageW    = modUser32.NewProc("IsDialogMessageW")
	procLoadImageW          = modUser32.NewProc("LoadImageW")
	procLoadIconW           = modUser32.NewProc("LoadIconW")
	procCreateFontW         = modGdi32.NewProc("CreateFontW")
	procSHFileOperationW    = modShell32.NewProc("SHFileOperationW")
)

type shFileOpStructWin struct {
	hwnd                  uintptr
	wFunc                 uint32
	pFrom                 *uint16
	pTo                   *uint16
	fFlags                uint16
	fAnyOperationsAborted int32
	hNameMappings         uintptr
	lpszProgressTitle     *uint16
}

func setClipboardTextWin32(text string) error {
	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	byteLen := len(u16) * 2
	hMem, _, allocErr := procGlobalAlloc.Call(gmemMoveable, uintptr(byteLen))
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed: %w", allocErr)
	}
	ptr, _, lockErr := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("GlobalLock failed: %w", lockErr)
	}
	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), uintptr(byteLen))
	_, _, _ = procGlobalUnlock.Call(hMem)

	var openOK bool
	for range 10 {
		r, _, _ := procOpenClipboard.Call(0)
		if r != 0 {
			openOK = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !openOK {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("OpenClipboard failed")
	}
	defer func() { _, _, _ = procCloseClipboard.Call() }()
	_, _, _ = procEmptyClipboard.Call()
	r, _, setErr := procSetClipboardData.Call(cfUnicodeText, hMem)
	if r == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData failed: %w", setErr)
	}
	// Clipboard now owns hMem.
	return nil
}

func moveToRecycleBinWin32(localPath string) error {
	cleaned := localPath
	if strings.HasPrefix(cleaned, `\\?\UNC\`) {
		cleaned = `\\` + strings.TrimPrefix(cleaned, `\\?\UNC\`)
	} else if strings.HasPrefix(cleaned, `\\?\`) {
		cleaned = strings.TrimPrefix(cleaned, `\\?\`)
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return err
	}
	u16, err := windows.UTF16FromString(absPath)
	if err != nil {
		return err
	}
	pFrom := append(u16, 0)
	op := shFileOpStructWin{
		wFunc:  foDelete,
		pFrom:  &pFrom[0],
		fFlags: fofAllowUndo | fofNoConfirmation | fofSilent,
	}
	r1, _, callErr := procSHFileOperationW.Call(uintptr(unsafe.Pointer(&op)))
	if r1 != 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return fmt.Errorf("SHFileOperationW failed (0x%x): %w", r1, callErr)
		}
		return fmt.Errorf("SHFileOperationW failed (0x%x)", r1)
	}
	if op.fAnyOperationsAborted != 0 {
		return fmt.Errorf("thao tác Recycle Bin bị hủy")
	}
	return nil
}

func showMessageBoxWin32(title, text string, flags uint32) {
	tPtr, _ := windows.UTF16PtrFromString(text)
	cPtr, _ := windows.UTF16PtrFromString(title)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(tPtr)), uintptr(unsafe.Pointer(cPtr)), uintptr(flags|mbTopMost))
}

func loadAppIconWin32(hInst windows.Handle) (windows.Handle, bool) {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "rclone.ico"))
	}
	if appData := os.Getenv("LocalAppData"); appData != "" {
		candidates = append(candidates, filepath.Join(appData, "rclone-winmgr", "rclone.ico"))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			pPtr, _ := windows.UTF16PtrFromString(p)
			h, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(pPtr)), imageIcon, 0, 0, lrLoadFromFile|lrDefaultSize)
			if h != 0 {
				return windows.Handle(h), true
			}
		}
	}
	h, _, _ := procLoadIconW.Call(uintptr(hInst), 1)
	return windows.Handle(h), false
}

type shareDialogState struct {
	hwnd     windows.Handle
	lblHwnd  windows.Handle
	editHwnd windows.Handle
	copyHwnd windows.Handle
	openHwnd windows.Handle
	clsHwnd  windows.Handle

	mu     sync.Mutex
	result shareResult
	done   bool
}

func setControlText(hwnd windows.Handle, text string) {
	if hwnd == 0 {
		return
	}
	p, _ := windows.UTF16PtrFromString(text)
	_, _, _ = procSetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(p)))
}

func createChildControl(className, text string, style, exStyle uint32, x, y, w, h int32, parent windows.Handle, id uintptr, hInst, hFont windows.Handle) windows.Handle {
	clsPtr, _ := windows.UTF16PtrFromString(className)
	txtPtr, _ := windows.UTF16PtrFromString(text)
	hwndRaw, _, _ := procCreateWindowExW.Call(
		uintptr(exStyle),
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(txtPtr)),
		uintptr(wsChild|wsVisible|style),
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		uintptr(parent), id, uintptr(hInst), 0,
	)
	hwnd := windows.Handle(hwndRaw)
	if hwnd != 0 && hFont != 0 {
		_, _, _ = procSendMessageW.Call(uintptr(hwnd), wmSetFont, uintptr(hFont), 1)
	}
	return hwnd
}

func runShareAction(req shareRequest) int {
	if req.Quiet {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res := executeShareLink(ctx, req)
		cancel()
		if res.Err != nil {
			fmt.Printf("ERROR: %s\n", res.Err.Error())
			return 1
		}
		_ = setClipboardTextWin32(res.URL)
		fmt.Println(res.URL)
		return 0
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var hInst windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hInst)

	appIcon, ownsIcon := loadAppIconWin32(hInst)
	if ownsIcon && appIcon != 0 {
		defer func() { _, _, _ = procDestroyIcon.Call(uintptr(appIcon)) }()
	}

	fontName, _ := windows.UTF16PtrFromString("Segoe UI")
	hFontRaw, _, _ := procCreateFontW.Call(
		uintptr(^uint32(15)+1), // -15px (~11pt)
		0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(fontName)),
	)
	hFont := windows.Handle(hFontRaw)
	if hFont != 0 {
		defer func() { _, _, _ = procDeleteObject.Call(uintptr(hFont)) }()
	}

	dlg := &shareDialogState{}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	wndProc := syscall.NewCallback(func(hwnd uintptr, uMsg uint32, wParam, lParam uintptr) uintptr {
		switch uMsg {
		case wmShareDone:
			dlg.mu.Lock()
			res := dlg.result
			dlg.mu.Unlock()
			if res.Err != nil {
				setControlText(dlg.lblHwnd, "Tạo link thất bại:")
				setControlText(dlg.editHwnd, res.Err.Error())
				_, _, _ = procSetFocus.Call(uintptr(dlg.clsHwnd))
			} else {
				_ = setClipboardTextWin32(res.URL)
				scopeLabel := "Trong tổ chức"
				if res.Scope == "anonymous" {
					scopeLabel = "Ai có link"
				}
				typeLabel := "Chỉ xem"
				if res.LinkType == "edit" {
					typeLabel = "Chỉnh sửa"
				}
				expLabel := "Không đặt"
				if res.Expire != "" {
					expLabel = res.Expire
				}
				setControlText(dlg.lblHwnd, fmt.Sprintf("Đã copy vào clipboard. Phạm vi: %s | Quyền: %s | Hết hạn: %s", scopeLabel, typeLabel, expLabel))
				setControlText(dlg.editHwnd, res.URL)
				_, _, _ = procEnableWindow.Call(uintptr(dlg.copyHwnd), 1)
				_, _, _ = procEnableWindow.Call(uintptr(dlg.openHwnd), 1)
				_, _, _ = procSendMessageW.Call(uintptr(dlg.editHwnd), emSetSel, 0, ^uintptr(0))
				_, _, _ = procSetFocus.Call(uintptr(dlg.editHwnd))
			}
			return 0
		case wmCommand:
			cmdID := uint16(wParam & 0xFFFF)
			switch cmdID {
			case idBtnCopy:
				dlg.mu.Lock()
				u := dlg.result.URL
				dlg.mu.Unlock()
				if u != "" {
					if err := setClipboardTextWin32(u); err == nil {
						setControlText(dlg.lblHwnd, "Đã copy lại vào clipboard.")
					}
				}
				return 0
			case idBtnOpen:
				dlg.mu.Lock()
				u := dlg.result.URL
				dlg.mu.Unlock()
				if u != "" {
					_ = OpenApprovedURL(u)
				}
				return 0
			case idBtnClose, 2: // IDCANCEL = 2 (ESC key)
				_, _, _ = procDestroyWindow.Call(hwnd)
				return 0
			}
		case wmClose:
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(uMsg), wParam, lParam)
		return r
	})

	clsName := fmt.Sprintf("RcloneShareDlg_%d", os.Getpid())
	clsPtr, _ := windows.UTF16PtrFromString(clsName)
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		hIcon:         appIcon,
		hIconSm:       appIcon,
		hbrBackground: windows.Handle(colorBtnFace + 1),
		lpszClassName: clsPtr,
	}
	atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		showMessageBoxWin32("Chia sẻ - rclone", fmt.Sprintf("Không tạo được cửa sổ: %v", callErr), mbOK|mbIconError)
		return 1
	}

	const winW, winH int32 = 640, 175
	sx, _, _ := procGetSystemMetrics.Call(smCxScreen)
	sy, _, _ := procGetSystemMetrics.Call(smCyScreen)
	posX := (int32(sx) - winW) / 2
	posY := (int32(sy) - winH) / 2

	titlePtr, _ := windows.UTF16PtrFromString("Link chia sẻ - rclone")
	hwndRaw, _, createErr := procCreateWindowExW.Call(
		wsExTopMost,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsCaption|wsSysMenu,
		uintptr(posX), uintptr(posY), uintptr(winW), uintptr(winH),
		0, 0, uintptr(hInst), 0,
	)
	if hwndRaw == 0 {
		showMessageBoxWin32("Chia sẻ - rclone", fmt.Sprintf("Không mở được cửa sổ: %v", createErr), mbOK|mbIconError)
		return 1
	}
	dlg.hwnd = windows.Handle(hwndRaw)
	if appIcon != 0 {
		_, _, _ = procSendMessageW.Call(uintptr(dlg.hwnd), wmSetIcon, iconSmall, uintptr(appIcon))
		_, _, _ = procSendMessageW.Call(uintptr(dlg.hwnd), wmSetIcon, iconBig, uintptr(appIcon))
	}

	dlg.lblHwnd = createChildControl("STATIC", "Đang tạo link chia sẻ...", 0, 0, 14, 14, 596, 22, dlg.hwnd, 200, hInst, hFont)
	dlg.editHwnd = createChildControl("EDIT", "", wsBorder|wsTabStop|esAutoHScroll|esReadOnly, wsExClientEdg, 14, 42, 596, 26, dlg.hwnd, idEditURL, hInst, hFont)
	dlg.copyHwnd = createChildControl("BUTTON", "Copy lại", wsTabStop, 0, 14, 84, 100, 30, dlg.hwnd, idBtnCopy, hInst, hFont)
	dlg.openHwnd = createChildControl("BUTTON", "Mở link", wsTabStop, 0, 124, 84, 100, 30, dlg.hwnd, idBtnOpen, hInst, hFont)
	dlg.clsHwnd = createChildControl("BUTTON", "Đóng", wsTabStop|bsDefPushBtn, 0, 510, 84, 100, 30, dlg.hwnd, idBtnClose, hInst, hFont)
	_, _, _ = procEnableWindow.Call(uintptr(dlg.copyHwnd), 0)
	_, _, _ = procEnableWindow.Call(uintptr(dlg.openHwnd), 0)

	_, _, _ = procShowWindow.Call(uintptr(dlg.hwnd), swShow)
	_, _, _ = procUpdateWindow.Call(uintptr(dlg.hwnd))
	_, _, _ = procSetForegroundWin.Call(uintptr(dlg.hwnd))

	go func() {
		res := executeShareLink(ctx, req)
		dlg.mu.Lock()
		dlg.result = res
		dlg.done = true
		dlg.mu.Unlock()
		_, _, _ = procPostMessageW.Call(uintptr(dlg.hwnd), wmShareDone, 0, 0)
	}()

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		isDlg, _, _ := procIsDialogMessageW.Call(uintptr(dlg.hwnd), uintptr(unsafe.Pointer(&m)))
		if isDlg != 0 {
			continue
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	dlg.mu.Lock()
	hasErr := dlg.result.Err != nil
	dlg.mu.Unlock()
	if hasErr {
		return 1
	}
	return 0
}

func runTrashAction(req trashRequest) int {
	fullPath, remoteTarget, err := executeTrashBackupDelete(req, moveToRecycleBinWin32)
	if err != nil {
		if req.NoUI {
			fmt.Printf("ERROR: %s\n", err.Error())
		} else {
			showMessageBoxWin32("Xoá (có backup máy)", err.Error(), mbOK|mbIconError)
		}
		return 1
	}
	msgText := fmt.Sprintf("Đã xoá và lưu bản sao vào Recycle Bin (Windows).\r\nTệp: %s\r\nRemote: %s", fullPath, remoteTarget)
	if req.NoUI {
		fmt.Println(msgText)
	} else {
		showMessageBoxWin32("Xoá (có backup máy)", msgText, mbOK|mbIconInfo)
	}
	return 0
}

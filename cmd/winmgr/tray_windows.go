//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmTrayCallback  = 0x8000 + 1 // WM_APP + 1
	wmActivateUI    = 0x8000 + 2 // WM_APP + 2
	wmPairingPrompt = 0x8000 + 3 // WM_APP + 3
	wmUpdateTray    = 0x8000 + 4 // WM_APP + 4
	wmQuitApp       = 0x8000 + 5 // WM_APP + 5

	wmCommand         = 0x0111
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmDestroy         = 0x0002
	wmLButtonUp  = 0x0202
	wmRButtonUp  = 0x0205
	wmLButtonDbl = 0x0203

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifWarning = 0x00000002
	niifError   = 0x00000003

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	mfString       = 0x00000000
	mfSeparator    = 0x00000800

	mbYesNo        = 0x00000004
	mbIconQuestion = 0x00000020
	mbTopMost      = 0x00040000
	idYes          = 6

	trayClassName = "RcloneWinMgrTrayClass"

	cmdOpenDashboard = 1001
	cmdOpenRecycle   = 1002
	cmdGracefulQuit  = 1003
	cmdToggleBase    = 2000
	cmdRefreshBase   = 3000
)

var (
	modUser32               = windows.NewLazySystemDLL("user32.dll")
	modShell32             = windows.NewLazySystemDLL("shell32.dll")
	procRegisterClassExW   = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW    = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow      = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW     = modUser32.NewProc("DefWindowProcW")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procTranslateMessage   = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW   = modUser32.NewProc("DispatchMessageW")
	procPostMessageW       = modUser32.NewProc("PostMessageW")
	procPostQuitMessage    = modUser32.NewProc("PostQuitMessage")
	procFindWindowW        = modUser32.NewProc("FindWindowW")
	procRegisterWindowMsgW = modUser32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu    = modUser32.NewProc("CreatePopupMenu")
	procDestroyMenu        = modUser32.NewProc("DestroyMenu")
	procAppendMenuW        = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu     = modUser32.NewProc("TrackPopupMenu")
	procGetCursorPos       = modUser32.NewProc("GetCursorPos")
	procSetForegroundWin   = modUser32.NewProc("SetForegroundWindow")
	procMessageBoxW        = modUser32.NewProc("MessageBoxW")
	procShutdownBlockCr    = modUser32.NewProc("ShutdownBlockReasonCreate")
	procShutdownBlockDestr = modUser32.NewProc("ShutdownBlockReasonDestroy")
	procShellNotifyIconW   = modShell32.NewProc("Shell_NotifyIconW")
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	x int32
	y int32
}

type msg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             windows.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     windows.Handle
}

// AcquireSingleInstanceMutex ensures only one tray manager runs in the active user session.
func AcquireSingleInstanceMutex() (windows.Handle, bool, error) {
	user := os.Getenv("USERNAME")
	if user == "" {
		user = "default"
	}
	name, err := windows.UTF16PtrFromString("Local\\RcloneWinMgr-" + strings.ToLower(user))
	if err != nil {
		return 0, false, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		clsPtr, _ := windows.UTF16PtrFromString(trayClassName)
		existingHwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), 0)
		if existingHwnd != 0 {
			_, _, _ = procPostMessageW.Call(existingHwnd, wmActivateUI, 0, 0)
		}
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return h, true, nil
}

const (
	trayBalloonGlobalCooldown = 60 * time.Second
	trayBalloonKeyCooldown    = 10 * time.Minute
)

// TrayHost runs the Win32 notification icon, menu, and tray pairing prompt.
type TrayHost struct {
	mgr        *Manager
	sec        *SecurityManager
	listenAddr string
	onQuit     func()

	mu               sync.Mutex
	hwnd             windows.Handle
	taskbarMsgID     uint32
	icons            map[string]windows.Handle
	lastTrayKey      string
	lastBalloon      string
	lastBalloonAt    time.Time
	lastBalloonByKey map[string]time.Time
	pendingPairID    string
	pendingCode      string
}

// NewTrayHost creates a Win32 TrayHost wired to Manager and SecurityManager.
func NewTrayHost(mgr *Manager, sec *SecurityManager, listenAddr string, onQuit func()) *TrayHost {
	return &TrayHost{
		mgr:              mgr,
		sec:              sec,
		listenAddr:       listenAddr,
		onQuit:           onQuit,
		icons:            make(map[string]windows.Handle),
		lastBalloonByKey: make(map[string]time.Time),
	}
}

// RequestPairingApproval posts a tray confirmation prompt displaying the 6-char pairing code.
func (th *TrayHost) RequestPairingApproval(pairingID, code string) {
	th.mu.Lock()
	th.pendingPairID = pairingID
	th.pendingCode = code
	hwnd := th.hwnd
	th.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmPairingPrompt, 0, 0)
	}
}

// Refresh updates the tray icon color, tooltip, and grouped balloon notification.
func (th *TrayHost) Refresh() {
	th.mu.Lock()
	hwnd := th.hwnd
	th.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmUpdateTray, 0, 0)
	}
}

// Close requests exit of the Win32 message loop.
func (th *TrayHost) Close() {
	th.mu.Lock()
	hwnd := th.hwnd
	th.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmQuitApp, 0, 0)
	}
}

// Run blocks on the Win32 message loop until closed.
func (th *TrayHost) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var hInst windows.Handle
	_ = windows.GetModuleHandleEx(0, nil, &hInst)

	clsPtr, err := windows.UTF16PtrFromString(trayClassName)
	if err != nil {
		return err
	}
	taskbarCreatedPtr, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarCreatedPtr)))
	th.taskbarMsgID = uint32(tbMsg)

	for _, c := range []string{"red", "yellow", "blue", "green", "gray"} {
		th.icons[c] = createStatusHICON(c, 32)
	}
	defer func() {
		for _, h := range th.icons {
			destroyHICON(h)
		}
	}()

	wndProc := syscall.NewCallback(th.wndProc)
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		lpszClassName: clsPtr,
	}
	atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return fmt.Errorf("RegisterClassExW failed: %w", callErr)
	}

	titlePtr, _ := windows.UTF16PtrFromString("rclone-winmgr")
	hwndRaw, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		0,
		0, 0, 0, 0,
		0, 0, uintptr(hInst), 0,
	)
	if hwndRaw == 0 {
		return fmt.Errorf("CreateWindowExW failed: %w", callErr)
	}
	hwnd := windows.Handle(hwndRaw)
	th.mu.Lock()
	th.hwnd = hwnd
	th.mu.Unlock()

	th.applyNotifyIcon(nimAdd, false)
	defer th.applyNotifyIcon(nimDelete, false)

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

func (th *TrayHost) wndProc(hwnd windows.Handle, uMsg uint32, wParam, lParam uintptr) uintptr {
	if th.taskbarMsgID != 0 && uMsg == th.taskbarMsgID {
		th.applyNotifyIcon(nimAdd, false)
		return 0
	}

	switch uMsg {
	case wmActivateUI:
		_ = LaunchDashboardWindow(th.listenAddr)
		return 0
	case wmUpdateTray:
		th.applyNotifyIcon(nimModify, true)
		return 0
	case wmPairingPrompt:
		th.showPairingDialog()
		return 0
	case wmQuitApp:
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmTrayCallback:
		switch uint32(lParam) {
		case wmLButtonUp, wmLButtonDbl:
			_ = LaunchDashboardWindow(th.listenAddr)
		case wmRButtonUp:
			th.showContextMenu(hwnd)
		}
		return 0
	case wmQueryEndSession:
		if th.hasBusyTransfers() {
			reasonPtr, _ := windows.UTF16PtrFromString("Đang có tệp chờ tải lên đám mây; vui lòng chờ xả hàng đợi trước khi tắt máy.")
			if procShutdownBlockCr.Find() == nil {
				_, _, _ = procShutdownBlockCr.Call(uintptr(hwnd), uintptr(unsafe.Pointer(reasonPtr)))
			}
			go func() {
				defer func() {
					if procShutdownBlockDestr.Find() == nil {
						_, _, _ = procShutdownBlockDestr.Call(uintptr(hwnd))
					}
				}()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = th.mgr.FlushAndShutdownAll(ctx, false)
			}()
			return 0
		}
		return 1
	case wmEndSession:
		if wParam != 0 && th.onQuit != nil {
			th.onQuit()
		}
		return 0
	case wmCommand:
		th.handleMenuCommand(uint32(wParam & 0xFFFF))
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(uMsg), wParam, lParam)
	return r
}

func (th *TrayHost) showPairingDialog() {
	th.mu.Lock()
	pid := th.pendingPairID
	code := th.pendingCode
	hwnd := th.hwnd
	th.mu.Unlock()
	if pid == "" || code == "" {
		return
	}
	text, _ := windows.UTF16PtrFromString(fmt.Sprintf(
		"Cửa sổ điều khiển yêu cầu ghép phiên.\n\nMã đối chiếu trên trình duyệt có trùng mã này không?\n\n    %s\n\nChọn Yes nếu trùng mã để cấp quyền điều khiển.", code))
	caption, _ := windows.UTF16PtrFromString("rclone-winmgr — Xác nhận ghép phiên")
	res, _, _ := procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(caption)), mbYesNo|mbIconQuestion|mbTopMost)
	if res == idYes && th.sec != nil {
		_ = th.sec.ApprovePairing(pid)
	}
}

func (th *TrayHost) showContextMenu(hwnd windows.Handle) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer func() { _, _, _ = procDestroyMenu.Call(hMenu) }()

	appendItem := func(id uintptr, label string, flags uintptr) {
		ptr, _ := windows.UTF16PtrFromString(label)
		_, _, _ = procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(ptr)))
	}

	appendItem(cmdOpenDashboard, "Mở Bảng điều khiển", mfString)
	_, runtimes, _ := th.mgr.Snapshot()
	if len(runtimes) > 0 {
		_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	}
	for i, rt := range runtimes {
		if rt.State == StateStopped {
			appendItem(uintptr(cmdToggleBase+i), fmt.Sprintf("Bật ổ %s (%s)", rt.Config.DriveLetter, rt.Config.Label), mfString)
		} else {
			appendItem(uintptr(cmdToggleBase+i), fmt.Sprintf("Tạm tháo ổ %s (%s)", rt.Config.DriveLetter, trayStateLabel(rt.State)), mfString)
			appendItem(uintptr(cmdRefreshBase+i), fmt.Sprintf("Làm mới ổ %s", rt.Config.DriveLetter), mfString)
		}
	}
	_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	appendItem(cmdOpenRecycle, "Mở Thùng rác Windows", mfString)
	appendItem(cmdGracefulQuit, "Thoát ứng dụng", mfString)

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWin.Call(uintptr(hwnd))
	_, _, _ = procTrackPopupMenu.Call(hMenu, tpmRightButton|tpmBottomAlign, uintptr(pt.x), uintptr(pt.y), 0, uintptr(hwnd), 0)
}

func (th *TrayHost) handleMenuCommand(cmd uint32) {
	switch cmd {
	case cmdOpenDashboard:
		_ = LaunchDashboardWindow(th.listenAddr)
	case cmdOpenRecycle:
		_ = OpenRecycleBinFolder()
	case cmdGracefulQuit:
		if th.onQuit != nil {
			go th.onQuit()
		}
	default:
		_, runtimes, _ := th.mgr.Snapshot()
		if int(cmd) >= cmdToggleBase && int(cmd) < cmdRefreshBase {
			idx := int(cmd) - cmdToggleBase
			if idx >= 0 && idx < len(runtimes) {
				target := runtimes[idx]
				enable := target.State == StateStopped
				go func() {
					_ = th.mgr.ToggleMount(context.Background(), target.Config.ID, enable, false)
					th.Refresh()
				}()
			}
		} else if int(cmd) >= cmdRefreshBase {
			idx := int(cmd) - cmdRefreshBase
			if idx >= 0 && idx < len(runtimes) {
				target := runtimes[idx]
				go func() {
					_ = th.mgr.RefreshCache(context.Background(), target.Config.ID, "", false)
				}()
			}
		}
	}
}

func (th *TrayHost) applyNotifyIcon(action uint32, allowBalloon bool) {
	th.mu.Lock()
	hwnd := th.hwnd
	th.mu.Unlock()
	if hwnd == 0 {
		return
	}

	_, _, summary := th.mgr.Snapshot()
	hIcon := th.icons[summary.Color]
	if hIcon == 0 {
		hIcon = th.icons["gray"]
	}

	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayCallback,
		hIcon:            hIcon,
	}
	copyUTF16(nid.szTip[:], fmt.Sprintf("Cloud Drive: %s", summary.Label))

	trayKey := summary.Color + "|" + summary.Label
	balloonWanted := false
	if allowBalloon {
		mode := th.mgr.TrayNotificationMode()
		if body, infoFlags, emit := th.shouldEmitBalloon(mode, summary, time.Now()); emit {
			balloonWanted = true
			nid.uFlags |= nifInfo
			nid.dwInfoFlags = infoFlags
			copyUTF16(nid.szInfoTitle[:], "Cloud Drive")
			copyUTF16(nid.szInfo[:], body)
		}
	}

	th.mu.Lock()
	unchanged := action == nimModify && !balloonWanted && th.lastTrayKey == trayKey
	if !unchanged {
		th.lastTrayKey = trayKey
	}
	th.mu.Unlock()
	if unchanged {
		return
	}

	_, _, _ = procShellNotifyIconW.Call(uintptr(action), uintptr(unsafe.Pointer(&nid)))
}

func (th *TrayHost) shouldEmitBalloon(mode string, summary AggregateSummary, now time.Time) (string, uint32, bool) {
	if mode == "off" || (summary.Color != "red" && summary.Color != "yellow") {
		return "", 0, false
	}
	if mode != "all" && !summary.CriticalAlert {
		return "", 0, false
	}
	body := strings.TrimSpace(summary.TrayReason)
	if body == "" {
		body = strings.TrimSpace(summary.Reason)
	}
	if body == "" {
		return "", 0, false
	}
	key := strings.TrimSpace(summary.AlertKey)
	if key == "" {
		key = summary.Color + "|" + summary.Reason
	}

	th.mu.Lock()
	defer th.mu.Unlock()
	if th.lastBalloonByKey == nil {
		th.lastBalloonByKey = make(map[string]time.Time)
	}
	if !summary.CriticalAlert && !th.lastBalloonAt.IsZero() && now.Sub(th.lastBalloonAt) < trayBalloonGlobalCooldown {
		return "", 0, false
	}
	if prevAt, ok := th.lastBalloonByKey[key]; ok && now.Sub(prevAt) < trayBalloonKeyCooldown {
		return "", 0, false
	}
	th.lastBalloon = key
	th.lastBalloonAt = now
	th.lastBalloonByKey[key] = now

	infoFlags := uint32(niifWarning)
	if summary.Color == "red" {
		infoFlags = niifError
	}
	return body, infoFlags, true
}

func (th *TrayHost) hasBusyTransfers() bool {
	if th.mgr == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	busy, _ := th.mgr.HasLiveBusyFiles(ctx)
	return busy
}

func trayStateLabel(st HealthState) string {
	switch st {
	case StateHealthy:
		return "Đang hoạt động"
	case StateStarting:
		return "Đang khởi động"
	case StateStopping:
		return "Đang tạm tháo"
	case StateStopped:
		return "Đã tạm tháo"
	case StateNeedsAuth:
		return "Cần đăng nhập lại"
	case StateDegraded:
		return "Kết nối chậm"
	case StateBackoff:
		return "Đang thử lại"
	case StateFailed:
		return "Lỗi kết nối"
	default:
		return "Đang kiểm tra"
	}
}

func copyUTF16(dst []uint16, s string) {
	u, err := windows.UTF16FromString(s)
	if err != nil || len(dst) == 0 {
		return
	}
	n := copy(dst[:len(dst)-1], u)
	dst[n] = 0
}

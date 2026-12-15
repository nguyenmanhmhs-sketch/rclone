//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	wmCreate   = 0x0001
	wmDestroy  = 0x0002
	wmClose    = 0x0010
	wmSetFont  = 0x0030
	wmCommand  = 0x0111
	wmApp      = 0x8000
	wmStepMsg  = wmApp + 1
	wmDoneMsg  = wmApp + 2

	wsOverlapped  = 0x00000000
	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsMinimizeBox = 0x00020000
	wsVisible     = 0x10000000
	wsChild       = 0x40000000
	wsTabStop     = 0x00010000

	ssLeft      = 0x00000000
	ssIcon      = 0x00000003
	bsDefPush   = 0x0001
	bsAutoCheck = 0x0003
	stmSetIcon  = 0x0170

	bmGetCheck = 0x00F0
	bmSetCheck = 0x00F1
	bstChecked = 1

	swShow       = 5
	colorBtnFace = 15
	smCxScreen   = 0
	smCyScreen   = 1
	logPixelsY   = 90

	idLogo        = 101
	idTitle       = 102
	idSubtitle    = 103
	idInfoBox     = 104
	idChkStartup  = 105
	idChkDesktop  = 106
	idChkCtxMenu  = 107
	idStatus      = 108
	idBtnInstall  = 109
	idBtnCancel   = 110
)

var (
	modKernel32            = windows.NewLazySystemDLL("kernel32.dll")
	modUser32              = windows.NewLazySystemDLL("user32.dll")
	modGdi32               = windows.NewLazySystemDLL("gdi32.dll")
	modShell32             = windows.NewLazySystemDLL("shell32.dll")
	procGetModuleHandleW   = modKernel32.NewProc("GetModuleHandleW")
	procSetProcessDPIAware = modUser32.NewProc("SetProcessDPIAware")
	procRegisterClassExW   = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW    = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW     = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow      = modUser32.NewProc("DestroyWindow")
	procShowWindow         = modUser32.NewProc("ShowWindow")
	procUpdateWindow       = modUser32.NewProc("UpdateWindow")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procTranslateMessage   = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW   = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage    = modUser32.NewProc("PostQuitMessage")
	procPostMessageW       = modUser32.NewProc("PostMessageW")
	procSendMessageW       = modUser32.NewProc("SendMessageW")
	procFindWindowW        = modUser32.NewProc("FindWindowW")
	procGetSystemMetrics   = modUser32.NewProc("GetSystemMetrics")
	procSetWindowTextW     = modUser32.NewProc("SetWindowTextW")
	procEnableWindow       = modUser32.NewProc("EnableWindow")
	procIsDialogMessageW   = modUser32.NewProc("IsDialogMessageW")
	procMessageBoxW        = modUser32.NewProc("MessageBoxW")
	procLoadCursorW        = modUser32.NewProc("LoadCursorW")
	procGetDC              = modUser32.NewProc("GetDC")
	procReleaseDC          = modUser32.NewProc("ReleaseDC")
	procCreateFontW        = modGdi32.NewProc("CreateFontW")
	procDeleteObject       = modGdi32.NewProc("DeleteObject")
	procGetDeviceCaps      = modGdi32.NewProc("GetDeviceCaps")
	procGetSysColorBrush   = modUser32.NewProc("GetSysColorBrush")
	procExtractIconExW     = modShell32.NewProc("ExtractIconExW")
	procShellExecuteW      = modShell32.NewProc("ShellExecuteW")
	procShellExecuteExW    = modShell32.NewProc("ShellExecuteExW")
	procDestroyIcon        = modUser32.NewProc("DestroyIcon")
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

type msg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ x, y int32 }
}

type shellExecuteInfoW struct {
	cbSize       uint32
	fMask        uint32
	hwnd         windows.Handle
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     windows.Handle
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    windows.Handle
	dwHotKey     uint32
	hMonitor     windows.Handle
	hProcess     windows.Handle
}

type installOptions struct {
	InstallDir     string
	CreateStartup  bool
	CreateDesktop  bool
	ExplorerMenus  bool
	Silent         bool
	LaunchAfter    bool
}

type setupUIState struct {
	hwnd         windows.Handle
	opts         installOptions
	hIconBig     windows.Handle
	hIconSmall   windows.Handle
	hFontNormal  windows.Handle
	hFontBold    windows.Handle
	hFontTitle   windows.Handle
	btnInstall   windows.Handle
	btnCancel    windows.Handle
	chkStartup   windows.Handle
	chkDesktop   windows.Handle
	chkCtxMenu   windows.Handle
	lblStatus    windows.Handle
	installing   bool
	finished     bool
	mu           sync.Mutex
	pendingStep  string
	pendingErr   error
}

func main() {
	exePath, _ := os.Executable()
	defaultDir := defaultInstallDir(os.Getenv("LocalAppData"))

	var (
		uninstall   = flag.Bool("uninstall", false, "uninstall rClone Cloud Drive")
		silent      = flag.Bool("silent", false, "install silently with default options")
		installDir  = flag.String("dir", defaultDir, "target installation directory")
		noStartup   = flag.Bool("no-startup", false, "do not enable startup shortcut")
		noDesktop   = flag.Bool("no-desktop", false, "do not create Desktop and Start Menu shortcuts")
		noCtxMenus  = flag.Bool("no-context-menu", false, "do not add Explorer context menu entries")
		noLaunch    = flag.Bool("no-launch", false, "do not launch rClone Cloud Drive after installation")
	)
	flag.Parse()

	if *uninstall || strings.Contains(strings.ToLower(filepath.Base(exePath)), "uninstall") {
		os.Exit(runUninstaller(*installDir, *silent))
	}

	opts := installOptions{
		InstallDir:    filepath.Clean(*installDir),
		CreateStartup: !*noStartup,
		CreateDesktop: !*noDesktop,
		ExplorerMenus: !*noCtxMenus,
		Silent:        *silent,
		LaunchAfter:   !*noLaunch,
	}

	if opts.Silent {
		if err := runInstallPipeline(opts, nil); err != nil {
			fmt.Fprintf(os.Stderr, "install failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if err := runInstallerGUI(opts); err != nil {
		msgBoxError(0, appSetupTitle, err.Error())
		os.Exit(1)
	}
}

func runInstallerGUI(opts installOptions) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	_, _, _ = procSetProcessDPIAware.Call()

	hInstRaw, _, instErr := procGetModuleHandleW.Call(0)
	if hInstRaw == 0 {
		return instErr
	}
	hInst := windows.Handle(hInstRaw)

	st := &setupUIState{opts: opts}
	exePath, _ := os.Executable()
	if exePath != "" {
		exePtr, _ := windows.UTF16PtrFromString(exePath)
		_, _, _ = procExtractIconExW.Call(
			uintptr(unsafe.Pointer(exePtr)),
			0,
			uintptr(unsafe.Pointer(&st.hIconBig)),
			uintptr(unsafe.Pointer(&st.hIconSmall)),
			1,
		)
	}
	defer func() {
		if st.hIconBig != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(st.hIconBig))
		}
		if st.hIconSmall != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(st.hIconSmall))
		}
		if st.hFontNormal != 0 {
			_, _, _ = procDeleteObject.Call(uintptr(st.hFontNormal))
		}
		if st.hFontBold != 0 {
			_, _, _ = procDeleteObject.Call(uintptr(st.hFontBold))
		}
		if st.hFontTitle != 0 {
			_, _, _ = procDeleteObject.Call(uintptr(st.hFontTitle))
		}
	}()

	clsPtr, _ := windows.UTF16PtrFromString("RCloneCloudDriveSetupClass")
	titlePtr, _ := windows.UTF16PtrFromString(appSetupTitle)
	cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
	bgBrush, _, _ := procGetSysColorBrush.Call(colorBtnFace)

	wndProc := syscall.NewCallback(st.wndProc)
	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     windows.Handle(hInst),
		hIcon:         st.hIconBig,
		hIconSm:       st.hIconSmall,
		hCursor:       windows.Handle(cursor),
		hbrBackground: windows.Handle(bgBrush),
		lpszClassName: clsPtr,
	}
	atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return fmt.Errorf("RegisterClassExW failed: %w", callErr)
	}

	dpi := getScreenDPI()
	scale := func(v int) int { return (v * dpi) / 96 }
	winW, winH := scale(490), scale(370)
	scrW, _, _ := procGetSystemMetrics.Call(smCxScreen)
	scrH, _, _ := procGetSystemMetrics.Call(smCyScreen)
	posX := (int(scrW) - winW) / 2
	posY := (int(scrH) - winH) / 2

	hwndRaw, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlapped|wsCaption|wsSysMenu|wsMinimizeBox,
		uintptr(posX), uintptr(posY), uintptr(winW), uintptr(winH),
		0, 0, uintptr(hInst), 0,
	)
	if hwndRaw == 0 {
		return fmt.Errorf("CreateWindowExW failed: %w", createErr)
	}
	st.hwnd = windows.Handle(hwndRaw)
	st.initControls(windows.Handle(hInst), dpi)

	_, _, _ = procShowWindow.Call(uintptr(st.hwnd), swShow)
	_, _, _ = procUpdateWindow.Call(uintptr(st.hwnd))

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		handled, _, _ := procIsDialogMessageW.Call(uintptr(st.hwnd), uintptr(unsafe.Pointer(&m)))
		if handled == 0 {
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}
	return nil
}

func (st *setupUIState) initControls(hInst windows.Handle, dpi int) {
	scale := func(v int) int { return (v * dpi) / 96 }
	st.hFontNormal = createUIFont("Segoe UI", -scale(13), 400)
	st.hFontBold = createUIFont("Segoe UI", -scale(13), 600)
	st.hFontTitle = createUIFont("Segoe UI", -scale(19), 700)

	newCtrl := func(cls, text string, style uintptr, id uintptr, x, y, w, h int, font windows.Handle) windows.Handle {
		clsPtr, _ := windows.UTF16PtrFromString(cls)
		txtPtr, _ := windows.UTF16PtrFromString(text)
		hw, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(clsPtr)),
			uintptr(unsafe.Pointer(txtPtr)),
			wsChild|wsVisible|style,
			uintptr(scale(x)), uintptr(scale(y)), uintptr(scale(w)), uintptr(scale(h)),
			uintptr(st.hwnd), id, uintptr(hInst), 0,
		)
		if hw != 0 && font != 0 {
			_, _, _ = procSendMessageW.Call(hw, wmSetFont, uintptr(font), 1)
		}
		return windows.Handle(hw)
	}

	logo := newCtrl("STATIC", "", ssIcon, idLogo, 22, 20, 40, 40, 0)
	if logo != 0 && st.hIconBig != 0 {
		_, _, _ = procSendMessageW.Call(uintptr(logo), stmSetIcon, uintptr(st.hIconBig), 0)
	}
	newCtrl("STATIC", appDisplayName, ssLeft, idTitle, 74, 18, 380, 26, st.hFontTitle)
	newCtrl("STATIC", "Đồng bộ & gắn ổ đĩa OneDrive, SharePoint trực tiếp trên Windows", ssLeft, idSubtitle, 74, 46, 390, 20, st.hFontNormal)

	winfspState := "Chưa có — sẽ tự động cài đặt kèm bộ cài"
	if isWinFspInstalled() {
		winfspState = "Đã cài sẵn trên máy (không cần quyền Admin)"
	}
	infoText := fmt.Sprintf("Thư mục cài đặt: %s\r\nDriver ổ đĩa ảo WinFsp: %s", st.opts.InstallDir, winfspState)
	newCtrl("STATIC", infoText, ssLeft, idInfoBox, 22, 84, 436, 44, st.hFontNormal)

	st.chkStartup = newCtrl("BUTTON", "Tự động khởi động rClone Cloud Drive cùng Windows", bsAutoCheck|wsTabStop, idChkStartup, 22, 144, 430, 24, st.hFontNormal)
	st.chkDesktop = newCtrl("BUTTON", "Tạo biểu tượng ngoài màn hình Desktop và Start Menu", bsAutoCheck|wsTabStop, idChkDesktop, 22, 174, 430, 24, st.hFontNormal)
	st.chkCtxMenu = newCtrl("BUTTON", "Tích hợp menu chuột phải Explorer (Chia sẻ & Thùng rác)", bsAutoCheck|wsTabStop, idChkCtxMenu, 22, 204, 430, 24, st.hFontNormal)

	if st.opts.CreateStartup {
		_, _, _ = procSendMessageW.Call(uintptr(st.chkStartup), bmSetCheck, bstChecked, 0)
	}
	if st.opts.CreateDesktop {
		_, _, _ = procSendMessageW.Call(uintptr(st.chkDesktop), bmSetCheck, bstChecked, 0)
	}
	if st.opts.ExplorerMenus {
		_, _, _ = procSendMessageW.Call(uintptr(st.chkCtxMenu), bmSetCheck, bstChecked, 0)
	}

	st.lblStatus = newCtrl("STATIC", "Sẵn sàng cài đặt. Dữ liệu tài khoản & ổ đĩa hiện có (nếu có) sẽ được giữ nguyên.", ssLeft, idStatus, 22, 244, 436, 36, st.hFontBold)
	st.btnInstall = newCtrl("BUTTON", "Cài đặt ngay", bsDefPush|wsTabStop, idBtnInstall, 236, 290, 128, 32, st.hFontBold)
	st.btnCancel = newCtrl("BUTTON", "Hủy", wsTabStop, idBtnCancel, 374, 290, 84, 32, st.hFontNormal)
}

func (st *setupUIState) wndProc(hwnd windows.Handle, uMsg uint32, wParam, lParam uintptr) uintptr {
	switch uMsg {
	case wmCommand:
		switch uint32(wParam & 0xFFFF) {
		case idBtnInstall:
			st.startInstallClicked()
			return 0
		case idBtnCancel:
			if !st.installing {
				_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
			}
			return 0
		}
	case wmStepMsg:
		st.mu.Lock()
		msgText := st.pendingStep
		st.mu.Unlock()
		setWindowText(st.lblStatus, msgText)
		return 0
	case wmDoneMsg:
		st.mu.Lock()
		err := st.pendingErr
		st.mu.Unlock()
		st.installing = false
		if err != nil {
			_, _, _ = procEnableWindow.Call(uintptr(st.chkStartup), 1)
			_, _, _ = procEnableWindow.Call(uintptr(st.chkDesktop), 1)
			_, _, _ = procEnableWindow.Call(uintptr(st.chkCtxMenu), 1)
			_, _, _ = procEnableWindow.Call(uintptr(st.btnInstall), 1)
			_, _, _ = procEnableWindow.Call(uintptr(st.btnCancel), 1)
			setWindowText(st.lblStatus, "Cài đặt chưa hoàn tất. Vui lòng xem chi tiết và thử lại.")
			msgBoxError(st.hwnd, appSetupTitle, err.Error())
			return 0
		}
		st.finished = true
		setWindowText(st.lblStatus, "Cài đặt hoàn tất! rClone Cloud Drive đang khởi chạy ở khay hệ thống.")
		setWindowText(st.btnCancel, "Đóng")
		_, _, _ = procEnableWindow.Call(uintptr(st.btnCancel), 1)
		return 0
	case wmClose:
		if st.installing {
			return 0
		}
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(uMsg), wParam, lParam)
	return r
}

func (st *setupUIState) startInstallClicked() {
	if st.installing || st.finished {
		return
	}
	isChecked := func(hw windows.Handle) bool {
		r, _, _ := procSendMessageW.Call(uintptr(hw), bmGetCheck, 0, 0)
		return r == bstChecked
	}
	st.opts.CreateStartup = isChecked(st.chkStartup)
	st.opts.CreateDesktop = isChecked(st.chkDesktop)
	st.opts.ExplorerMenus = isChecked(st.chkCtxMenu)
	st.installing = true

	_, _, _ = procEnableWindow.Call(uintptr(st.chkStartup), 0)
	_, _, _ = procEnableWindow.Call(uintptr(st.chkDesktop), 0)
	_, _, _ = procEnableWindow.Call(uintptr(st.chkCtxMenu), 0)
	_, _, _ = procEnableWindow.Call(uintptr(st.btnInstall), 0)
	_, _, _ = procEnableWindow.Call(uintptr(st.btnCancel), 0)

	go func(opts installOptions) {
		err := runInstallPipeline(opts, func(step string) {
			st.mu.Lock()
			st.pendingStep = step
			st.mu.Unlock()
			_, _, _ = procPostMessageW.Call(uintptr(st.hwnd), wmStepMsg, 0, 0)
		})
		st.mu.Lock()
		st.pendingErr = err
		st.mu.Unlock()
		_, _, _ = procPostMessageW.Call(uintptr(st.hwnd), wmDoneMsg, 0, 0)
	}(st.opts)
}

func runInstallPipeline(opts installOptions, report func(string)) error {
	notify := func(s string) {
		if report != nil {
			report(s)
		}
	}

	notify("Đang kiểm tra gói cài đặt...")
	bundleData, err := loadEmbeddedBundle()
	if err != nil {
		return err
	}

	notify("Đang dừng phiên bản cũ (nếu đang chạy)...")
	if err := stopRunningApp(opts.InstallDir); err != nil {
		return err
	}

	if !isWinFspInstalled() {
		notify("Đang cài đặt driver ổ đĩa ảo WinFsp (vui lòng chọn Yes nếu Windows hỏi quyền)...")
		if err := installWinFspFromBundle(bundleData); err != nil {
			return err
		}
	}

	notify("Đang sao chép tệp ứng dụng rClone Cloud Drive...")
	skip := map[string]bool{
		"winfsp.msi":  true,
		"mounts.json": true,
		"rclone.conf": true,
		"rc.htpasswd": true,
	}
	totalBytes, err := ExtractBundleZip(bytes.NewReader(bundleData), int64(len(bundleData)), opts.InstallDir, skip)
	if err != nil {
		return err
	}

	// Ensure uninstaller executable exists even if bundle omitted it.
	uninstPath := filepath.Join(opts.InstallDir, uninstallerName)
	if _, stErr := os.Stat(uninstPath); os.IsNotExist(stErr) {
		if selfExe, exeErr := os.Executable(); exeErr == nil {
			if raw, rErr := os.ReadFile(selfExe); rErr == nil {
				_ = os.WriteFile(uninstPath, raw, 0755)
			}
		}
	}

	notify("Đang thiết lập lối tắt và tích hợp Windows...")
	if err := applyWindowsIntegration(opts, totalBytes); err != nil {
		return err
	}

	if opts.LaunchAfter {
		notify("Đang khởi chạy rClone Cloud Drive...")
		if err := launchInstalledApp(opts.InstallDir); err != nil {
			return err
		}
	}
	return nil
}

func isWinFspInstalled() bool {
	for _, keyPath := range []string{`SOFTWARE\WOW6432Node\WinFsp`, `SOFTWARE\WinFsp`} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE)
		if err == nil {
			_ = k.Close()
			return true
		}
	}
	for _, dllPath := range []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "WinFsp", "bin", "winfsp-x64.dll"),
		filepath.Join(os.Getenv("ProgramFiles"), "WinFsp", "bin", "winfsp-x64.dll"),
	} {
		if st, err := os.Stat(dllPath); err == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func installWinFspFromBundle(bundleData []byte) error {
	tmpDir, err := os.MkdirTemp("", "rclone-winfsp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	msiPath := filepath.Join(tmpDir, "winfsp.msi")
	if err := ExtractSingleFileFromZip(bytes.NewReader(bundleData), int64(len(bundleData)), "winfsp.msi", msiPath); err != nil {
		return err
	}

	const seeMaskNoCloseProcess = 0x00000040
	verbPtr, _ := windows.UTF16PtrFromString("runas")
	filePtr, _ := windows.UTF16PtrFromString("msiexec.exe")
	argsPtr, _ := windows.UTF16PtrFromString(fmt.Sprintf(`/i "%s" /qn /norestart`, msiPath))

	sei := shellExecuteInfoW{
		cbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		fMask:        seeMaskNoCloseProcess,
		lpVerb:       verbPtr,
		lpFile:       filePtr,
		lpParameters: argsPtr,
		nShow:        0,
	}
	ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if ok == 0 {
		return fmt.Errorf("không thể khởi chạy trình cài driver WinFsp (người dùng đã từ chối UAC hoặc lỗi hệ thống): %w", callErr)
	}
	if sei.hProcess != 0 {
		defer func() { _ = windows.CloseHandle(sei.hProcess) }()
		_, _ = windows.WaitForSingleObject(sei.hProcess, windows.INFINITE)
		var exitCode uint32
		if err := windows.GetExitCodeProcess(sei.hProcess, &exitCode); err == nil {
			if exitCode != 0 && exitCode != 3010 {
				return fmt.Errorf("cài đặt WinFsp trả về mã lỗi %d", exitCode)
			}
		}
	}
	return nil
}

func stopRunningApp(installDir string) error {
	clsPtr, _ := windows.UTF16PtrFromString("RcloneWinMgrTrayClass")
	titlePtr, _ := windows.UTF16PtrFromString("rclone-winmgr")
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), uintptr(unsafe.Pointer(titlePtr)))
	if hwnd != 0 {
		const cmdGracefulQuit = 1003
		_, _, _ = procPostMessageW.Call(hwnd, wmCommand, cmdGracefulQuit, 0)
	}

	// Wait up to 20s for rclone-winmgr.exe and managed rclone.exe processes under installDir to exit.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		alive, err := anyManagedProcessRunning(installDir)
		if err == nil && !alive {
			return nil
		}
		time.Sleep(350 * time.Millisecond)
	}
	alive, _ := anyManagedProcessRunning(installDir)
	if alive {
		return errors.New("ứng dụng cũ đang giữ tệp hoặc ổ đĩa chưa kịp ngắt. Vui lòng đóng các tệp đang mở trên ổ đám mây và thử lại")
	}
	return nil
}

func anyManagedProcessRunning(installDir string) (bool, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(snap) }()

	normDir := strings.ToLower(filepath.Clean(installDir)) + `\`
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return false, nil
	}
	selfPID := uint32(os.Getpid())
	for {
		if pe.ProcessID != selfPID {
			exeName := strings.ToLower(windows.UTF16ToString(pe.ExeFile[:]))
			if exeName == "rclone-winmgr.exe" {
				return true, nil
			}
			if exeName == "rclone.exe" {
				if fullPath := queryProcessPath(pe.ProcessID); fullPath != "" {
					if strings.HasPrefix(strings.ToLower(filepath.Clean(fullPath)), normDir) {
						return true, nil
					}
				}
			}
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return false, nil
}

func queryProcessPath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

type lnkSpec struct {
	LinkPath    string `json:"linkPath"`
	TargetPath  string `json:"targetPath"`
	Arguments   string `json:"arguments"`
	WorkingDir  string `json:"workingDir"`
	IconPath    string `json:"iconPath"`
	Description string `json:"description"`
}

func createShortcutsHidden(specs []lnkSpec) error {
	if len(specs) == 0 {
		return nil
	}
	raw, err := json.Marshal(specs)
	if err != nil {
		return err
	}
	psScript := `
$OutputEncoding = [System.Text.Encoding]::UTF8
$items = $env:WINST_LINKS | ConvertFrom-Json
$wsh = New-Object -ComObject WScript.Shell
foreach ($it in $items) {
    $dir = Split-Path -Parent $it.linkPath
    if ($dir -and -not (Test-Path -LiteralPath $dir)) { New-Item -ItemType Directory -Force -Path $dir | Out-Null }
    $lnk = $wsh.CreateShortcut($it.linkPath)
    $lnk.TargetPath = $it.targetPath
    $lnk.Arguments = $it.arguments
    $lnk.WorkingDirectory = $it.workingDir
    $lnk.IconLocation = $it.iconPath
    $lnk.Description = $it.description
    $lnk.Save()
}
`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", psScript)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	cmd.Env = append(os.Environ(), "WINST_LINKS="+string(raw))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("tạo lối tắt thất bại: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func applyWindowsIntegration(opts installOptions, totalBytes uint64) error {
	exePath := filepath.Join(opts.InstallDir, "rclone-winmgr.exe")
	rclonePath := filepath.Join(opts.InstallDir, "rclone.exe")
	mountsPath := filepath.Join(opts.InstallDir, "mounts.json")
	uiArgs := fmt.Sprintf(`--config "%s" --rclone "%s" --open-ui`, mountsPath, rclonePath)
	bgArgs := fmt.Sprintf(`--config "%s" --rclone "%s"`, mountsPath, rclonePath)

	appData := os.Getenv("AppData")
	startupDir := resolveShellFolder("Startup", filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"))
	startMenuDir := resolveShellFolder("Programs", filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs"))
	desktopDir := resolveShellFolder("Desktop", filepath.Join(os.Getenv("UserProfile"), "Desktop"))

	var shortcuts []lnkSpec
	if opts.CreateStartup {
		shortcuts = append(shortcuts, lnkSpec{
			LinkPath:    filepath.Join(startupDir, shortcutName),
			TargetPath:  exePath,
			Arguments:   bgArgs,
			WorkingDir:  opts.InstallDir,
			IconPath:    exePath + ",0",
			Description: appDisplayName,
		})
		_ = os.Remove(filepath.Join(startupDir, legacyStartupLink))
		// Remove legacy Scheduled Task if it exists so Windows Startup Apps only runs one clean entry.
		delCmd := exec.Command("schtasks.exe", "/Delete", "/TN", "RcloneWinMgr", "/F")
		delCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		_ = delCmd.Run()
	}
	if opts.CreateDesktop {
		shortcuts = append(shortcuts,
			lnkSpec{
				LinkPath:    filepath.Join(startMenuDir, shortcutName),
				TargetPath:  exePath,
				Arguments:   uiArgs,
				WorkingDir:  opts.InstallDir,
				IconPath:    exePath + ",0",
				Description: appDisplayName,
			},
			lnkSpec{
				LinkPath:    filepath.Join(desktopDir, shortcutName),
				TargetPath:  exePath,
				Arguments:   uiArgs,
				WorkingDir:  opts.InstallDir,
				IconPath:    exePath + ",0",
				Description: appDisplayName,
			},
		)
		_ = os.Remove(filepath.Join(startMenuDir, legacyStartupLink))
		_ = os.Remove(filepath.Join(desktopDir, legacyStartupLink))
	}
	if err := createShortcutsHidden(shortcuts); err != nil {
		return err
	}

	if opts.ExplorerMenus {
		if err := writeExplorerContextMenus(opts.InstallDir); err != nil {
			return err
		}
	}

	return writeUninstallRegistry(opts.InstallDir, totalBytes)
}

func writeExplorerContextMenus(installDir string) error {
	entries := BuildExplorerContextEntries(installDir)
	for _, root := range []string{`Software\Classes\*\shell`, `Software\Classes\Directory\shell`} {
		for _, e := range entries {
			keyPath := root + `\` + e.KeyName
			k, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
			if err != nil {
				return err
			}
			_ = k.SetStringValue("MUIVerb", e.MUIVerb)
			_ = k.SetStringValue("Icon", e.Icon)
			_ = k.Close()

			cmdKey, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath+`\command`, registry.SET_VALUE)
			if err != nil {
				return err
			}
			_ = cmdKey.SetStringValue("", e.Command)
			_ = cmdKey.Close()
		}
	}
	return nil
}

func writeUninstallRegistry(installDir string, totalBytes uint64) error {
	info := BuildUninstallRegInfo(installDir, totalBytes)
	_ = registry.DeleteKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`+legacyUninstKey)

	k, _, err := registry.CreateKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Uninstall\`+info.KeyName,
		registry.SET_VALUE,
	)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()

	_ = k.SetStringValue("DisplayName", info.DisplayName)
	_ = k.SetStringValue("DisplayIcon", info.DisplayIcon)
	_ = k.SetStringValue("Publisher", info.Publisher)
	_ = k.SetStringValue("DisplayVersion", info.DisplayVersion)
	_ = k.SetStringValue("InstallLocation", info.InstallLocation)
	_ = k.SetStringValue("UninstallString", info.UninstallString)
	_ = k.SetDWordValue("NoModify", 1)
	_ = k.SetDWordValue("NoRepair", 1)
	_ = k.SetDWordValue("EstimatedSize", info.EstimatedSizeKB)
	return nil
}

func resolveShellFolder(valueName, fallback string) string {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`, registry.QUERY_VALUE)
	if err != nil {
		return fallback
	}
	defer func() { _ = k.Close() }()
	val, _, err := k.GetStringValue(valueName)
	if err != nil || strings.TrimSpace(val) == "" {
		return fallback
	}
	expanded, expErr := registry.ExpandString(val)
	if expErr == nil && strings.TrimSpace(expanded) != "" {
		return filepath.Clean(expanded)
	}
	return filepath.Clean(val)
}

func launchInstalledApp(installDir string) error {
	exePath := filepath.Join(installDir, "rclone-winmgr.exe")
	mountsPath := filepath.Join(installDir, "mounts.json")
	rclonePath := filepath.Join(installDir, "rclone.exe")
	args := fmt.Sprintf(`--config "%s" --rclone "%s" --open-ui`, mountsPath, rclonePath)

	verbPtr, _ := windows.UTF16PtrFromString("open")
	exePtr, _ := windows.UTF16PtrFromString(exePath)
	argPtr, _ := windows.UTF16PtrFromString(args)
	dirPtr, _ := windows.UTF16PtrFromString(installDir)
	const swShowNormal = 1
	ret, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(exePtr)),
		uintptr(unsafe.Pointer(argPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		swShowNormal,
	)
	if ret > 32 {
		return nil
	}

	cmd := exec.Command(exePath, "--config", mountsPath, "--rclone", rclonePath, "--open-ui")
	cmd.Dir = installDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	return cmd.Start()
}

func createUIFont(name string, height, weight int) windows.Handle {
	ptr, _ := windows.UTF16PtrFromString(name)
	h, _, _ := procCreateFontW.Call(
		uintptr(height), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(ptr)),
	)
	return windows.Handle(h)
}

func getScreenDPI() int {
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return 96
	}
	defer func() { _, _, _ = procReleaseDC.Call(0, dc) }()
	dpi, _, _ := procGetDeviceCaps.Call(dc, logPixelsY)
	if dpi < 96 {
		return 96
	}
	return int(dpi)
}

func setWindowText(hw windows.Handle, text string) {
	if hw == 0 {
		return
	}
	ptr, _ := windows.UTF16PtrFromString(text)
	_, _, _ = procSetWindowTextW.Call(uintptr(hw), uintptr(unsafe.Pointer(ptr)))
}

func msgBoxError(hwnd windows.Handle, caption, text string) {
	const mbOKError = 0x00000010 | 0x00010000
	tPtr, _ := windows.UTF16PtrFromString(text)
	cPtr, _ := windows.UTF16PtrFromString(caption)
	_, _, _ = procMessageBoxW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(tPtr)), uintptr(unsafe.Pointer(cPtr)), mbOKError)
}

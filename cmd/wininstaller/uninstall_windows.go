//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func runUninstaller(installDir string, silent bool) int {
	exePath, _ := os.Executable()
	if strings.EqualFold(filepath.Base(exePath), uninstallerName) {
		installDir = filepath.Dir(exePath)
	}
	installDir = filepath.Clean(installDir)

	keepData := true
	if !silent {
		const (
			mbYesNo      = 0x00000004
			mbIconQuest  = 0x00000020
			mbTopMost    = 0x00040000
			idYes        = 6
			idNo         = 7
		)
		confirmTxt, _ := windows.UTF16PtrFromString("Bạn có chắc muốn gỡ cài đặt rClone Cloud Drive khỏi máy tính không?")
		capPtr, _ := windows.UTF16PtrFromString(uninstallTitle)
		res, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(confirmTxt)), uintptr(unsafe.Pointer(capPtr)), mbYesNo|mbIconQuest|mbTopMost)
		if res != idYes {
			return 0
		}

		dataTxt, _ := windows.UTF16PtrFromString(
			"Bạn có muốn GIỮ LẠI tài khoản đã đăng nhập và cấu hình ổ đĩa để dùng cho lần cài sau không?\n\n" +
				"• Chọn Yes: Gỡ phần mềm nhưng giữ lại tài khoản & cấu hình.\n" +
				"• Chọn No: Xóa sạch toàn bộ phần mềm, tài khoản và bộ nhớ đệm.",
		)
		dataRes, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(dataTxt)), uintptr(unsafe.Pointer(capPtr)), mbYesNo|mbIconQuest|mbTopMost)
		keepData = dataRes != idNo
	}

	if err := stopRunningApp(installDir); err != nil {
		if !silent {
			msgBoxError(0, uninstallTitle, err.Error())
		}
		return 1
	}

	removeWindowsIntegration()

	for _, name := range []string{"rclone-winmgr.exe", "rclone.exe", "rclone.ico"} {
		_ = os.Remove(filepath.Join(installDir, name))
	}
	if !keepData {
		for _, item := range []string{"mounts.json", "rclone.conf", "rc.htpasswd", "cache", "logs", "ui-profile", "trash-stage", "scripts", "backup_legacy"} {
			_ = os.RemoveAll(filepath.Join(installDir, item))
		}
	}

	scheduleSelfDelete(exePath, installDir, !keepData)

	if !silent {
		const mbOKInfo = 0x00000040 | 0x00040000
		doneTxt, _ := windows.UTF16PtrFromString("Đã gỡ cài đặt rClone Cloud Drive thành công.")
		capPtr, _ := windows.UTF16PtrFromString(uninstallTitle)
		_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(doneTxt)), uintptr(unsafe.Pointer(capPtr)), mbOKInfo)
	}
	return 0
}

func removeWindowsIntegration() {
	appData := os.Getenv("AppData")
	userProfile := os.Getenv("UserProfile")
	startupDir := resolveShellFolder("Startup", filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup"))
	startMenuDir := resolveShellFolder("Programs", filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs"))
	desktopDir := resolveShellFolder("Desktop", filepath.Join(userProfile, "Desktop"))
	for _, p := range []string{
		filepath.Join(startupDir, shortcutName),
		filepath.Join(startupDir, legacyStartupLink),
		filepath.Join(startMenuDir, shortcutName),
		filepath.Join(startMenuDir, legacyStartupLink),
		filepath.Join(desktopDir, shortcutName),
		filepath.Join(desktopDir, legacyStartupLink),
		filepath.Join(userProfile, "Desktop", shortcutName),
	} {
		_ = os.Remove(p)
	}

	delTask := exec.Command("schtasks.exe", "/Delete", "/TN", "RcloneWinMgr", "/F")
	delTask.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	_ = delTask.Run()

	for _, root := range []string{`Software\Classes\*\shell`, `Software\Classes\Directory\shell`} {
		for _, kName := range []string{"RcloneShareView", "RcloneShareEdit", "RcloneShareAnon", "RcloneTrash"} {
			_ = registry.DeleteKey(registry.CURRENT_USER, root+`\`+kName+`\command`)
			_ = registry.DeleteKey(registry.CURRENT_USER, root+`\`+kName)
		}
	}

	for _, kName := range []string{uninstallRegKey, legacyUninstKey} {
		_ = registry.DeleteKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Uninstall\`+kName)
	}
}

func scheduleSelfDelete(selfExe, installDir string, removeDir bool) {
	if selfExe == "" {
		return
	}
	script := fmt.Sprintf(`ping 127.0.0.1 -n 3 >nul & del /f /q "%s"`, selfExe)
	if removeDir {
		script += fmt.Sprintf(` & rmdir /s /q "%s"`, installDir)
	}
	cmd := exec.Command("cmd.exe", "/c", script)
	cmd.Dir = os.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
	}
	_ = cmd.Start()
}

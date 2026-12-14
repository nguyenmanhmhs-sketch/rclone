//go:build cmount && windows

package cmount

import (
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	shcneRenameItem   = 0x00000001
	shcneCreate       = 0x00000002
	shcneDelete       = 0x00000004
	shcneMkdir        = 0x00000008
	shcneRmdir        = 0x00000010
	shcneUpdateDir    = 0x00001000
	shcneRenameFolder = 0x00020000

	shcnfPathW       = 0x0005
	shcnfFlushNoWait = 0x2000
)

var (
	shell32DLL         = windows.NewLazySystemDLL("shell32.dll")
	procSHChangeNotify = shell32DLL.NewProc("SHChangeNotify")
)

func fusePathToWindowsPath(mountpoint, fusePath string) string {
	mp := strings.TrimRight(strings.TrimSpace(mountpoint), `\/`)
	if mp == "" {
		return ""
	}
	rel := strings.Trim(fusePath, "/")
	if rel == "" {
		return mp + `\`
	}
	return mp + `\` + strings.ReplaceAll(rel, "/", `\`)
}

func shChangeNotifyPath(event uint32, path1, path2 string) {
	if path1 == "" {
		return
	}
	p1, err := windows.UTF16PtrFromString(path1)
	if err != nil {
		return
	}
	var p2 uintptr
	if path2 != "" {
		u2, err := windows.UTF16PtrFromString(path2)
		if err != nil {
			return
		}
		p2 = uintptr(unsafe.Pointer(u2))
	}
	// SHCNF_FLUSHNOWAIT returns immediately so shell notifications never stall FUSE threads.
	_, _, _ = procSHChangeNotify.Call(
		uintptr(event),
		uintptr(shcnfPathW|shcnfFlushNoWait),
		uintptr(unsafe.Pointer(p1)),
		p2,
	)
}

func (fsys *FS) notifyShellEvent(event uint32, fusePath string) {
	winPath := fusePathToWindowsPath(fsys.mountpoint, fusePath)
	if winPath == "" {
		return
	}
	shChangeNotifyPath(event, winPath, "")
	parent := filepath.Dir(winPath)
	if parent != "" && parent != "." {
		shChangeNotifyPath(shcneUpdateDir, parent, "")
	}
}

func (fsys *FS) notifyShellCreate(fusePath string) {
	fsys.notifyShellEvent(shcneCreate, fusePath)
}

func (fsys *FS) notifyShellDelete(fusePath string) {
	fsys.notifyShellEvent(shcneDelete, fusePath)
}

func (fsys *FS) notifyShellMkdir(fusePath string) {
	fsys.notifyShellEvent(shcneMkdir, fusePath)
}

func (fsys *FS) notifyShellRmdir(fusePath string) {
	fsys.notifyShellEvent(shcneRmdir, fusePath)
}

func (fsys *FS) notifyShellRename(oldPath, newPath string, isDir bool) {
	winOld := fusePathToWindowsPath(fsys.mountpoint, oldPath)
	winNew := fusePathToWindowsPath(fsys.mountpoint, newPath)
	if winOld == "" || winNew == "" {
		return
	}
	ev := uint32(shcneRenameItem)
	if isDir {
		ev = shcneRenameFolder
	}
	shChangeNotifyPath(ev, winOld, winNew)
	oldParent := filepath.Dir(winOld)
	newParent := filepath.Dir(winNew)
	if oldParent != "" && oldParent != "." {
		shChangeNotifyPath(shcneUpdateDir, oldParent, "")
	}
	if newParent != "" && newParent != "." && !strings.EqualFold(newParent, oldParent) {
		shChangeNotifyPath(shcneUpdateDir, newParent, "")
	}
}

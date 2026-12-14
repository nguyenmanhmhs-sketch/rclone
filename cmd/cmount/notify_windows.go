//go:build cmount && windows

package cmount

import (
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/rclone/rclone/fs"
	"github.com/winfsp/cgofuse/fuse"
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

type hostNotifyEvent struct {
	path      string
	action    uint32
	entryType fs.EntryType
	remote    bool
}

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

func (fsys *FS) startNotifier() {
	fsys.notifyMu.Lock()
	if fsys.notifyCh != nil {
		fsys.notifyMu.Unlock()
		return
	}
	ch := make(chan hostNotifyEvent, 256)
	fsys.notifyCh = ch
	fsys.notifyMu.Unlock()

	if fsys.VFS != nil {
		fsys.VFS.SetChangeNotify(fsys.notifyRemoteChange)
	}

	go func() {
		for ev := range ch {
			fsys.notifyMu.RLock()
			h := fsys.host
			destroyed := fsys.destroyed.Load() != 0
			fsys.notifyMu.RUnlock()
			if h != nil && !destroyed {
				if ev.remote {
					fsys.handleRemoteChange(h, ev.path, ev.entryType)
				} else {
					// Dispatch asynchronously off FUSE callbacks because WinFsp FspFileSystemNotifyBegin locks the dispatcher.
					h.Notify(ev.path, ev.action)
				}
			}
		}
	}()
}

func (fsys *FS) stopNotifier() {
	if fsys.VFS != nil {
		fsys.VFS.SetChangeNotify(nil)
	}
	fsys.notifyMu.Lock()
	fsys.host = nil
	if fsys.notifyCh != nil {
		close(fsys.notifyCh)
		fsys.notifyCh = nil
	}
	fsys.notifyMu.Unlock()
}

func (fsys *FS) notifyRemoteChange(relativePath string, entryType fs.EntryType) {
	fsys.notifyMu.RLock()
	if fsys.notifyCh != nil && fsys.destroyed.Load() == 0 {
		select {
		case fsys.notifyCh <- hostNotifyEvent{path: relativePath, entryType: entryType, remote: true}:
		default:
		}
	}
	fsys.notifyMu.RUnlock()
}

func (fsys *FS) handleRemoteChange(h *fuse.FileSystemHost, relativePath string, entryType fs.EntryType) {
	rel := strings.Trim(relativePath, "/")
	if rel == "" {
		h.Notify("/", fuse.NOTIFY_UTIME|fuse.NOTIFY_CHMOD)
		shChangeNotifyPath(shcneUpdateDir, fusePathToWindowsPath(fsys.mountpoint, "/"), "")
		return
	}

	fusePath := "/" + rel
	winPath := fusePathToWindowsPath(fsys.mountpoint, fusePath)

	var isDir bool
	var exists bool
	if fsys.VFS != nil {
		if node, err := fsys.VFS.Stat(rel); err == nil && node != nil {
			exists = true
			isDir = node.IsDir()
		}
	}

	if exists {
		if isDir {
			h.Notify(fusePath, fuse.NOTIFY_MKDIR|fuse.NOTIFY_UTIME)
			shChangeNotifyPath(shcneMkdir, winPath, "")
		} else {
			h.Notify(fusePath, fuse.NOTIFY_CREATE|fuse.NOTIFY_UTIME|fuse.NOTIFY_TRUNCATE)
			shChangeNotifyPath(shcneCreate, winPath, "")
		}
	} else if entryType == fs.EntryDirectory {
		h.Notify(fusePath, fuse.NOTIFY_RMDIR)
		shChangeNotifyPath(shcneRmdir, winPath, "")
	} else {
		h.Notify(fusePath, fuse.NOTIFY_UNLINK)
		shChangeNotifyPath(shcneDelete, winPath, "")
	}

	if winPath != "" {
		if parent := filepath.Dir(winPath); parent != "" && parent != "." {
			shChangeNotifyPath(shcneUpdateDir, parent, "")
		}
	}
}

func (fsys *FS) enqueueHostNotify(fusePath string, action uint32) {
	if fusePath == "" {
		return
	}
	fsys.notifyMu.RLock()
	if fsys.notifyCh != nil && fsys.destroyed.Load() == 0 {
		select {
		case fsys.notifyCh <- hostNotifyEvent{path: fusePath, action: action}:
		default:
		}
	}
	fsys.notifyMu.RUnlock()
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
	fsys.enqueueHostNotify(fusePath, fuse.NOTIFY_CREATE)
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

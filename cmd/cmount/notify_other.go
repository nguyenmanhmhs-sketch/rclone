//go:build cmount && !windows

package cmount

type hostNotifyEvent struct{}

func (fsys *FS) startNotifier()                         {}
func (fsys *FS) stopNotifier()                          {}
func (fsys *FS) notifyShellCreate(string)               {}
func (fsys *FS) notifyShellDelete(string)               {}
func (fsys *FS) notifyShellMkdir(string)                {}
func (fsys *FS) notifyShellRmdir(string)                {}
func (fsys *FS) notifyShellRename(string, string, bool) {}

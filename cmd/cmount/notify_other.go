//go:build cmount && !windows

package cmount

func (fsys *FS) notifyShellCreate(string)             {}
func (fsys *FS) notifyShellDelete(string)             {}
func (fsys *FS) notifyShellMkdir(string)              {}
func (fsys *FS) notifyShellRmdir(string)              {}
func (fsys *FS) notifyShellRename(string, string, bool) {}

//go:build !windows

package vfscache

func moveToRecycleBinOS(localPath string) error {
	return ErrRecycleUnsupported
}

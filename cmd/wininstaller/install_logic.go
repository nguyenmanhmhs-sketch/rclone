package main

import (
	"archive/zip"
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/rclone/rclone/fs"
)

const (
	appDisplayName    = "rClone Cloud Drive"
	appSetupTitle     = "rClone Cloud Drive — Cài đặt"
	uninstallTitle    = "rClone Cloud Drive — Gỡ cài đặt"
	uninstallRegKey   = "rCloneCloudDrive"
	legacyUninstKey   = "CloudDrive"
	shortcutName      = "rClone Cloud Drive.lnk"
	legacyStartupLink = "Cloud Drive.lnk"
	uninstallerName   = "rClone Cloud Drive Uninstall.exe"
	bundleEntryName   = "bundle.zip"
)

var (
	//go:embed payload/*
	embeddedPayloadFS embed.FS

	errNoEmbeddedBundle = errors.New("không tìm thấy gói cài đặt nhúng trong tệp thực thi")
)

// ExplorerContextEntry describes one Windows Explorer context-menu verb for files and folders.
type ExplorerContextEntry struct {
	KeyName string
	MUIVerb string
	Icon    string
	Command string
}

// UninstallRegInfo describes Windows Add/Remove Programs metadata for the installed app.
type UninstallRegInfo struct {
	KeyName         string
	DisplayName     string
	DisplayIcon     string
	Publisher       string
	DisplayVersion  string
	InstallLocation string
	UninstallString string
	EstimatedSizeKB uint32
}

// loadEmbeddedBundle reads bundle.zip embedded inside the installer executable.
func loadEmbeddedBundle() ([]byte, error) {
	data, err := embeddedPayloadFS.ReadFile("payload/" + bundleEntryName)
	if err != nil {
		return nil, errNoEmbeddedBundle
	}
	if len(data) == 0 {
		return nil, errNoEmbeddedBundle
	}
	return data, nil
}

// ExtractBundleZip extracts application binaries from a ZIP archive into installDir while
// protecting against Zip Slip and skipping any preserved configuration filenames.
func ExtractBundleZip(r io.ReaderAt, size int64, installDir string, skipEntries map[string]bool) (uint64, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return 0, fmt.Errorf("đọc gói cài đặt thất bại: %w", err)
	}
	if err := os.MkdirAll(installDir, 0700); err != nil {
		return 0, err
	}

	var totalBytes uint64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		cleanName := filepath.Clean(f.Name)
		if cleanName == "." || filepath.IsAbs(cleanName) || strings.HasPrefix(cleanName, "..") || strings.ContainsRune(cleanName, ':') {
			return 0, fmt.Errorf("đường dẫn không hợp lệ trong gói: %q", f.Name)
		}
		base := filepath.Base(cleanName)
		if skipEntries != nil && skipEntries[strings.ToLower(base)] {
			continue
		}

		dst := filepath.Join(installDir, cleanName)
		rel, err := filepath.Rel(installDir, dst)
		if err != nil || strings.HasPrefix(rel, "..") {
			return 0, fmt.Errorf("đường dẫn vượt ra ngoài thư mục cài đặt: %q", f.Name)
		}

		if err := extractZipFileAtomic(f, dst); err != nil {
			return 0, err
		}
		totalBytes += f.UncompressedSize64
	}
	return totalBytes, nil
}

// ExtractSingleFileFromZip writes a named entry from a ZIP archive to dstPath atomically.
func ExtractSingleFileFromZip(r io.ReaderAt, size int64, entryName, dstPath string) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	for _, f := range zr.File {
		if strings.EqualFold(filepath.Base(f.Name), entryName) && !f.FileInfo().IsDir() {
			return extractZipFileAtomic(f, dstPath)
		}
	}
	return fmt.Errorf("không tìm thấy %q trong gói cài đặt", entryName)
}

func extractZipFileAtomic(f *zip.File, dstPath string) error {
	if dir := filepath.Dir(dstPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".wininst-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, rc); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// BuildExplorerContextEntries returns Windows Explorer shell verbs configured for the app.
func BuildExplorerContextEntries(installDir string) []ExplorerContextEntry {
	exePath := filepath.Join(installDir, "rclone-winmgr.exe")
	icoPath := filepath.Join(installDir, "rclone.ico")
	return []ExplorerContextEntry{
		{
			KeyName: "RcloneShareView",
			MUIVerb: "Chia sẻ: link xem (trong tổ chức)",
			Icon:    icoPath,
			Command: fmt.Sprintf(`"%s" --action share --path "%%1" --type view --scope organization`, exePath),
		},
		{
			KeyName: "RcloneShareEdit",
			MUIVerb: "Chia sẻ: link chỉnh sửa (trong tổ chức)",
			Icon:    icoPath,
			Command: fmt.Sprintf(`"%s" --action share --path "%%1" --type edit --scope organization`, exePath),
		},
		{
			KeyName: "RcloneShareAnon",
			MUIVerb: "Chia sẻ: link xem (ai có link)",
			Icon:    icoPath,
			Command: fmt.Sprintf(`"%s" --action share --path "%%1" --type view --scope anonymous`, exePath),
		},
		{
			KeyName: "RcloneTrash",
			MUIVerb: "Xoá (có backup máy)",
			Icon:    icoPath,
			Command: fmt.Sprintf(`"%s" --action trash --path "%%1"`, exePath),
		},
	}
}

// BuildUninstallRegInfo returns Windows Settings -> Installed apps registration metadata.
func BuildUninstallRegInfo(installDir string, totalBytes uint64) UninstallRegInfo {
	exePath := filepath.Join(installDir, "rclone-winmgr.exe")
	uninstPath := filepath.Join(installDir, uninstallerName)
	sizeKB := uint32(totalBytes / 1024)
	if sizeKB == 0 {
		sizeKB = 150000
	}
	return UninstallRegInfo{
		KeyName:         uninstallRegKey,
		DisplayName:     appDisplayName,
		DisplayIcon:     exePath + ",0",
		Publisher:       "rClone Cloud Drive",
		DisplayVersion:  strings.TrimPrefix(fs.Version, "v"),
		InstallLocation: installDir,
		UninstallString: fmt.Sprintf(`"%s" --uninstall`, uninstPath),
		EstimatedSizeKB: sizeKB,
	}
}

func defaultInstallDir(localAppData string) string {
	if strings.TrimSpace(localAppData) == "" {
		return `C:\rclone-winmgr`
	}
	return filepath.Join(localAppData, "rclone-winmgr")
}

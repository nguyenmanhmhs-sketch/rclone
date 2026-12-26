// Package main builds Debian/Ubuntu/Linux Mint .deb packages in pure Go with zero external tools.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type debFileEntry struct {
	ArchivePath string
	Mode        int64
	Data        []byte
	IsDir       bool
}

func main() {
	var (
		version    = flag.String("version", "1.0.0", "Debian package version (without leading v)")
		winmgrBin  = flag.String("winmgr", "", "path to linux/amd64 rclone-cloud-drive binary")
		rcloneBin  = flag.String("rclone", "", "path to linux/amd64 rclone binary")
		iconPNG    = flag.String("icon", "", "path to PNG icon")
		outPath    = flag.String("out", "", "output .deb file path")
	)
	flag.Parse()

	if *winmgrBin == "" || *rcloneBin == "" || *iconPNG == "" || *outPath == "" {
		fmt.Fprintln(os.Stderr, "all flags -winmgr, -rclone, -icon, -out are required")
		os.Exit(2)
	}

	winmgrData, err := os.ReadFile(*winmgrBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read winmgr: %v\n", err)
		os.Exit(1)
	}
	rcloneData, err := os.ReadFile(*rcloneBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read rclone: %v\n", err)
		os.Exit(1)
	}
	iconData, err := os.ReadFile(*iconPNG)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read icon: %v\n", err)
		os.Exit(1)
	}

	debBytes, err := BuildDebianPackage(strings.TrimPrefix(strings.TrimSpace(*version), "v"), winmgrData, rcloneData, iconData, time.Now().UTC())
	if err != nil {
		fmt.Fprintf(os.Stderr, "build deb: %v\n", err)
		os.Exit(1)
	}
	if dir := filepath.Dir(*outPath); dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0755); mkErr != nil {
			fmt.Fprintf(os.Stderr, "mkdir: %v\n", mkErr)
			os.Exit(1)
		}
	}
	if err := os.WriteFile(*outPath, debBytes, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "write deb: %v\n", err)
		os.Exit(1)
	}
}

// BuildDebianPackage constructs a complete amd64 .deb archive for Ubuntu/Linux Mint.
func BuildDebianPackage(cleanVersion string, winmgrBin, rcloneBin, iconPNG []byte, modTime time.Time) ([]byte, error) {
	if cleanVersion == "" {
		cleanVersion = "1.0.0"
	}

	wrapperScript := []byte("#!/bin/sh\nexec /usr/lib/rclone-cloud-drive/rclone-cloud-drive \"$@\"\n")
	desktopEntry := []byte(`[Desktop Entry]
Version=1.0
Type=Application
Name=rClone Cloud Drive
GenericName=Cloud Drive
Comment=Mount and sync OneDrive, SharePoint, Google Drive, and MEGA on Linux
Keywords=rclone;cloud;drive;onedrive;sharepoint;google;gdrive;mega;sync;mount;
Exec=/usr/lib/rclone-cloud-drive/rclone-cloud-drive --open-ui
Icon=rclone-cloud-drive
Terminal=false
Categories=Network;FileTransfer;Utility;
StartupNotify=true
`)
	autostartEntry := []byte(`[Desktop Entry]
Type=Application
Name=rClone Cloud Drive
Exec=/usr/lib/rclone-cloud-drive/rclone-cloud-drive
Icon=rclone-cloud-drive
Terminal=false
X-GNOME-Autostart-enabled=true
`)

	dataEntries := []debFileEntry{
		{ArchivePath: "./usr/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/bin/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/lib/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/lib/rclone-cloud-drive/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/share/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/share/applications/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/share/pixmaps/", Mode: 0755, IsDir: true},
		{ArchivePath: "./etc/", Mode: 0755, IsDir: true},
		{ArchivePath: "./etc/xdg/", Mode: 0755, IsDir: true},
		{ArchivePath: "./etc/xdg/autostart/", Mode: 0755, IsDir: true},
		{ArchivePath: "./usr/lib/rclone-cloud-drive/rclone-cloud-drive", Mode: 0755, Data: winmgrBin},
		{ArchivePath: "./usr/lib/rclone-cloud-drive/rclone", Mode: 0755, Data: rcloneBin},
		{ArchivePath: "./usr/bin/rclone-cloud-drive", Mode: 0755, Data: wrapperScript},
		{ArchivePath: "./usr/share/pixmaps/rclone-cloud-drive.png", Mode: 0644, Data: iconPNG},
		{ArchivePath: "./usr/share/applications/rclone-cloud-drive.desktop", Mode: 0644, Data: desktopEntry},
		{ArchivePath: "./etc/xdg/autostart/rclone-cloud-drive.desktop", Mode: 0644, Data: autostartEntry},
	}

	var totalSize int64
	for _, e := range dataEntries {
		totalSize += int64(len(e.Data))
	}
	installedKB := (totalSize + 1023) / 1024

	controlText := fmt.Sprintf(`Package: rclone-cloud-drive
Version: %s
Section: net
Priority: optional
Architecture: amd64
Maintainer: rClone Cloud Drive <noreply@github.com>
Depends: fuse3 | fuse, xdg-utils
Recommends: python3-gi, gir1.2-ayatanaappindicator3-0.1 | gir1.2-appindicator3-0.1, gir1.2-webkit2-4.1 | gir1.2-webkit2-4.0
Installed-Size: %d
Description: rClone Cloud Drive for OneDrive, SharePoint, Google Drive and MEGA
 Mount and sync OneDrive Personal, OneDrive for Business, SharePoint Online,
 Google Drive, and MEGA seamlessly on Linux Mint and Ubuntu.
`, cleanVersion, installedKB)

	postinst := []byte(`#!/bin/sh
set -e
if command -v update-desktop-database >/dev/null 2>&1; then
    update-desktop-database -q /usr/share/applications || true
fi
exit 0
`)
	prerm := []byte(`#!/bin/sh
set -e
pkill -TERM -f "/usr/lib/rclone-cloud-drive/rclone-cloud-drive" >/dev/null 2>&1 || true
exit 0
`)

	controlEntries := []debFileEntry{
		{ArchivePath: "./control", Mode: 0644, Data: []byte(controlText)},
		{ArchivePath: "./postinst", Mode: 0755, Data: postinst},
		{ArchivePath: "./prerm", Mode: 0755, Data: prerm},
	}

	controlTarGz, err := buildTarGz(controlEntries, modTime)
	if err != nil {
		return nil, err
	}
	dataTarGz, err := buildTarGz(dataEntries, modTime)
	if err != nil {
		return nil, err
	}

	var arBuf bytes.Buffer
	arBuf.WriteString("!<arch>\n")
	writeArMember(&arBuf, "debian-binary", []byte("2.0\n"), 0100644, modTime)
	writeArMember(&arBuf, "control.tar.gz", controlTarGz, 0100644, modTime)
	writeArMember(&arBuf, "data.tar.gz", dataTarGz, 0100644, modTime)
	return arBuf.Bytes(), nil
}

func buildTarGz(entries []debFileEntry, modTime time.Time) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.ArchivePath,
			Mode:     e.Mode,
			Uid:      0,
			Gid:      0,
			Uname:    "root",
			Gname:    "root",
			ModTime:  modTime,
			Format:   tar.FormatUSTAR,
			Typeflag: tar.TypeReg,
			Size:     int64(len(e.Data)),
		}
		if e.IsDir {
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if !e.IsDir && len(e.Data) > 0 {
			if _, err := tw.Write(e.Data); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeArMember(dst *bytes.Buffer, name string, data []byte, mode int, modTime time.Time) {
	hdr := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n",
		name, modTime.Unix(), 0, 0, mode, len(data))
	dst.WriteString(hdr)
	dst.Write(data)
	if len(data)%2 != 0 {
		dst.WriteByte('\n')
	}
}

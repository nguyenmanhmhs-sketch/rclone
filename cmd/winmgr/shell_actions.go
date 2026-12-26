package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var shareURLRe = regexp.MustCompile(`^https?://\S+`)

type shareRequest struct {
	ConfigPath   string
	RclonePath   string
	RcloneConfig string
	TargetPath   string
	LinkType     string
	Scope        string
	Expire       string
	Quiet        bool
}

type shareResult struct {
	URL          string
	Scope        string
	LinkType     string
	Expire       string
	RemoteTarget string
	Err          error
}

type trashRequest struct {
	ConfigPath string
	TargetPath string
	NoUI       bool
}

func resolveRclonePath(explicit string) string {
	trimmed := strings.TrimSpace(explicit)
	if trimmed != "" && !strings.EqualFold(trimmed, "rclone") && !strings.EqualFold(trimmed, "rclone.exe") {
		return trimmed
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "rclone.exe")
		if st, stErr := os.Stat(cand); stErr == nil && !st.IsDir() {
			return cand
		}
	}
	if appData := os.Getenv("LocalAppData"); appData != "" {
		cand := filepath.Join(appData, "rclone-winmgr", "rclone.exe")
		if st, stErr := os.Stat(cand); stErr == nil && !st.IsDir() {
			return cand
		}
	}
	return "rclone"
}

func resolveMountForLocalPath(cfgPath, localPath string) (*MountConfig, string, string, error) {
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" {
		return nil, "", "", fmt.Errorf("thiếu đường dẫn")
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, "", "", fmt.Errorf("đường dẫn không hợp lệ: %w", err)
	}
	if _, err := os.Stat(absPath); err != nil {
		return nil, absPath, "", fmt.Errorf("không tìm thấy đường dẫn:\n%s", absPath)
	}
	var matched *MountConfig
	var rel string
	if len(absPath) >= 2 && absPath[1] == ':' {
		driveLetter := strings.ToUpper(absPath[:2])
		if cfg, err := LoadConfig(cfgPath); err == nil && cfg != nil {
			for i := range cfg.Mounts {
				if strings.EqualFold(strings.TrimSpace(cfg.Mounts[i].DriveLetter), driveLetter) {
					mc := cfg.Mounts[i]
					matched = &mc
					break
				}
			}
		}
		if matched == nil {
			switch driveLetter {
			case "X:":
				matched = &MountConfig{ID: "x", DriveLetter: "X:", Remote: "onedrive:"}
			case "Y:":
				matched = &MountConfig{ID: "y", DriveLetter: "Y:", Remote: "emc-va:"}
			default:
				return nil, absPath, "", fmt.Errorf("ổ %s không phải ổ mount rclone", driveLetter)
			}
		}
		rel = strings.TrimLeft(filepath.ToSlash(absPath[2:]), "/")
	} else {
		if cfg, err := LoadConfig(cfgPath); err == nil && cfg != nil {
			cleanAbs := filepath.Clean(absPath)
			for i := range cfg.Mounts {
				target := strings.TrimSpace(cfg.Mounts[i].DriveLetter)
				if !strings.HasPrefix(target, "/") {
					continue
				}
				cleanTarget := filepath.Clean(target)
				if cleanAbs == cleanTarget || strings.HasPrefix(cleanAbs, cleanTarget+"/") {
					mc := cfg.Mounts[i]
					matched = &mc
					rel = strings.TrimLeft(filepath.ToSlash(strings.TrimPrefix(cleanAbs, cleanTarget)), "/")
					break
				}
			}
		}
		if matched == nil {
			return nil, absPath, "", fmt.Errorf("chỉ hỗ trợ ổ đĩa đã mount (X:, Y:).\nĐường dẫn: %s", absPath)
		}
	}

	remotePrefix := strings.TrimSuffix(strings.TrimSpace(matched.Remote), ":")
	remoteTarget := remotePrefix + ":"
	if rel != "" {
		remoteTarget += rel
	}
	return matched, absPath, remoteTarget, nil
}

func buildShareLinkArgs(remoteTarget, linkType, scope, expire, rcloneConf string) (baseArgs []string, argsWithExpire []string, effectiveExpire string) {
	if linkType != "edit" {
		linkType = "view"
	}
	if scope != "anonymous" {
		scope = "organization"
	}

	baseArgs = make([]string, 0, 12)
	if strings.TrimSpace(rcloneConf) != "" {
		baseArgs = append(baseArgs, "--config", strings.TrimSpace(rcloneConf))
	}
	baseArgs = append(baseArgs,
		"link", remoteTarget,
		"--onedrive-link-scope", scope,
		"--onedrive-link-type", linkType,
		"--onedrive-link-web-url",
	)

	argsWithExpire = append([]string(nil), baseArgs...)
	exp := strings.TrimSpace(expire)
	if scope == "anonymous" {
		if exp == "" {
			exp = "7d"
		}
		effectiveExpire = exp
		argsWithExpire = append(argsWithExpire, "--expire", effectiveExpire)
	} else if exp != "" {
		effectiveExpire = exp
		argsWithExpire = append(argsWithExpire, "--expire", effectiveExpire)
	}
	return baseArgs, argsWithExpire, effectiveExpire
}

func extractShareURL(output string) string {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if m := shareURLRe.FindString(line); m != "" {
			return m
		}
	}
	return ""
}

func executeShareLink(ctx context.Context, req shareRequest) shareResult {
	res := shareResult{
		Scope:    req.Scope,
		LinkType: req.LinkType,
	}
	if res.LinkType != "edit" {
		res.LinkType = "view"
	}
	if res.Scope != "anonymous" {
		res.Scope = "organization"
	}

	matched, _, remoteTarget, err := resolveMountForLocalPath(req.ConfigPath, req.TargetPath)
	if err != nil {
		res.Err = err
		return res
	}
	if matched != nil && isGoogleDriveProvider(matched.Provider) {
		res.Err = fmt.Errorf("Chức năng tạo link công khai tạm thời bị tắt với Google Drive để tránh tự động cấp quyền xem cho bất kỳ ai có liên kết. Hãy mở tệp trên drive.google.com để chia sẻ an toàn.")
		return res
	}
	res.RemoteTarget = remoteTarget

	rcloneBin := resolveRclonePath(req.RclonePath)
	baseArgs, argsToRun, effExpire := buildShareLinkArgs(remoteTarget, res.LinkType, res.Scope, req.Expire, req.RcloneConfig)
	res.Expire = effExpire

	runLink := func(args []string) (string, string, error) {
		cmd := exec.CommandContext(ctx, rcloneBin, args...)
		hideConsoleWindow(cmd)
		out, runErr := cmd.CombinedOutput()
		text := string(out)
		return extractShareURL(text), strings.TrimSpace(text), runErr
	}

	link, rawOut, runErr := runLink(argsToRun)
	if (runErr != nil || link == "") && res.Scope == "organization" && effExpire != "" {
		lower := strings.ToLower(rawOut)
		if strings.Contains(lower, "400") || strings.Contains(lower, "expir") || strings.Contains(lower, "invalidrequest") {
			res.Expire = ""
			link, rawOut, runErr = runLink(baseArgs)
		}
	}

	if runErr != nil || link == "" {
		msg := rawOut
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		lower := strings.ToLower(msg)
		if res.Scope == "anonymous" && (strings.Contains(lower, "invalidrequest") || strings.Contains(lower, "400") || strings.Contains(lower, "not permitted") || strings.Contains(lower, "disabled") || strings.Contains(lower, "accessdenied")) {
			res.Err = fmt.Errorf("Tài khoản/tổ chức không cho phép tạo link công khai (ai có link). Hãy dùng link trong tổ chức.\n\nChi tiết: %s", msg)
			return res
		}
		res.Err = fmt.Errorf("Tạo link thất bại: %s", msg)
		return res
	}

	res.URL = link
	return res
}

func copyDirRecursive(srcDir, dstDir string) (int, error) {
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		srcPath := filepath.Join(srcDir, entry.Name())
		dstPath := filepath.Join(dstDir, entry.Name())
		if entry.IsDir() {
			subCount, err := copyDirRecursive(srcPath, dstPath)
			if err != nil {
				return 0, err
			}
			count += subCount
			continue
		}
		if err := copyFileExact(srcPath, dstPath); err != nil {
			return 0, err
		}
		count++
	}
	return count, nil
}

func copyFileExact(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written != info.Size() {
		return fmt.Errorf("backup không khớp kích thước (%d/%d)", written, info.Size())
	}
	return nil
}

func countFilesRecursive(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	return count, err
}

func executeTrashBackupDelete(req trashRequest, recycleFn func(string) error) (string, string, error) {
	mount, fullPath, remoteTarget, err := resolveMountForLocalPath(req.ConfigPath, req.TargetPath)
	if err != nil {
		return fullPath, remoteTarget, err
	}
	if len(fullPath) < 4 {
		return fullPath, remoteTarget, fmt.Errorf("không thể xoá gốc ổ đĩa: %s", fullPath)
	}
	fi, err := os.Stat(fullPath)
	if err != nil {
		return fullPath, remoteTarget, err
	}

	baseDir := filepath.Dir(req.ConfigPath)
	if baseDir == "" || baseDir == "." {
		if appData := os.Getenv("LocalAppData"); appData != "" {
			baseDir = filepath.Join(appData, "rclone-winmgr")
		} else {
			baseDir = os.TempDir()
		}
	}
	stageRoot := filepath.Join(baseDir, "trash-stage")
	logDir := filepath.Join(baseDir, "logs")
	_ = os.MkdirAll(stageRoot, 0755)
	_ = os.MkdirAll(logDir, 0755)

	stamp := time.Now().Format("20060102_150405.000")
	inBin := false

	if !fi.IsDir() {
		f, openErr := os.Open(fullPath)
		if openErr != nil {
			return fullPath, remoteTarget, openErr
		}
		_, readErr := io.Copy(io.Discard, f)
		_ = f.Close()
		if readErr != nil {
			return fullPath, remoteTarget, fmt.Errorf("không đọc được tệp từ mount: %w", readErr)
		}

		if mount != nil && mount.RecycleBin {
			if err := os.Remove(fullPath); err != nil {
				return fullPath, remoteTarget, err
			}
			inBin = true
		} else {
			stageDir := filepath.Join(stageRoot, stamp)
			if err := os.MkdirAll(stageDir, 0700); err != nil {
				return fullPath, remoteTarget, err
			}
			stagedFile := filepath.Join(stageDir, filepath.Base(fullPath))
			if err := copyFileExact(fullPath, stagedFile); err != nil {
				return fullPath, remoteTarget, err
			}
			if err := recycleFn(stagedFile); err != nil {
				return fullPath, remoteTarget, err
			}
			_ = os.Remove(stageDir)
			inBin = true
			if err := os.Remove(fullPath); err != nil {
				return fullPath, remoteTarget, err
			}
		}
	} else {
		srcCount, err := countFilesRecursive(fullPath)
		if err != nil {
			return fullPath, remoteTarget, err
		}
		stageDir := filepath.Join(stageRoot, stamp)
		stagedFolder := filepath.Join(stageDir, filepath.Base(fullPath))
		copiedCount, err := copyDirRecursive(fullPath, stagedFolder)
		if err != nil {
			return fullPath, remoteTarget, err
		}
		if copiedCount != srcCount {
			return fullPath, remoteTarget, fmt.Errorf("backup thư mục chưa đủ tệp (%d/%d). KHÔNG xoá", copiedCount, srcCount)
		}
		if err := recycleFn(stagedFolder); err != nil {
			return fullPath, remoteTarget, err
		}
		_ = os.Remove(stageDir)
		inBin = true
		if err := os.RemoveAll(fullPath); err != nil {
			return fullPath, remoteTarget, err
		}
	}

	logLine := fmt.Sprintf("%s inBin=%t path=%s remote=%s\r\n", time.Now().Format(time.RFC3339), inBin, fullPath, remoteTarget)
	if lf, err := os.OpenFile(filepath.Join(logDir, "trash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		_, _ = lf.WriteString(logLine)
		_ = lf.Close()
	}
	return fullPath, remoteTarget, nil
}

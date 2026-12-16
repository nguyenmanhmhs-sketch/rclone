package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// MegaConnectRequest describes user-supplied credentials to add and mount a MEGA.nz drive.
type MegaConnectRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	TwoFA       string `json:"twoFa,omitempty"`
	Subpath     string `json:"subpath,omitempty"`
	Label       string `json:"label,omitempty"`
	DriveLetter string `json:"driveLetter,omitempty"`
	UseHTTPS    *bool  `json:"useHttps,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
}

// MegaFolderItem describes one subfolder on a MEGA remote with optional active mount annotation.
type MegaFolderItem struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	MountedDrive string `json:"mountedDrive,omitempty"`
	MountID      string `json:"mountId,omitempty"`
}

// AttachMegaSubpathRequest attaches a subfolder of an existing MEGA remote as its own local drive.
type AttachMegaSubpathRequest struct {
	Remote      string `json:"remote"`
	Subpath     string `json:"subpath"`
	Label       string `json:"label,omitempty"`
	DriveLetter string `json:"driveLetter,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
}

func sanitizeMegaSubpath(raw string) (string, error) {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	s = strings.Trim(s, "/")
	if s == "" {
		return "", nil
	}
	parts := strings.Split(s, "/")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", errors.New("đường dẫn thư mục không hợp lệ")
		}
		cleaned = append(cleaned, p)
	}
	return strings.Join(cleaned, "/"), nil
}

func splitRemoteSectionAndSubpath(remote string) (string, string) {
	trimmed := strings.TrimSpace(remote)
	idx := strings.IndexByte(trimmed, ':')
	if idx < 0 {
		return trimmed, ""
	}
	sec := strings.TrimSpace(trimmed[:idx])
	sub := strings.Trim(strings.ReplaceAll(strings.TrimSpace(trimmed[idx+1:]), "\\", "/"), "/")
	return sec, sub
}

func buildMegaMountConfig(baseDir, mountID, label, remoteRef, driveLetter, email, rcAddr string, autoStart bool) MountConfig {
	return MountConfig{
		ID:                 mountID,
		Label:              label,
		Remote:             remoteRef,
		DriveLetter:        driveLetter,
		AccountEmail:       email,
		WebURL:             "https://mega.nz/fm",
		Provider:           "mega",
		Enabled:            autoStart,
		RCAddr:             rcAddr,
		CacheDir:           filepath.Join(baseDir, "cache", mountID),
		LogFile:            filepath.Join(baseDir, "logs", mountID+".log"),
		LogLevel:           "NOTICE",
		LogMaxSize:         "10M",
		LogMaxBackups:      3,
		LogUTF8BOM:         true,
		CacheMode:          "full",
		CacheMaxSize:       "20G",
		CacheMaxAge:        "72h",
		CachePollInterval:  "1m",
		WriteBack:          "5s",
		WriteBackMaxTries:  10,
		RecycleBin:         true,
		NoVersions:         false,
		HardDelete:         false,
		Delta:              false,
		IgnoreSize:         false,
		IgnoreChecksum:     false,
		Transfers:          4,
		Checkers:           8,
		TPSLimit:           10,
		TPSLimitBurst:      20,
		ConTimeout:         "30s",
		Timeout:            "5m",
		DirCacheTime:       "30s",
		PollInterval:       "10s",
		AttrTimeout:        "1s",
		ReadChunkSize:      "32M",
		ReadChunkSizeLimit: "1G",
		LowLevelRetries:    20,
		RetriesSleep:       "30s",
	}
}

func quotaFromAbout(about *AboutResponse) *DriveQuota {
	if about == nil {
		return nil
	}
	var total, used, remaining int64
	if about.Total != nil {
		total = *about.Total
	}
	if about.Used != nil {
		used = *about.Used
	}
	if about.Free != nil {
		remaining = *about.Free
	} else if total > used {
		remaining = total - used
	}
	if total <= 0 && used <= 0 && remaining <= 0 {
		return nil
	}
	pct := 0
	if total > 0 {
		pct = int((used * 100) / total)
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
	}
	state := "normal"
	if pct >= 90 {
		state = "critical"
	} else if pct >= 80 {
		state = "nearing"
	}
	return &DriveQuota{
		Used:      used,
		Total:     total,
		Remaining: remaining,
		Percent:   pct,
		State:     state,
	}
}

func friendlyMegaError(err error) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "emfa") ||
		strings.Contains(lower, "mfa") ||
		strings.Contains(lower, "2fa") ||
		strings.Contains(lower, "two-factor") ||
		strings.Contains(lower, "otp"):
		return errors.New("tài khoản MEGA đã bật xác thực 2 bước (2FA). Vui lòng nhập mã 6 số hiện tại rồi thử lại")
	case strings.Contains(lower, "eblocked") || strings.Contains(lower, "blocked"):
		return errors.New("tài khoản MEGA đang tạm khóa đăng nhập; hãy mở mega.nz để xác minh rồi thử lại")
	case strings.Contains(lower, "enoent") ||
		strings.Contains(lower, "eaccess") ||
		strings.Contains(lower, "bad") ||
		strings.Contains(lower, "invalid") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "auth"):
		return errors.New("sai email hoặc mật khẩu MEGA (hoặc thiếu mã 2FA). Vui lòng kiểm tra lại")
	case strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "connection") ||
		strings.Contains(lower, "dial") ||
		strings.Contains(lower, "tls"):
		return errors.New("không kết nối được máy chủ MEGA; hãy kiểm tra Internet hoặc thử bật/tắt tùy chọn HTTPS")
	default:
		return fmt.Errorf("không thể kết nối MEGA: %w", err)
	}
}

func (m *Manager) probeMegaAbout(ctx context.Context, remote string) (*AboutResponse, error) {
	pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	args := []string{"about", remote, "--json", "--config", m.store.ResolvePath()}
	cmd := exec.CommandContext(pCtx, m.rclonePath, args...)
	hideConsoleWindow(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, errors.New(msg)
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, nil
	}
	var about AboutResponse
	if err := json.Unmarshal(raw, &about); err != nil {
		return nil, fmt.Errorf("không đọc được dung lượng MEGA: %w", err)
	}
	return &about, nil
}

// ConnectMegaMount validates MEGA credentials, provisions a remote in rclone.conf, creates mounts.json entry, and mounts it.
func (m *Manager) ConnectMegaMount(ctx context.Context, req MegaConnectRequest) (*MountRuntime, error) {
	email := strings.TrimSpace(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		return nil, errors.New("vui lòng nhập địa chỉ email tài khoản MEGA hợp lệ")
	}
	if req.Password == "" {
		return nil, errors.New("vui lòng nhập mật khẩu tài khoản MEGA")
	}

	subpath, err := sanitizeMegaSubpath(req.Subpath)
	if err != nil {
		return nil, err
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		if subpath != "" {
			label = "MEGA — " + filepath.Base(subpath)
		} else {
			label = "MEGA (" + email + ")"
		}
	}

	dl, mountID, rcAddr, cfg, err := m.resolveNewMountSlot(label, req.DriveLetter)
	if err != nil {
		return nil, err
	}

	usedRemotes := make(map[string]bool)
	if odRemotes, listErr := m.store.ListOneDriveRemotes(); listErr == nil {
		for _, r := range odRemotes {
			usedRemotes[strings.ToLower(r.Name)] = true
		}
	}
	if megaRemotes, listErr := m.store.ListMegaRemotes(); listErr == nil {
		for _, r := range megaRemotes {
			usedRemotes[strings.ToLower(r.Name)] = true
		}
	}
	for _, mc := range cfg.Mounts {
		usedRemotes[strings.ToLower(NormalizeRemoteSection(mc.Remote))] = true
	}

	localPart := strings.Split(email, "@")[0]
	remSlug := makeUniqueSlug("mega_"+strings.TrimSuffix(mountID, "_")+"_"+localPart, usedRemotes, "mega_"+mountID)
	for n := 2; usedRemotes[strings.ToLower(remSlug)] || m.store.HasRemote(remSlug); n++ {
		remSlug = fmt.Sprintf("mega_%s_%d", mountID, n)
	}

	useHTTPS := false
	if req.UseHTTPS != nil {
		useHTTPS = *req.UseHTTPS
	}

	remoteCfg := RcloneMegaRemote{
		Name:       remSlug,
		User:       email,
		PassPlain:  req.Password,
		TwoFA:      strings.TrimSpace(req.TwoFA),
		UseHTTPS:   useHTTPS,
		HardDelete: false,
	}
	if err := m.store.UpsertMegaRemote(remoteCfg); err != nil {
		return nil, fmt.Errorf("không lưu được tài khoản MEGA vào rclone.conf: %w", err)
	}

	probe := m.megaProbeFn
	if probe == nil {
		probe = m.probeMegaAbout
	}
	about, err := probe(ctx, remSlug+":")
	if err != nil {
		_ = m.store.DeleteRemote(remSlug)
		return nil, friendlyMegaError(err)
	}
	_ = m.store.ClearMegaTwoFA(remSlug)

	autoStart := true
	if req.Enabled != nil {
		autoStart = *req.Enabled
	}

	baseDir := filepath.Dir(m.configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}

	remoteRef := remSlug + ":"
	if subpath != "" {
		remoteRef += subpath
	}
	newMC := buildMegaMountConfig(baseDir, mountID, label, remoteRef, dl, email, rcAddr, autoStart)

	cfg.Mounts = append(cfg.Mounts, newMC)
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		_ = m.store.DeleteRemote(remSlug)
		return nil, err
	}

	if q := quotaFromAbout(about); q != nil {
		m.mu.Lock()
		if cur := m.mounts[mountID]; cur != nil {
			qCopy := *q
			cur.Quota = &qCopy
		}
		m.mu.Unlock()
	}

	if autoStart {
		if err := m.StartMount(ctx, mountID); err != nil {
			return nil, err
		}
	}

	m.BumpSeq()
	_, runtimes, _ := m.Snapshot()
	return findMountRuntime(runtimes, mountID)
}

// ReconnectMegaMount updates credentials for an existing MEGA mount, re-verifies login, and restarts it cleanly.
func (m *Manager) ReconnectMegaMount(ctx context.Context, mountID string, req MegaConnectRequest) (*MountRuntime, error) {
	m.mu.RLock()
	rt, ok := m.mounts[mountID]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("không tìm thấy ổ đĩa %q", mountID)
	}
	if !strings.EqualFold(rt.Config.Provider, "mega") {
		m.mu.RUnlock()
		return nil, errors.New("ổ đĩa này không phải ổ MEGA.nz")
	}
	remName := NormalizeRemoteSection(rt.Config.Remote)
	oldEmail := strings.TrimSpace(rt.Config.AccountEmail)
	m.mu.RUnlock()

	var oldRemote *RcloneMegaRemote
	if list, err := m.store.ListMegaRemotes(); err == nil {
		for i := range list {
			if strings.EqualFold(list[i].Name, remName) {
				cp := list[i]
				oldRemote = &cp
				break
			}
		}
	}

	email := strings.TrimSpace(req.Email)
	if email == "" {
		email = oldEmail
	}
	if email == "" && oldRemote != nil {
		email = oldRemote.User
	}
	if email == "" || !strings.Contains(email, "@") {
		return nil, errors.New("vui lòng nhập địa chỉ email tài khoản MEGA hợp lệ")
	}
	if req.Password == "" {
		return nil, errors.New("vui lòng nhập mật khẩu mới của tài khoản MEGA")
	}

	useHTTPS := false
	if req.UseHTTPS != nil {
		useHTTPS = *req.UseHTTPS
	} else if oldRemote != nil {
		useHTTPS = oldRemote.UseHTTPS
	}

	newRemote := RcloneMegaRemote{
		Name:         remName,
		User:         email,
		PassPlain:    req.Password,
		TwoFA:        strings.TrimSpace(req.TwoFA),
		UseHTTPS:     useHTTPS,
		HardDelete:   false,
		ClearSession: true,
	}
	if err := m.store.UpsertMegaRemote(newRemote); err != nil {
		return nil, fmt.Errorf("không lưu được thông tin đăng nhập MEGA: %w", err)
	}

	probe := m.megaProbeFn
	if probe == nil {
		probe = m.probeMegaAbout
	}
	about, err := probe(ctx, remName+":")
	if err != nil {
		if oldRemote != nil {
			_ = m.store.UpsertMegaRemote(*oldRemote)
		}
		return nil, friendlyMegaError(err)
	}
	_ = m.store.ClearMegaTwoFA(remName)

	if email != oldEmail || strings.TrimSpace(req.Label) != "" {
		_, _ = m.mutateMountConfig(func(cfg *Config) (bool, error) {
			for i := range cfg.Mounts {
				if cfg.Mounts[i].ID == mountID {
					cfg.Mounts[i].AccountEmail = email
					if strings.TrimSpace(req.Label) != "" {
						cfg.Mounts[i].Label = strings.TrimSpace(req.Label)
					}
					return true, nil
				}
			}
			return false, nil
		})
	}

	if q := quotaFromAbout(about); q != nil {
		m.mu.Lock()
		if cur := m.mounts[mountID]; cur != nil {
			qCopy := *q
			cur.Quota = &qCopy
		}
		m.mu.Unlock()
	}

	cfg, _, _ := m.Snapshot()
	for _, mc := range cfg.Mounts {
		if strings.EqualFold(NormalizeRemoteSection(mc.Remote), remName) {
			_ = m.StopMount(ctx, mc.ID, true)
			if err := m.StartMount(ctx, mc.ID); err != nil && mc.ID == mountID {
				return nil, err
			}
		}
	}
	m.BumpSeq()
	_, runtimes, _ := m.Snapshot()
	return findMountRuntime(runtimes, mountID)
}

func (m *Manager) listMegaDirsViaCLI(ctx context.Context, remoteSection, parentPath string) ([]RemoteDirItem, error) {
	lCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	target := remoteSection + ":"
	if parentPath != "" {
		target += parentPath
	}
	args := []string{"lsjson", target, "--dirs-only", "--config", m.store.ResolvePath()}
	cmd := exec.CommandContext(lCtx, m.rclonePath, args...)
	hideConsoleWindow(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, friendlyMegaError(errors.New(msg))
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, nil
	}
	var items []RemoteDirItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("không đọc được danh sách thư mục MEGA: %w", err)
	}
	return items, nil
}

// ListMegaFolders returns immediate subfolders on a configured MEGA remote with current mount annotations.
func (m *Manager) ListMegaFolders(ctx context.Context, remoteOrID, parentPath string) ([]MegaFolderItem, error) {
	remSection := NormalizeRemoteSection(remoteOrID)
	if remSection == "" {
		return nil, errors.New("thiếu tên remote MEGA")
	}
	cleanParent, err := sanitizeMegaSubpath(parentPath)
	if err != nil {
		return nil, err
	}

	// Prefer reading an already-healthy mounted drive (instant VFS cache, <10ms, zero extra login).
	var activeRC *RCClient
	var rcSubpath string
	var mountedDrive string
	var hasMountedProc bool
	m.mu.RLock()
	for _, id := range m.order {
		rt := m.mounts[id]
		if rt == nil || rt.State != StateHealthy || rt.rc == nil {
			continue
		}
		sec, sub := splitRemoteSectionAndSubpath(rt.Config.Remote)
		if strings.EqualFold(sec, remSection) {
			// Only use RC/mounted path if the requested parentPath is at or beneath the mount's root subpath.
			if sub == "" || cleanParent == sub || strings.HasPrefix(cleanParent, sub+"/") {
				activeRC = rt.rc
				rcSubpath = sub
				mountedDrive = rt.Config.DriveLetter
				_, hasMountedProc = rt.proc.(*osMountProcess)
				break
			}
		}
	}
	m.mu.RUnlock()

	var rawDirs []RemoteDirItem
	if activeRC != nil && hasMountedProc && mountedDrive != "" {
		relToMount := cleanParent
		if rcSubpath != "" {
			relToMount = strings.TrimPrefix(strings.TrimPrefix(cleanParent, rcSubpath), "/")
		}
		driveRoot := mountedDrive
		if len(driveRoot) == 2 && driveRoot[1] == ':' {
			driveRoot += string(filepath.Separator)
		}
		localDir := filepath.Join(driveRoot, filepath.FromSlash(relToMount))
		if entries, err := os.ReadDir(localDir); err == nil {
			dirs := make([]RemoteDirItem, 0, len(entries))
			for _, ent := range entries {
				if !ent.IsDir() || ent.Name() == ".rclone-health" {
					continue
				}
				dirs = append(dirs, RemoteDirItem{
					Name:  ent.Name(),
					IsDir: true,
				})
			}
			rawDirs = dirs
		}
	}
	if rawDirs == nil && activeRC != nil {
		relToMount := cleanParent
		if rcSubpath != "" {
			relToMount = strings.TrimPrefix(strings.TrimPrefix(cleanParent, rcSubpath), "/")
		}
		rCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		items, rcErr := activeRC.OperationsList(rCtx, remSection+":", relToMount, true)
		cancel()
		if rcErr == nil {
			rawDirs = items
		}
	}
	if rawDirs == nil {
		cliDirs, cliErr := m.listMegaDirsViaCLI(ctx, remSection, cleanParent)
		if cliErr != nil {
			return nil, cliErr
		}
		rawDirs = cliDirs
	}

	cfg, _, _ := m.Snapshot()
	mountedBySubpath := make(map[string]MountConfig)
	for _, mc := range cfg.Mounts {
		sec, sub := splitRemoteSectionAndSubpath(mc.Remote)
		if strings.EqualFold(sec, remSection) {
			mountedBySubpath[sub] = mc
		}
	}

	out := make([]MegaFolderItem, 0, len(rawDirs))
	for _, it := range rawDirs {
		if !it.IsDir {
			continue
		}
		name := strings.TrimSpace(it.Name)
		if name == "" {
			continue
		}
		fullPath := name
		if cleanParent != "" {
			fullPath = cleanParent + "/" + name
		}
		entry := MegaFolderItem{
			Name: name,
			Path: fullPath,
		}
		if mc, ok := mountedBySubpath[fullPath]; ok {
			entry.MountedDrive = mc.DriveLetter
			entry.MountID = mc.ID
		}
		out = append(out, entry)
	}
	return out, nil
}

// AttachMegaSubpath mounts a subfolder of an existing MEGA remote as a dedicated local drive.
func (m *Manager) AttachMegaSubpath(ctx context.Context, req AttachMegaSubpathRequest) (*MountRuntime, error) {
	remSection := NormalizeRemoteSection(req.Remote)
	if remSection == "" {
		return nil, errors.New("vui lòng chọn tài khoản MEGA")
	}
	subpath, err := sanitizeMegaSubpath(req.Subpath)
	if err != nil {
		return nil, err
	}

	var targetRemote *RcloneMegaRemote
	megas, err := m.store.ListMegaRemotes()
	if err != nil {
		return nil, err
	}
	for i := range megas {
		if strings.EqualFold(megas[i].Name, remSection) {
			cp := megas[i]
			targetRemote = &cp
			break
		}
	}
	if targetRemote == nil {
		return nil, fmt.Errorf("không tìm thấy cấu hình MEGA %q", remSection)
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		if subpath != "" {
			label = "MEGA — " + filepath.Base(subpath)
		} else {
			label = "MEGA (" + targetRemote.User + ")"
		}
	}

	dl, mountID, rcAddr, cfg, err := m.resolveNewMountSlot(label, req.DriveLetter)
	if err != nil {
		return nil, err
	}

	autoStart := true
	if req.Enabled != nil {
		autoStart = *req.Enabled
	}
	baseDir := filepath.Dir(m.configPath)
	if baseDir == "" || baseDir == "." {
		baseDir = os.TempDir()
	}

	remoteRef := targetRemote.Name + ":"
	if subpath != "" {
		remoteRef += subpath
	}
	for _, existing := range cfg.Mounts {
		if strings.EqualFold(strings.TrimSpace(existing.Remote), remoteRef) {
			return nil, fmt.Errorf("thư mục này đã được gắn ở ổ %s", existing.DriveLetter)
		}
	}
	newMC := buildMegaMountConfig(baseDir, mountID, label, remoteRef, dl, targetRemote.User, rcAddr, autoStart)

	cfg.Mounts = append(cfg.Mounts, newMC)
	if _, err := m.UpdateConfig(cfg.Version, &cfg); err != nil {
		return nil, err
	}
	if autoStart {
		if err := m.StartMount(ctx, mountID); err != nil {
			return nil, err
		}
	}

	m.BumpSeq()
	_, runtimes, _ := m.Snapshot()
	return findMountRuntime(runtimes, mountID)
}

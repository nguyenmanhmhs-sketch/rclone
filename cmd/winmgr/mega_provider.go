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
	Label       string `json:"label,omitempty"`
	DriveLetter string `json:"driveLetter,omitempty"`
	UseHTTPS    *bool  `json:"useHttps,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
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

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = "MEGA (" + email + ")"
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

	newMC := MountConfig{
		ID:                 mountID,
		Label:              label,
		Remote:             remSlug + ":",
		DriveLetter:        dl,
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

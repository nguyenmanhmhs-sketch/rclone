// Package winmgr implements the single-instance Windows control plane and local UI for rclone mounts.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	driveLetterRe = regexp.MustCompile(`^[A-Za-z]:$`)
	mountIDRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	sizeSuffixRe  = regexp.MustCompile(`^[0-9]+([KMGTPEkmgtpe]i?|[bB])?$`)
	durationRe    = regexp.MustCompile(`^[0-9]+(ms|s|m|h|d|w)$`)
)

// Config holds the declarative manager and mount configuration stored in mounts.json.
type Config struct {
	Version int           `json:"version"`
	Manager ManagerConfig `json:"manager"`
	Mounts  []MountConfig `json:"mounts"`
}

// ManagerConfig configures the control plane HTTP server, health checks, notifications, and shutdown behavior.
type ManagerConfig struct {
	ListenAddr        string `json:"listen_addr"`
	SessionTTL        string `json:"session_ttl"`
	PairingTTL        string `json:"pairing_ttl"`
	MaxLogLines       int    `json:"max_log_lines"`
	HealthInterval    string `json:"health_interval"`
	ShutdownTimeout   string `json:"shutdown_timeout"`
	RCHtpasswdPath    string `json:"rc_htpasswd_path"`
	TrayNotifications string `json:"tray_notifications,omitempty"`
}

// TrayNotificationMode returns the effective tray balloon policy ("critical", "all", or "off").
func (mc ManagerConfig) TrayNotificationMode() string {
	switch strings.ToLower(strings.TrimSpace(mc.TrayNotifications)) {
	case "off", "none":
		return "off"
	case "all":
		return "all"
	default:
		return "critical"
	}
}

// MountConfig defines one managed rclone mount instance without storing any secrets.
type MountConfig struct {
	ID                 string `json:"id"`
	Label              string `json:"label"`
	Remote             string `json:"remote"`
	DriveLetter        string `json:"drive_letter"`
	AccountEmail       string `json:"account_email,omitempty"`
	AccountID          string `json:"account_id,omitempty"`
	DriveID            string `json:"drive_id,omitempty"`
	RootFolderID       string `json:"root_folder_id,omitempty"`
	WebURL             string `json:"web_url,omitempty"`
	Provider           string `json:"provider,omitempty"`
	ConfigPath         string `json:"config_path,omitempty"`
	ReadOnly           bool   `json:"read_only,omitempty"`
	Enabled            bool   `json:"enabled"`
	Hidden             bool   `json:"hidden,omitempty"`
	RCAddr             string `json:"rc_addr"`
	CacheDir           string `json:"cache_dir"`
	LogFile            string `json:"log_file"`
	LogLevel           string `json:"log_level"`
	LogMaxSize         string `json:"log_max_size"`
	LogMaxBackups      int    `json:"log_max_backups"`
	LogUTF8BOM         bool   `json:"log_utf8_bom"`
	CacheMode          string `json:"cache_mode"`
	CacheMaxSize       string `json:"cache_max_size"`
	CacheMaxAge        string `json:"cache_max_age"`
	CachePollInterval  string `json:"cache_poll_interval"`
	WriteBack          string `json:"write_back"`
	WriteBackMaxTries  int    `json:"write_back_max_tries"`
	RecycleBin         bool   `json:"recycle_bin"`
	NoVersions         bool   `json:"no_versions"`
	HardDelete         bool   `json:"hard_delete"`
	Delta              bool   `json:"delta"`
	IgnoreSize         bool   `json:"ignore_size"`
	IgnoreChecksum     bool   `json:"ignore_checksum"`
	Transfers          int    `json:"transfers"`
	Checkers           int    `json:"checkers"`
	TPSLimit           int    `json:"tpslimit"`
	TPSLimitBurst      int    `json:"tpslimit_burst"`
	ConTimeout         string `json:"contimeout"`
	Timeout            string `json:"timeout"`
	DirCacheTime       string `json:"dir_cache_time"`
	PollInterval       string `json:"poll_interval"`
	AttrTimeout        string `json:"attr_timeout"`
	ReadChunkSize      string `json:"read_chunk_size"`
	ReadChunkSizeLimit string `json:"read_chunk_size_limit"`
	LowLevelRetries    int    `json:"low_level_retries"`
	RetriesSleep       string `json:"retries_sleep"`
}

// Validate checks that the configuration is safe, loopback-bound, and secret-free.
func (c *Config) Validate() error {
	if c == nil {
		return errors.New("config is nil")
	}
	if err := validateLoopbackAddr(c.Manager.ListenAddr); err != nil {
		return fmt.Errorf("manager.listen_addr: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(c.Manager.TrayNotifications)) {
	case "", "critical", "all", "off":
	default:
		return fmt.Errorf("manager.tray_notifications: unsupported mode %q", c.Manager.TrayNotifications)
	}
	seenIDs := make(map[string]bool)
	seenDrives := make(map[string]bool)
	seenRC := make(map[string]bool)
	seenCaches := make(map[string]bool)

	for i := range c.Mounts {
		m := &c.Mounts[i]
		if !mountIDRe.MatchString(m.ID) {
			return fmt.Errorf("mount[%d]: invalid id %q", i, m.ID)
		}
		if seenIDs[m.ID] {
			return fmt.Errorf("duplicate mount id %q", m.ID)
		}
		seenIDs[m.ID] = true

		if strings.TrimSpace(m.Remote) == "" || !strings.Contains(m.Remote, ":") {
			return fmt.Errorf("mount %q: remote %q must contain ':'", m.ID, m.Remote)
		}
		if strings.ContainsAny(m.Remote, "\r\n\x00") {
			return fmt.Errorf("mount %q: invalid characters in remote", m.ID)
		}
		if strings.ContainsAny(m.Label, "\r\n\x00") {
			return fmt.Errorf("mount %q: invalid characters in label", m.ID)
		}

		normTarget, ok := validateMountTargetOS(m.DriveLetter)
		if !ok {
			return fmt.Errorf("mount %q: invalid drive_letter %q", m.ID, m.DriveLetter)
		}
		targetKey := strings.ToLower(normTarget)
		if seenDrives[targetKey] {
			return fmt.Errorf("duplicate drive_letter %q", normTarget)
		}
		seenDrives[targetKey] = true
		m.DriveLetter = normTarget

		if err := validateLoopbackAddr(m.RCAddr); err != nil {
			return fmt.Errorf("mount %q rc_addr: %w", m.ID, err)
		}
		if m.RCAddr == c.Manager.ListenAddr {
			return fmt.Errorf("mount %q rc_addr collides with manager listen_addr", m.ID)
		}
		if seenRC[m.RCAddr] {
			return fmt.Errorf("duplicate rc_addr %q", m.RCAddr)
		}
		seenRC[m.RCAddr] = true

		if m.HardDelete {
			return fmt.Errorf("mount %q: hard_delete must remain false to preserve OneDrive recycle bin", m.ID)
		}
		if m.CacheDir != "" {
			cleanCache := strings.ToLower(filepath.Clean(m.CacheDir))
			if seenCaches[cleanCache] {
				return fmt.Errorf("mount %q: duplicate cache_dir %q", m.ID, m.CacheDir)
			}
			seenCaches[cleanCache] = true
		}
		if err := validateOptionalTokens(m); err != nil {
			return fmt.Errorf("mount %q: %w", m.ID, err)
		}
	}
	return nil
}

func validateOptionalTokens(m *MountConfig) error {
	for name, val := range map[string]string{
		"cache_max_size":        m.CacheMaxSize,
		"read_chunk_size":       m.ReadChunkSize,
		"read_chunk_size_limit": m.ReadChunkSizeLimit,
		"log_max_size":          m.LogMaxSize,
	} {
		if val != "" && !sizeSuffixRe.MatchString(val) {
			return fmt.Errorf("invalid %s %q", name, val)
		}
	}
	for name, val := range map[string]string{
		"cache_max_age":       m.CacheMaxAge,
		"cache_poll_interval": m.CachePollInterval,
		"write_back":          m.WriteBack,
		"contimeout":          m.ConTimeout,
		"timeout":             m.Timeout,
		"dir_cache_time":      m.DirCacheTime,
		"poll_interval":       m.PollInterval,
		"attr_timeout":        m.AttrTimeout,
		"retries_sleep":       m.RetriesSleep,
	} {
		if val != "" && !durationRe.MatchString(val) {
			return fmt.Errorf("invalid %s %q", name, val)
		}
	}
	if m.LogLevel != "" {
		switch strings.ToUpper(m.LogLevel) {
		case "EMERGENCY", "ALERT", "CRITICAL", "ERROR", "WARNING", "NOTICE", "INFO", "DEBUG", "OFF":
		default:
			return fmt.Errorf("invalid log_level %q", m.LogLevel)
		}
	}
	return nil
}

func validateLoopbackAddr(addr string) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host != "127.0.0.1" && host != "::1" {
		return fmt.Errorf("must bind to loopback 127.0.0.1 or ::1, got %q", host)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid port %q", portStr)
	}
	return nil
}

// LoadConfig reads, parses, and validates mounts.json.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// EnsureDefaultConfig loads mounts.json or creates a safe loopback-bound default file on first run.
func EnsureDefaultConfig(path string) (*Config, bool, error) {
	cfg, err := LoadConfig(path)
	if err == nil {
		return cfg, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0700); mkErr != nil {
			return nil, false, mkErr
		}
	}
	def := &Config{
		Manager: ManagerConfig{
			ListenAddr:      "127.0.0.1:5588",
			SessionTTL:      "8h",
			PairingTTL:      "30s",
			MaxLogLines:     500,
			HealthInterval:  "5m",
			ShutdownTimeout: "60s",
			RCHtpasswdPath:  filepath.Join(dir, "rc.htpasswd"),
		},
		Mounts: []MountConfig{},
	}
	if err := SaveConfigAtomic(path, 0, def); err != nil {
		return nil, false, err
	}
	return def, true, nil
}

// SaveConfigAtomic saves cfg using optimistic version checking and atomic rename.
func SaveConfigAtomic(path string, expectedVersion int, cfg *Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if existing, err := LoadConfig(path); err == nil {
		if existing.Version != expectedVersion {
			return fmt.Errorf("config version conflict: file has %d, expected %d", existing.Version, expectedVersion)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	cfg.Version = expectedVersion + 1

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "mounts-*.json.tmp")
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
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// BuildMountArgs constructs rclone mount CLI arguments without exposing secrets.
// supportedFlags may be nil for dry-run preview; when non-nil, custom patch flags are
// only emitted if confirmed present in the target rclone binary.
func isOneDriveProvider(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "" || p == "onedrive"
}

func isGoogleDriveProvider(provider string) bool {
	return strings.EqualFold(strings.TrimSpace(provider), "gdrive")
}

func sanitizeMountDisplayName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	repl := strings.NewReplacer(":", " ", "/", "-", "\\", "-", "\r", " ", "\n", " ", "\x00", "")
	s = repl.Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// BuildMountArgs constructs safe rclone mount CLI flags from validated MountConfig and ManagerConfig.
func BuildMountArgs(m MountConfig, mgr ManagerConfig, rcloneConfigPath string, supportedFlags map[string]bool) ([]string, error) {
	if m.HardDelete {
		return nil, fmt.Errorf("mount %q: hard_delete cannot be enabled", m.ID)
	}
	if strings.TrimSpace(mgr.RCHtpasswdPath) == "" {
		return nil, errors.New("manager.rc_htpasswd_path is required so RC never runs unauthenticated")
	}

	effectiveConfPath := strings.TrimSpace(m.ConfigPath)
	if effectiveConfPath == "" {
		effectiveConfPath = rcloneConfigPath
	}

	args := []string{
		"mount", m.Remote, m.DriveLetter,
		"--rc", "--rc-addr", m.RCAddr,
		"--rc-htpasswd", mgr.RCHtpasswdPath,
	}
	if effectiveConfPath != "" {
		args = append(args, "--config", effectiveConfPath)
	}

	cacheMode := m.CacheMode
	if cacheMode == "" {
		cacheMode = "full"
	}
	args = append(args, "--vfs-cache-mode", cacheMode)

	addOpt := func(flag, val string) {
		if val != "" {
			args = append(args, flag, val)
		}
	}
	addInt := func(flag string, val int) {
		if val > 0 {
			args = append(args, flag, strconv.Itoa(val))
		}
	}
	supports := func(flag string) bool {
		return supportedFlags == nil || supportedFlags[flag]
	}

	addOpt("--cache-dir", m.CacheDir)
	addOpt("--vfs-cache-max-size", m.CacheMaxSize)
	addOpt("--vfs-cache-max-age", m.CacheMaxAge)
	addOpt("--vfs-cache-poll-interval", m.CachePollInterval)
	addOpt("--vfs-write-back", m.WriteBack)
	if m.WriteBackMaxTries > 0 && supports("--vfs-write-back-max-tries") {
		addInt("--vfs-write-back-max-tries", m.WriteBackMaxTries)
	}
	if displayName := sanitizeMountDisplayName(m.Label); displayName != "" {
		if supports("--volname") {
			args = append(args, "--volname", displayName)
		}
		if supports("--devname") {
			args = append(args, "--devname", displayName)
		}
	}
	if isGoogleDriveProvider(m.Provider) {
		if !m.ReadOnly && supportedFlags != nil {
			for _, reqFlag := range []string{"--vfs-recycle-bin", "--vfs-conflict-strategy", "--drive-use-trash"} {
				if !supportedFlags[reqFlag] {
					return nil, fmt.Errorf("rclone binary thiếu cờ bảo vệ bắt buộc %s cho Google Drive chế độ ghi", reqFlag)
				}
			}
		}
		if !m.HardDelete {
			args = append(args, "--drive-use-trash=true")
		}
		if supports("--drive-skip-dangling-shortcuts") {
			args = append(args, "--drive-skip-dangling-shortcuts")
		}
		if m.ReadOnly {
			args = append(args, "--read-only")
		}
	} else if m.ReadOnly {
		args = append(args, "--read-only")
	}
	if m.RecycleBin && supports("--vfs-recycle-bin") {
		args = append(args, "--vfs-recycle-bin")
	}
	if supports("--vfs-conflict-strategy") {
		args = append(args, "--vfs-conflict-strategy", "conflict-copy")
	}
	if isOneDriveProvider(m.Provider) {
		if m.NoVersions {
			args = append(args, "--onedrive-no-versions")
		}
		if m.Delta {
			args = append(args, "--onedrive-delta")
		}
	}
	if m.IgnoreSize {
		args = append(args, "--ignore-size")
	}
	if m.IgnoreChecksum {
		args = append(args, "--ignore-checksum")
	}
	addInt("--transfers", m.Transfers)
	addInt("--checkers", m.Checkers)
	addInt("--tpslimit", m.TPSLimit)
	addInt("--tpslimit-burst", m.TPSLimitBurst)
	addOpt("--contimeout", m.ConTimeout)
	addOpt("--timeout", m.Timeout)
	addOpt("--dir-cache-time", m.DirCacheTime)
	addOpt("--poll-interval", m.PollInterval)
	addOpt("--attr-timeout", m.AttrTimeout)
	addOpt("--vfs-read-chunk-size", m.ReadChunkSize)
	addOpt("--vfs-read-chunk-size-limit", m.ReadChunkSizeLimit)
	addInt("--low-level-retries", m.LowLevelRetries)
	addOpt("--retries-sleep", m.RetriesSleep)
	addOpt("--log-file", m.LogFile)
	addOpt("--log-level", strings.ToUpper(m.LogLevel))
	addOpt("--log-file-max-size", m.LogMaxSize)
	addInt("--log-file-max-backups", m.LogMaxBackups)
	if m.LogUTF8BOM && supports("--log-file-utf8-bom") {
		args = append(args, "--log-file-utf8-bom")
	}
	return args, nil
}

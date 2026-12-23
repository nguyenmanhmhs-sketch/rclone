package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/unknwon/goconfig" //nolint:misspell
	"golang.org/x/oauth2"
)

// ErrEncryptedRcloneConf indicates that the target rclone.conf uses config encryption.
var ErrEncryptedRcloneConf = errors.New("tệp rclone.conf đang được mã hóa; chưa hỗ trợ chỉnh sửa tự động từ GUI")

// RcloneOneDriveRemote holds the backend parameters for one [section] of type=onedrive in rclone.conf.
type RcloneOneDriveRemote struct {
	Name          string `json:"name"`
	TokenJSON     string `json:"-"`
	DriveID       string `json:"-"`
	DriveType     string `json:"driveType,omitempty"`
	RootFolderID  string `json:"rootFolderId,omitempty"`
	Region        string `json:"region,omitempty"`
	ClientID      string `json:"clientId,omitempty"`
	ClientSecret  string `json:"-"`
	UsePKCE       bool   `json:"usePkce,omitempty"`
	MinimalScopes bool   `json:"minimalScopes,omitempty"`
	Tenant        string `json:"tenant,omitempty"`
	TenantURL     string `json:"tenantUrl,omitempty"`
	TenantAPIVer  string `json:"tenantApiVersion,omitempty"`
	AccessScopes  string `json:"accessScopes,omitempty"`
}

// RcloneMegaRemote holds the backend parameters for one [section] of type=mega in rclone.conf.
type RcloneMegaRemote struct {
	Name        string `json:"name"`
	User        string `json:"user"`
	PassPlain   string `json:"-"`
	PassObscure string `json:"-"`
	TwoFA       string `json:"-"`
	SessionID   string `json:"-"`
	MasterKey   string `json:"-"`
	UseHTTPS     bool   `json:"useHttps,omitempty"`
	HardDelete   bool   `json:"hardDelete,omitempty"`
	ClearSession bool   `json:"-"`
}

// RcloneGoogleDriveRemote holds backend parameters for one [section] of type=drive in an isolated Google rclone.conf.
type RcloneGoogleDriveRemote struct {
	Name         string `json:"name"`
	TokenJSON    string `json:"-"`
	Scope        string `json:"scope,omitempty"`
	TeamDrive    string `json:"teamDrive,omitempty"`
	RootFolderID string `json:"rootFolderId,omitempty"`
	ClientID     string `json:"clientId,omitempty"`
	ClientSecret string `json:"-"`
	UseTrash     bool   `json:"useTrash"`
}

// NormalizeRemoteSection trims trailing ':' from an rclone remote reference (e.g. "onedrive:" -> "onedrive").
func NormalizeRemoteSection(remote string) string {
	trimmed := strings.TrimSpace(remote)
	if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return strings.TrimSpace(trimmed)
}

// ParseOAuth2Token decodes an rclone JSON token string into oauth2.Token without mutating secrets.
func ParseOAuth2Token(tokenJSON string) (*oauth2.Token, error) {
	trimmed := strings.TrimSpace(tokenJSON)
	if trimmed == "" {
		return nil, errors.New("empty token")
	}
	var tok oauth2.Token
	if err := json.Unmarshal([]byte(trimmed), &tok); err != nil {
		return nil, err
	}
	if tok.AccessToken == "" && tok.RefreshToken == "" {
		return nil, errors.New("token contains neither access_token nor refresh_token")
	}
	return &tok, nil
}

// EncodeOAuth2Token serializes an oauth2.Token into the JSON blob format expected by rclone.conf.
func EncodeOAuth2Token(tok *oauth2.Token) (string, error) {
	if tok == nil {
		return "", errors.New("nil token")
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// RcloneConfStore reads and atomically updates rclone.conf INI sections without passing secrets on CLI.
type RcloneConfStore struct {
	mu           sync.Mutex
	explicitPath string
	rclonePath   string
}

// NewRcloneConfStore constructs a store targeting explicitPath (or RCLONE_CONFIG / portable / OS UserConfigDir fallback).
func NewRcloneConfStore(explicitPath, rclonePath string) *RcloneConfStore {
	return &RcloneConfStore{
		explicitPath: strings.TrimSpace(explicitPath),
		rclonePath:   strings.TrimSpace(rclonePath),
	}
}

// ResolvePath returns the effective rclone.conf path following rclone's resolution rules.
func (s *RcloneConfStore) ResolvePath() string {
	if s.explicitPath != "" {
		return s.explicitPath
	}
	if envPath := strings.TrimSpace(os.Getenv("RCLONE_CONFIG")); envPath != "" {
		return envPath
	}
	if s.rclonePath != "" && strings.ContainsAny(s.rclonePath, `/\`) {
		portable := filepath.Join(filepath.Dir(s.rclonePath), "rclone.conf")
		if st, err := os.Stat(portable); err == nil && !st.IsDir() {
			return portable
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "rclone", "rclone.conf")
	}
	return filepath.Join(".", "rclone.conf")
}

func (s *RcloneConfStore) loadLocked() (string, *goconfig.ConfigFile, bool, error) {
	path := s.ResolvePath()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) || strings.EqualFold(path, "/notfound") {
			gc, loadErr := goconfig.LoadFromReader(bytes.NewReader(nil))
			return path, gc, false, loadErr
		}
		return path, nil, false, err
	}
	if bytes.Contains(raw, []byte("RCLONE_ENCRYPT_V0:")) {
		return path, nil, true, ErrEncryptedRcloneConf
	}
	gc, err := goconfig.LoadFromReader(bytes.NewReader(raw))
	if err != nil {
		return path, nil, true, fmt.Errorf("parse rclone.conf: %w", err)
	}
	return path, gc, true, nil
}

func saveGoconfigAtomic(path string, gc *goconfig.ConfigFile) error {
	if path == "" || strings.EqualFold(path, "/notfound") || strings.EqualFold(path, "NUL") {
		return fmt.Errorf("cannot save rclone.conf to %q", path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create rclone config dir: %w", err)
	}
	var buf bytes.Buffer
	if err := goconfig.SaveConfigData(gc, &buf); err != nil {
		return fmt.Errorf("serialize rclone.conf: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "rclone.conf.*.tmp")
	if err != nil {
		return fmt.Errorf("create temp rclone.conf: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	_ = tmp.Sync()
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

func readRemoteFromSection(gc *goconfig.ConfigFile, section string) RcloneOneDriveRemote {
	get := func(key string) string {
		v, _ := gc.GetValue(section, key)
		return strings.TrimSpace(v)
	}
	getBool := func(key string) bool {
		return strings.EqualFold(get(key), "true")
	}
	return RcloneOneDriveRemote{
		Name:          section,
		TokenJSON:     get("token"),
		DriveID:       get("drive_id"),
		DriveType:     get("drive_type"),
		RootFolderID:  get("root_folder_id"),
		Region:        get("region"),
		ClientID:      get("client_id"),
		ClientSecret:  get("client_secret"),
		UsePKCE:       getBool("use_pkce"),
		MinimalScopes: getBool("minimal_scopes"),
		Tenant:        get("tenant"),
		TenantURL:     get("tenant_url"),
		TenantAPIVer:  get("tenant_api_version"),
		AccessScopes:  get("access_scopes"),
	}
}

// ListOneDriveRemotes returns every type=onedrive section found in rclone.conf.
func (s *RcloneConfStore) ListOneDriveRemotes() ([]RcloneOneDriveRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if !exists || gc == nil {
		return nil, nil
	}

	sections := gc.GetSectionList()
	var out []RcloneOneDriveRemote
	for _, sec := range sections {
		if sec == goconfig.DEFAULT_SECTION {
			continue
		}
		typ, _ := gc.GetValue(sec, "type")
		if strings.EqualFold(strings.TrimSpace(typ), "onedrive") {
			out = append(out, readRemoteFromSection(gc, sec))
		}
	}
	return out, nil
}

// GetRemote returns a single type=onedrive remote section by name or remote: prefix.
func (s *RcloneConfStore) GetRemote(name string) (*RcloneOneDriveRemote, error) {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return nil, errors.New("remote name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if !exists || gc == nil {
		return nil, os.ErrNotExist
	}
	typ, err := gc.GetValue(target, "type")
	if err != nil {
		return nil, os.ErrNotExist
	}
	if !strings.EqualFold(strings.TrimSpace(typ), "onedrive") {
		return nil, fmt.Errorf("remote %q has type %q, expected onedrive", target, typ)
	}
	r := readRemoteFromSection(gc, target)
	return &r, nil
}

// HasRemote returns true if any section named remote exists in rclone.conf regardless of type.
func (s *RcloneConfStore) HasRemote(name string) bool {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil || !exists || gc == nil {
		return false
	}
	_, err = gc.GetSection(target)
	return err == nil
}

// UpsertOneDriveRemote writes or updates a type=onedrive section in rclone.conf atomically with 0600 permissions.
func (s *RcloneConfStore) UpsertOneDriveRemote(r RcloneOneDriveRemote) error {
	name := NormalizeRemoteSection(r.Name)
	if name == "" || strings.ContainsAny(name, "[]\r\n\x00") {
		return fmt.Errorf("invalid remote name %q", r.Name)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, _, err := s.loadLocked()
	if err != nil {
		return err
	}

	gc.SetValue(name, "type", "onedrive")
	setOpt := func(key, val string) {
		val = strings.TrimSpace(val)
		if val != "" {
			gc.SetValue(name, key, val)
		} else {
			gc.DeleteKey(name, key)
		}
	}
	setBool := func(key string, val bool) {
		if val {
			gc.SetValue(name, key, "true")
		} else {
			gc.DeleteKey(name, key)
		}
	}

	setOpt("region", r.Region)
	setOpt("client_id", r.ClientID)
	setOpt("client_secret", r.ClientSecret)
	setOpt("drive_id", r.DriveID)
	setOpt("drive_type", r.DriveType)
	setOpt("root_folder_id", r.RootFolderID)
	setOpt("token", r.TokenJSON)
	setBool("use_pkce", r.UsePKCE)
	setBool("minimal_scopes", r.MinimalScopes)
	setOpt("tenant", r.Tenant)
	setOpt("tenant_url", r.TenantURL)
	setOpt("tenant_api_version", r.TenantAPIVer)
	setOpt("access_scopes", r.AccessScopes)

	return saveGoconfigAtomic(path, gc)
}

// UpdateRemoteToken replaces only the token key inside an existing type=onedrive section.
func (s *RcloneConfStore) UpdateRemoteToken(name, tokenJSON string) error {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return errors.New("remote name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, exists, err := s.loadLocked()
	if err != nil {
		return err
	}
	if !exists {
		return os.ErrNotExist
	}
	typ, err := gc.GetValue(target, "type")
	if err != nil {
		return os.ErrNotExist
	}
	if !strings.EqualFold(strings.TrimSpace(typ), "onedrive") {
		return fmt.Errorf("remote %q has type %q, expected onedrive", target, typ)
	}
	gc.SetValue(target, "token", strings.TrimSpace(tokenJSON))
	return saveGoconfigAtomic(path, gc)
}

// DeleteRemote removes a section from rclone.conf atomically. Missing sections are treated as no-op.
func (s *RcloneConfStore) DeleteRemote(name string) error {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, exists, err := s.loadLocked()
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	if _, secErr := gc.GetSection(target); secErr != nil {
		return nil
	}
	gc.DeleteSection(target)
	return saveGoconfigAtomic(path, gc)
}

func readMegaRemoteFromSection(gc *goconfig.ConfigFile, section string) RcloneMegaRemote {
	get := func(key string) string {
		v, _ := gc.GetValue(section, key)
		return strings.TrimSpace(v)
	}
	getBool := func(key string) bool {
		return strings.EqualFold(get(key), "true")
	}
	return RcloneMegaRemote{
		Name:        section,
		User:        get("user"),
		PassObscure: get("pass"),
		TwoFA:       get("2fa"),
		SessionID:   get("session_id"),
		MasterKey:   get("master_key"),
		UseHTTPS:    getBool("use_https"),
		HardDelete:  getBool("hard_delete"),
	}
}

// ListMegaRemotes returns every type=mega section found in rclone.conf.
func (s *RcloneConfStore) ListMegaRemotes() ([]RcloneMegaRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if !exists || gc == nil {
		return nil, nil
	}

	var out []RcloneMegaRemote
	for _, sec := range gc.GetSectionList() {
		if sec == goconfig.DEFAULT_SECTION {
			continue
		}
		typ, _ := gc.GetValue(sec, "type")
		if strings.EqualFold(strings.TrimSpace(typ), "mega") {
			out = append(out, readMegaRemoteFromSection(gc, sec))
		}
	}
	return out, nil
}

// UpsertMegaRemote creates or updates a [section] of type=mega in rclone.conf atomically.
func (s *RcloneConfStore) UpsertMegaRemote(r RcloneMegaRemote) error {
	name := NormalizeRemoteSection(r.Name)
	if name == "" {
		return errors.New("tên remote không được để trống")
	}
	user := strings.TrimSpace(r.User)
	if user == "" {
		return errors.New("email tài khoản MEGA không được để trống")
	}
	passObscured := strings.TrimSpace(r.PassObscure)
	if passObscured == "" {
		if r.PassPlain == "" {
			return errors.New("mật khẩu MEGA không được để trống")
		}
		enc, err := obscure.Obscure(r.PassPlain)
		if err != nil {
			return fmt.Errorf("không mã hóa được mật khẩu MEGA: %w", err)
		}
		passObscured = enc
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, _, err := s.loadLocked()
	if err != nil {
		return err
	}

	gc.SetValue(name, "type", "mega")
	gc.SetValue(name, "user", user)
	gc.SetValue(name, "pass", passObscured)

	setOpt := func(key, val string) {
		val = strings.TrimSpace(val)
		if val != "" {
			gc.SetValue(name, key, val)
		} else {
			gc.DeleteKey(name, key)
		}
	}
	setBool := func(key string, val bool) {
		if val {
			gc.SetValue(name, key, "true")
		} else {
			gc.DeleteKey(name, key)
		}
	}

	setOpt("2fa", r.TwoFA)
	if r.ClearSession {
		gc.DeleteKey(name, "session_id")
		gc.DeleteKey(name, "master_key")
	}
	if strings.TrimSpace(r.SessionID) != "" {
		gc.SetValue(name, "session_id", strings.TrimSpace(r.SessionID))
	}
	if strings.TrimSpace(r.MasterKey) != "" {
		gc.SetValue(name, "master_key", strings.TrimSpace(r.MasterKey))
	}
	setBool("use_https", r.UseHTTPS)
	setBool("hard_delete", r.HardDelete)

	return saveGoconfigAtomic(path, gc)
}

// ClearMegaTwoFA deletes any one-time 2fa code from an existing type=mega section after login succeeds.
func (s *RcloneConfStore) ClearMegaTwoFA(name string) error {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return errors.New("remote name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, exists, err := s.loadLocked()
	if err != nil {
		return err
	}
	if !exists || gc == nil {
		return os.ErrNotExist
	}
	typ, err := gc.GetValue(target, "type")
	if err != nil {
		return os.ErrNotExist
	}
	if !strings.EqualFold(strings.TrimSpace(typ), "mega") {
		return nil
	}
	gc.DeleteKey(target, "2fa")
	return saveGoconfigAtomic(path, gc)
}

func readGoogleDriveRemoteFromSection(gc *goconfig.ConfigFile, section string) RcloneGoogleDriveRemote {
	get := func(key string) string {
		v, _ := gc.GetValue(section, key)
		return strings.TrimSpace(v)
	}
	useTrash := true
	if raw := get("use_trash"); raw != "" {
		useTrash = strings.EqualFold(raw, "true")
	}
	return RcloneGoogleDriveRemote{
		Name:         section,
		TokenJSON:    get("token"),
		Scope:        get("scope"),
		TeamDrive:    get("team_drive"),
		RootFolderID: get("root_folder_id"),
		ClientID:     get("client_id"),
		ClientSecret: get("client_secret"),
		UseTrash:     useTrash,
	}
}

func applyGoogleDriveRemoteToConfig(gc *goconfig.ConfigFile, r RcloneGoogleDriveRemote) error {
	name := NormalizeRemoteSection(r.Name)
	if name == "" {
		return errors.New("google drive remote name is empty")
	}
	setOrDel := func(k, v string) {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			gc.DeleteKey(name, k)
		} else {
			gc.SetValue(name, k, trimmed)
		}
	}
	gc.SetValue(name, "type", "drive")
	scope := strings.TrimSpace(r.Scope)
	if scope == "" {
		scope = "drive"
	}
	gc.SetValue(name, "scope", scope)
	gc.SetValue(name, "use_trash", fmt.Sprintf("%t", r.UseTrash))
	setOrDel("token", r.TokenJSON)
	setOrDel("client_id", r.ClientID)
	setOrDel("client_secret", r.ClientSecret)
	setOrDel("team_drive", r.TeamDrive)
	setOrDel("root_folder_id", r.RootFolderID)
	return nil
}

// ListGoogleDriveRemotes returns all [section] entries with type=drive from the store.
func (s *RcloneConfStore) ListGoogleDriveRemotes() ([]RcloneGoogleDriveRemote, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if !exists || gc == nil {
		return nil, nil
	}
	var out []RcloneGoogleDriveRemote
	for _, sec := range gc.GetSectionList() {
		if sec == goconfig.DEFAULT_SECTION {
			continue
		}
		typ, err := gc.GetValue(sec, "type")
		if err != nil || !strings.EqualFold(strings.TrimSpace(typ), "drive") {
			continue
		}
		out = append(out, readGoogleDriveRemoteFromSection(gc, sec))
	}
	return out, nil
}

// GetGoogleDriveRemote fetches a single [section] with type=drive from the store.
func (s *RcloneConfStore) GetGoogleDriveRemote(name string) (*RcloneGoogleDriveRemote, error) {
	target := NormalizeRemoteSection(name)
	if target == "" {
		return nil, errors.New("remote name is empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, gc, exists, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	if !exists || gc == nil {
		return nil, os.ErrNotExist
	}
	typ, err := gc.GetValue(target, "type")
	if err != nil || !strings.EqualFold(strings.TrimSpace(typ), "drive") {
		return nil, os.ErrNotExist
	}
	cp := readGoogleDriveRemoteFromSection(gc, target)
	return &cp, nil
}

// UpsertGoogleDriveRemote creates or updates a type=drive section atomically without clobbering other sections.
func (s *RcloneConfStore) UpsertGoogleDriveRemote(r RcloneGoogleDriveRemote) error {
	name := NormalizeRemoteSection(r.Name)
	if name == "" {
		return errors.New("google drive remote name is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	path, gc, exists, err := s.loadLocked()
	if err != nil {
		return err
	}
	if !exists || gc == nil {
		gc, _ = goconfig.LoadFromReader(strings.NewReader(""))
	}
	r.Name = name
	if err := applyGoogleDriveRemoteToConfig(gc, r); err != nil {
		return err
	}
	return saveGoconfigAtomic(path, gc)
}

// WriteIsolatedGoogleDriveConfig writes a single-remote type=drive config file atomically for one mount process.
func WriteIsolatedGoogleDriveConfig(dstPath string, r RcloneGoogleDriveRemote) error {
	gc, err := goconfig.LoadFromReader(strings.NewReader(""))
	if err != nil {
		return err
	}
	if err := applyGoogleDriveRemoteToConfig(gc, r); err != nil {
		return err
	}
	return saveGoconfigAtomic(dstPath, gc)
}

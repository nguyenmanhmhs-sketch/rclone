package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"sync"
	"time"
)

const defaultOAuthRedirectURI = "http://127.0.0.1:53682/"

// PKCEChallenge holds one pending OAuth2 PKCE S256 authorization flow.
type PKCEChallenge struct {
	Remote        string    `json:"remote"`
	State         string    `json:"-"`
	CodeVerifier  string    `json:"-"`
	CodeChallenge string    `json:"codeChallenge"`
	RedirectURI   string    `json:"redirectUri"`
	AuthorizeURL  string    `json:"authorizeUrl"`
	CreatedAt     time.Time `json:"createdAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Status        string    `json:"status"`
	Error         string    `json:"error,omitempty"`
}

// PKCEAuthManager coordinates loopback OAuth2 PKCE S256 flows outside the Dashboard listener.
type PKCEAuthManager struct {
	mu           sync.Mutex
	active       *PKCEChallenge
	listener     net.Listener
	server       *http.Server
	rclonePath   string
	rcloneConfig string
	callbackFn   func(ctx context.Context, remote, code, verifier, redirectURI string) error
}

// NewPKCEAuthManager constructs a PKCEAuthManager bound to a specific rclone binary and config file.
func NewPKCEAuthManager(rclonePath, rcloneConfig string) *PKCEAuthManager {
	if rclonePath == "" {
		rclonePath = "rclone"
	}
	return &PKCEAuthManager{
		rclonePath:   rclonePath,
		rcloneConfig: rcloneConfig,
	}
}

func randomBase64URL(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Start begins a single active PKCE authorization challenge on a dedicated loopback listener.
func (am *PKCEAuthManager) Start(remote, clientID, authEndpoint, redirectURI string, scopes []string) (*PKCEChallenge, error) {
	if remote == "" {
		return nil, errors.New("remote is required")
	}
	if redirectURI == "" {
		redirectURI = defaultOAuthRedirectURI
	}
	u, err := url.Parse(redirectURI)
	if err != nil {
		return nil, fmt.Errorf("invalid redirect URI: %w", err)
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, fmt.Errorf("redirect URI must use loopback host, got %q", host)
	}
	if authEndpoint == "" {
		authEndpoint = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize"
	}

	verifier, err := randomBase64URL(32)
	if err != nil {
		return nil, err
	}
	state, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active != nil && am.active.Status == "pending" && time.Now().Before(am.active.ExpiresAt) {
		return nil, errors.New("an OAuth PKCE flow is already pending")
	}
	am.stopListenerLocked()

	ln, err := net.Listen("tcp", u.Host)
	if err != nil {
		return nil, fmt.Errorf("OAuth callback port %s unavailable: %w", u.Host, err)
	}

	q := url.Values{}
	q.Set("response_type", "code")
	if clientID != "" {
		q.Set("client_id", clientID)
	}
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if len(scopes) > 0 {
		q.Set("scope", joinSpace(scopes))
	}

	authURL := authEndpoint + "?" + q.Encode()
	now := time.Now()
	ch := &PKCEChallenge{
		Remote:        remote,
		State:         state,
		CodeVerifier:  verifier,
		CodeChallenge: challenge,
		RedirectURI:   redirectURI,
		AuthorizeURL:  authURL,
		CreatedAt:     now,
		ExpiresAt:     now.Add(5 * time.Minute),
		Status:        "pending",
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", am.handleCallback)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	am.active = ch
	am.listener = ln
	am.server = srv

	go func() {
		_ = srv.Serve(ln)
	}()

	return ch, nil
}

// Status returns a redacted snapshot of the active or most recent PKCE challenge.
func (am *PKCEAuthManager) Status() *PKCEChallenge {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active == nil {
		return nil
	}
	cp := *am.active
	cp.State = ""
	cp.CodeVerifier = ""
	return &cp
}

// Cancel aborts any pending OAuth PKCE challenge and stops its callback listener.
func (am *PKCEAuthManager) Cancel() {
	am.mu.Lock()
	defer am.mu.Unlock()
	if am.active != nil && am.active.Status == "pending" {
		am.active.Status = "cancelled"
	}
	am.stopListenerLocked()
}

func (am *PKCEAuthManager) stopListenerLocked() {
	if am.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = am.server.Shutdown(ctx)
		cancel()
		am.server = nil
	}
	if am.listener != nil {
		_ = am.listener.Close()
		am.listener = nil
	}
}

func (am *PKCEAuthManager) handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	gotState := q.Get("state")
	code := q.Get("code")
	errParam := q.Get("error")

	am.mu.Lock()
	ch := am.active
	if ch == nil || ch.Status != "pending" || time.Now().After(ch.ExpiresAt) {
		am.mu.Unlock()
		http.Error(w, "No active OAuth PKCE session", http.StatusGone)
		return
	}
	if gotState == "" || gotState != ch.State {
		am.mu.Unlock()
		http.Error(w, "OAuth state mismatch", http.StatusForbidden)
		return
	}
	if errParam != "" {
		desc := q.Get("error_description")
		ch.Status = "error"
		ch.Error = fmt.Sprintf("%s: %s", errParam, desc)
		am.stopListenerLocked()
		am.mu.Unlock()
		http.Error(w, "OAuth authorization failed: "+html.EscapeString(errParam), http.StatusBadRequest)
		return
	}
	if code == "" {
		am.mu.Unlock()
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}

	remote := ch.Remote
	verifier := ch.CodeVerifier
	redirectURI := ch.RedirectURI
	cb := am.callbackFn
	am.mu.Unlock()

	defer func() {
		am.mu.Lock()
		am.stopListenerLocked()
		am.mu.Unlock()
	}()

	var cbErr error
	if cb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cbErr = cb(ctx, remote, code, verifier, redirectURI)
		cancel()
	}

	am.mu.Lock()
	if am.active == ch {
		if cbErr != nil {
			ch.Status = "error"
			ch.Error = cbErr.Error()
		} else {
			ch.Status = "completed"
		}
	}
	am.mu.Unlock()

	if cbErr != nil {
		http.Error(w, "Failed to verify remote after authorization", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><html><body><h3>Xác thực thành công. Có thể đóng tab này và quay lại rclone-winmgr.</h3></body></html>"))
}

// VerifyRemoteMetadata checks that the configured remote is reachable via rclone lsd/about without printing secrets.
func (am *PKCEAuthManager) VerifyRemoteMetadata(ctx context.Context, remote string) error {
	args := []string{"about", "--json", remote}
	if am.rcloneConfig != "" {
		args = append([]string{"--config", am.rcloneConfig}, args...)
	}
	cmd := exec.CommandContext(ctx, am.rclonePath, args...)
	hideConsoleWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("remote metadata verify failed: %s: %w", RedactSensitive(string(out)), err)
	}
	return nil
}

func joinSpace(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

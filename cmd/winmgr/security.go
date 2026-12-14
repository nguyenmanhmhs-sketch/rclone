package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookieName = "winmgr_sid"
	sessionHeaderName = "X-WinMgr-Session"
	csrfHeaderName    = "X-WinMgr-CSRF"
	maxJSONBodyBytes  = 64 * 1024
)

var (
	// ErrPairingNotFound indicates an unknown or expired pairing request.
	ErrPairingNotFound = errors.New("pairing request not found or expired")
	// ErrPairingNotApproved indicates the pairing code has not yet been confirmed on the tray.
	ErrPairingNotApproved = errors.New("pairing request not yet approved on tray")
)

type pairingRequest struct {
	id        string
	code      string
	userAgent string
	expiresAt time.Time
	approved  bool
	claimed   bool
}

type sessionRecord struct {
	id        string
	token     string
	csrf      string
	expiresAt time.Time
}

// SecurityManager enforces tray-approved Dashboard pairing, CSRF, Host, and Origin isolation.
type SecurityManager struct {
	listenAddr string
	sessionTTL time.Duration
	pairingTTL time.Duration
	nowFn      func() time.Time

	mu       sync.Mutex
	pairings map[string]*pairingRequest
	sessions map[string]*sessionRecord
}

// NewSecurityManager constructs a SecurityManager bound to a single loopback listenAddr.
func NewSecurityManager(listenAddr string, sessionTTL, pairingTTL time.Duration) *SecurityManager {
	if sessionTTL <= 0 {
		sessionTTL = 8 * time.Hour
	}
	if pairingTTL <= 0 {
		pairingTTL = 30 * time.Second
	}
	return &SecurityManager{
		listenAddr: listenAddr,
		sessionTTL: sessionTTL,
		pairingTTL: pairingTTL,
		nowFn:      time.Now,
		pairings:   make(map[string]*pairingRequest),
		sessions:   make(map[string]*sessionRecord),
	}
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomPairingCode() (string, error) {
	const alphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	var b [6]byte
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b[:]), nil
}

func (sm *SecurityManager) pruneExpiredLocked(now time.Time) {
	for k, p := range sm.pairings {
		if now.After(p.expiresAt) || p.claimed {
			delete(sm.pairings, k)
		}
	}
	for k, s := range sm.sessions {
		if now.After(s.expiresAt) {
			delete(sm.sessions, k)
		}
	}
}

// StartPairing creates a 30-second one-time pairing challenge without granting any session.
func (sm *SecurityManager) StartPairing(userAgent string) (pairingID, code string, expiresAt time.Time, err error) {
	id, err := randomHex(32)
	if err != nil {
		return "", "", time.Time{}, err
	}
	code, err = randomPairingCode()
	if err != nil {
		return "", "", time.Time{}, err
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()
	now := sm.nowFn()
	sm.pruneExpiredLocked(now)
	expiresAt = now.Add(sm.pairingTTL)
	sm.pairings[id] = &pairingRequest{
		id:        id,
		code:      code,
		userAgent: userAgent,
		expiresAt: expiresAt,
	}
	return id, code, expiresAt, nil
}

// ApprovePairing marks a pending pairing request as confirmed by the user on the system tray.
func (sm *SecurityManager) ApprovePairing(pairingID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	now := sm.nowFn()
	p, ok := sm.pairings[pairingID]
	if !ok || p.claimed || now.After(p.expiresAt) {
		delete(sm.pairings, pairingID)
		return ErrPairingNotFound
	}
	p.approved = true
	return nil
}

// ClaimPairing exchanges an approved pairing request once for cookie + in-memory session/CSRF proofs.
func (sm *SecurityManager) ClaimPairing(pairingID, userAgent string) (cookieID, sessionToken, csrfToken string, expiresAt time.Time, err error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	now := sm.nowFn()
	p, ok := sm.pairings[pairingID]
	if !ok || p.claimed || now.After(p.expiresAt) {
		delete(sm.pairings, pairingID)
		return "", "", "", time.Time{}, ErrPairingNotFound
	}
	if !p.approved {
		return "", "", "", time.Time{}, ErrPairingNotApproved
	}
	if p.userAgent != userAgent {
		return "", "", "", time.Time{}, errors.New("pairing client mismatch")
	}
	p.claimed = true
	delete(sm.pairings, pairingID)

	cookieID, err = randomHex(32)
	if err != nil {
		return "", "", "", time.Time{}, err
	}
	sessionToken, err = randomHex(32)
	if err != nil {
		return "", "", "", time.Time{}, err
	}
	csrfToken, err = randomHex(32)
	if err != nil {
		return "", "", "", time.Time{}, err
	}

	expiresAt = now.Add(sm.sessionTTL)
	sm.sessions[cookieID] = &sessionRecord{
		id:        cookieID,
		token:     sessionToken,
		csrf:      csrfToken,
		expiresAt: expiresAt,
	}
	return cookieID, sessionToken, csrfToken, expiresAt, nil
}

// RevokeAll revokes every active pairing challenge and session (used on shutdown/reset).
func (sm *SecurityManager) RevokeAll() {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	clear(sm.pairings)
	clear(sm.sessions)
}

func (sm *SecurityManager) checkHostAndHeaders(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !strings.EqualFold(r.Host, sm.listenAddr) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return false
	}
	return true
}

func (sm *SecurityManager) checkOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return false
	}
	want := "http://" + sm.listenAddr
	return strings.EqualFold(origin, want)
}

func (sm *SecurityManager) lookupSession(r *http.Request) (*sessionRecord, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, false
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()
	now := sm.nowFn()
	s, ok := sm.sessions[cookie.Value]
	if !ok || now.After(s.expiresAt) {
		delete(sm.sessions, cookie.Value)
		return nil, false
	}
	return s, true
}

func constantTimeEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ProtectStatic enforces host validation and rejects ?token=... query parameters on static pages.
func (sm *SecurityManager) ProtectStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.checkHostAndHeaders(w, r) {
			return
		}
		if r.URL.Query().Has("token") {
			http.Error(w, "query token is forbidden", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireReadAuth requires both the HttpOnly session cookie and the in-memory X-WinMgr-Session proof.
func (sm *SecurityManager) RequireReadAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.checkHostAndHeaders(w, r) {
			return
		}
		s, ok := sm.lookupSession(r)
		if !ok || !constantTimeEqual(r.Header.Get(sessionHeaderName), s.token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireSSEAuth requires a valid session cookie and matching Host for sequence-only EventSource streams.
func (sm *SecurityManager) RequireSSEAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.checkHostAndHeaders(w, r) {
			return
		}
		if _, ok := sm.lookupSession(r); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireWriteAuth enforces full session proof, strict Origin check, CSRF header, and body size cap.
func (sm *SecurityManager) RequireWriteAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sm.checkHostAndHeaders(w, r) {
			return
		}
		if !sm.checkOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		s, ok := sm.lookupSession(r)
		if !ok || !constantTimeEqual(r.Header.Get(sessionHeaderName), s.token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !constantTimeEqual(r.Header.Get(csrfHeaderName), s.csrf) {
			http.Error(w, "invalid csrf token", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// HandleSessionStart implements POST /api/session/start.
func (sm *SecurityManager) HandleSessionStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sm.checkHostAndHeaders(w, r) {
		return
	}
	if !sm.checkOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	id, code, exp, err := sm.StartPairing(r.UserAgent())
	if err != nil {
		http.Error(w, "failed to create pairing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pairingId": id,
		"code":      code,
		"expiresAt": exp.UTC().Format(time.RFC3339),
	})
}

// HandleSessionClaim implements POST /api/session/claim.
func (sm *SecurityManager) HandleSessionClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !sm.checkHostAndHeaders(w, r) {
		return
	}
	if !sm.checkOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req struct {
		PairingID string `json:"pairingId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PairingID == "" {
		http.Error(w, "invalid pairing request", http.StatusBadRequest)
		return
	}
	cookieID, sessTok, csrfTok, exp, err := sm.ClaimPairing(req.PairingID, r.UserAgent())
	if err != nil {
		status := http.StatusForbidden
		if errors.Is(err, ErrPairingNotFound) {
			status = http.StatusGone
		}
		http.Error(w, err.Error(), status)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    cookieID,
		Path:     "/api",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Expires:  exp,
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sessionToken": sessTok,
		"csrfToken":    csrfTok,
		"expiresAt":    exp.UTC().Format(time.RFC3339),
		"hint":         fmt.Sprintf("Send %s and %s headers on API calls", sessionHeaderName, csrfHeaderName),
	})
}

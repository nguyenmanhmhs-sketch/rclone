package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSecurityPairingAndAuthMatrix(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	sm := NewSecurityManager("127.0.0.1:5588", time.Hour, 30*time.Second)
	sm.nowFn = func() time.Time { return now }

	mux := http.NewServeMux()
	mux.Handle("/", sm.ProtectStatic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})))
	mux.HandleFunc("/api/session/start", sm.HandleSessionStart)
	mux.HandleFunc("/api/session/claim", sm.HandleSessionClaim)
	mux.Handle("/api/state", sm.RequireReadAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})))
	mux.Handle("/api/mounts/x/toggle", sm.RequireWriteAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"toggled":true}`))
	})))
	mux.Handle("/api/events", sm.RequireSSEAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("id: 1\nevent: update\ndata: {\"seq\":1}\n\n"))
	})))

	// 1. Reject ?token=... in URL
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/?token=secret", nil)
	req.Host = "127.0.0.1:5588"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// 2. Reject wrong Host (DNS rebinding)
	req = httptest.NewRequest(http.MethodGet, "http://evil.local:5588/", nil)
	req.Host = "evil.local:5588"
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// 3. Start pairing, reject unapproved claim
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/start", nil)
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "EdgeApp")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var startResp struct {
		PairingID string `json:"pairingId"`
		Code      string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &startResp))
	require.NotEmpty(t, startResp.PairingID)
	require.Len(t, startResp.Code, 6)

	claimBody, _ := json.Marshal(map[string]string{"pairingId": startResp.PairingID})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/claim", bytes.NewReader(claimBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "EdgeApp")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// 4. Expired pairing after 31s must fail
	now = now.Add(31 * time.Second)
	assert.ErrorIs(t, sm.ApprovePairing(startResp.PairingID), ErrPairingNotFound)

	// 5. Fresh pairing approved on tray -> claim once succeeds, replay fails
	pid, _, _, err := sm.StartPairing("EdgeApp")
	require.NoError(t, err)
	require.NoError(t, sm.ApprovePairing(pid))

	claimBody, _ = json.Marshal(map[string]string{"pairingId": pid})
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/claim", bytes.NewReader(claimBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "EdgeApp")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 1)
	sidCookie := cookies[0]
	assert.True(t, sidCookie.HttpOnly)
	assert.Equal(t, http.SameSiteStrictMode, sidCookie.SameSite)

	var claimResp struct {
		SessionToken string `json:"sessionToken"`
		CSRFToken    string `json:"csrfToken"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimResp))

	// Replay claim must fail
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/session/claim", bytes.NewReader(claimBody))
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.Header.Set("User-Agent", "EdgeApp")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusGone, rec.Code)

	// 6. Cookie-only without X-WinMgr-Session must be rejected on /api/state
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/api/state", nil)
	req.Host = "127.0.0.1:5588"
	req.AddCookie(sidCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Valid read request succeeds
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/api/state", nil)
	req.Host = "127.0.0.1:5588"
	req.AddCookie(sidCookie)
	req.Header.Set(sessionHeaderName, claimResp.SessionToken)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	// 7. Write without CSRF or with wrong Origin/port must be rejected
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/mounts/x/toggle", nil)
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:9999")
	req.AddCookie(sidCookie)
	req.Header.Set(sessionHeaderName, claimResp.SessionToken)
	req.Header.Set(csrfHeaderName, claimResp.CSRFToken)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/mounts/x/toggle", nil)
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.AddCookie(sidCookie)
	req.Header.Set(sessionHeaderName, claimResp.SessionToken)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Valid write succeeds
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5588/api/mounts/x/toggle", nil)
	req.Host = "127.0.0.1:5588"
	req.Header.Set("Origin", "http://127.0.0.1:5588")
	req.AddCookie(sidCookie)
	req.Header.Set(sessionHeaderName, claimResp.SessionToken)
	req.Header.Set(csrfHeaderName, claimResp.CSRFToken)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	// 8. Expired session fails everywhere
	now = now.Add(2 * time.Hour)
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5588/api/events", nil)
	req.Host = "127.0.0.1:5588"
	req.AddCookie(sidCookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

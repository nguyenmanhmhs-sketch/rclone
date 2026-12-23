package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui/*
var embeddedUI embed.FS

// WebUI serves the embedded 6-tab Dashboard, sequence-only SSE stream, and CSRF-protected API.
type WebUI struct {
	mgr         *Manager
	sec         *SecurityManager
	onPairing   func(pairingID, code string)
	onQuit      func()
	cloudTrash  map[string]string
	pollPeriod  time.Duration
	bootID      string
	upd         *UpdateManager

	activeSSE atomic.Int64
	tickerMu  sync.Mutex
	tickerStop chan struct{}
}

// NewWebUI constructs the local Dashboard HTTP handler.
func NewWebUI(mgr *Manager, sec *SecurityManager, onPairing func(pairingID, code string), onQuit func()) *WebUI {
	return &WebUI{
		mgr:        mgr,
		sec:        sec,
		onPairing:  onPairing,
		onQuit:     onQuit,
		cloudTrash: make(map[string]string),
		pollPeriod: 1500 * time.Millisecond,
		bootID:     fmt.Sprintf("%d", time.Now().UnixNano()),
	}
}

// SetUpdater attaches the GitHub Releases UpdateManager to the WebUI.
func (wui *WebUI) SetUpdater(upd *UpdateManager) {
	wui.upd = upd
}

// ActiveSSEClients returns the count of connected EventSource clients.
func (wui *WebUI) ActiveSSEClients() int64 {
	return wui.activeSSEClientsCount()
}

func (wui *WebUI) activeSSEClientsCount() int64 {
	return wui.activeSSE.Load()
}

// Handler returns the root HTTP mux protected by SecurityManager middlewares.
func (wui *WebUI) Handler() http.Handler {
	sub, err := fs.Sub(embeddedUI, "ui")
	if err != nil {
		panic(err)
	}
	fileSrv := http.FileServer(http.FS(sub))
	noStoreSrv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, must-revalidate")
		fileSrv.ServeHTTP(w, r)
	})

	mux := http.NewServeMux()
	mux.Handle("/", wui.sec.ProtectStatic(noStoreSrv))

	mux.HandleFunc("/api/session/start", wui.handleSessionStart)
	mux.HandleFunc("/api/session/claim", wui.sec.HandleSessionClaim)

	mux.Handle("/api/events", wui.sec.RequireSSEAuth(http.HandlerFunc(wui.handleSSE)))
	mux.Handle("/api/state", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleState)))
	mux.Handle("/api/config", wui.handleConfigDispatch())
	mux.Handle("/api/logs", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleLogs)))
	mux.Handle("/api/logs/export", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleLogsExport)))
	mux.Handle("/api/auth/pkce/start", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handlePKCEStart)))
	mux.Handle("/api/oauth/login/start", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleOAuthLoginStart)))
	mux.Handle("/api/oauth/login/status", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleOAuthLoginStatus)))
	mux.Handle("/api/oauth/login/reopen", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleOAuthLoginReopen)))
	mux.Handle("/api/oauth/login/cancel", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleOAuthLoginCancel)))
	mux.Handle("/api/gdrive/discover", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleGDriveDiscover)))
	mux.Handle("/api/gdrive/folders", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleGDriveFolders)))
	mux.Handle("/api/gdrive/attach", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleGDriveAttach)))
	mux.Handle("/api/gdrive/disconnect", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleGDriveDisconnect)))
	mux.Handle("/api/accounts", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleAccountsList)))
	mux.Handle("/api/accounts/", wui.handleAccountDispatch())
	mux.Handle("/api/drives/available", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleAvailableDrives)))
	mux.Handle("/api/mounts/attach", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMountAttach)))
	mux.Handle("/api/mounts/stop-all", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMountsStopAll)))
	mux.Handle("/api/mounts/start-all", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMountsStartAll)))
	mux.Handle("/api/mega/connect", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMegaConnect)))
	mux.Handle("/api/mega/reconnect", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMegaReconnect)))
	mux.Handle("/api/mega/folders", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleMegaFolders)))
	mux.Handle("/api/mega/attach-sub", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMegaAttachSub)))
	mux.Handle("/api/feedback/compose", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleFeedbackCompose)))
	mux.Handle("/api/feedback/open", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleFeedbackOpen)))
	mux.Handle("/api/trash/open", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleTrashOpen)))
	mux.Handle("/api/app/quit", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleAppQuit)))
	mux.Handle("/api/update/check", wui.sec.RequireReadAuth(http.HandlerFunc(wui.handleUpdateCheck)))
	mux.Handle("/api/update/apply", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleUpdateApply)))

	mux.Handle("/api/mounts/", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleMountAction)))
	mux.Handle("/api/queue/", wui.sec.RequireWriteAuth(http.HandlerFunc(wui.handleQueueAction)))
	// Note: D2 forbids registering /api/auth/browser-token/import on the Dashboard.

	return mux
}

func (wui *WebUI) handleSessionStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !wui.sec.checkHostAndHeaders(w, r) {
		return
	}
	if !wui.sec.checkOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	id, code, exp, err := wui.sec.StartPairing(r.UserAgent())
	if err != nil {
		http.Error(w, "failed to create pairing", http.StatusInternalServerError)
		return
	}
	if wui.onPairing != nil {
		wui.onPairing(id, code)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pairingId": id,
		"code":      code,
		"expiresAt": exp.UTC().Format(time.RFC3339),
		"bootId":    wui.bootID,
	})
}

func (wui *WebUI) acquireSSEPoller() {
	if wui.activeSSE.Add(1) == 1 {
		wui.tickerMu.Lock()
		if wui.tickerStop == nil {
			stop := make(chan struct{})
			wui.tickerStop = stop
			period := wui.pollPeriod
			if period <= 0 {
				period = 1500 * time.Millisecond
			}
			go func() {
				ticker := time.NewTicker(period)
				defer ticker.Stop()
				wui.mgr.PollOnce(context.Background())
				for {
					select {
					case <-stop:
						return
					case <-ticker.C:
						wui.mgr.PollOnce(context.Background())
					}
				}
			}()
		}
		wui.tickerMu.Unlock()
	}
}

func (wui *WebUI) releaseSSEPoller() {
	if wui.activeSSE.Add(-1) == 0 {
		wui.tickerMu.Lock()
		if wui.tickerStop != nil {
			close(wui.tickerStop)
			wui.tickerStop = nil
		}
		wui.tickerMu.Unlock()
	}
}

func (wui *WebUI) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")

	wui.acquireSSEPoller()
	defer wui.releaseSSEPoller()

	sub := wui.mgr.Subscribe()
	defer wui.mgr.Unsubscribe(sub)

	_, _, summary := wui.mgr.Snapshot()
	// Sequence-only notification over cookie-authenticated SSE (no file names, logs, or secrets).
	_, _ = fmt.Fprintf(w, "id: %d\nevent: update\ndata: {\"seq\":%d}\n\n", summary.Seq, summary.Seq)
	flusher.Flush()

	sessionCheck := time.NewTicker(10 * time.Second)
	defer sessionCheck.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-sessionCheck.C:
			if _, valid := wui.sec.lookupSession(r); !valid {
				return
			}
		case seq, open := <-sub:
			if !open {
				return
			}
			_, _ = fmt.Fprintf(w, "id: %d\nevent: update\ndata: {\"seq\":%d}\n\n", seq, seq)
			flusher.Flush()
		}
	}
}

func (wui *WebUI) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	wui.mgr.HydrateAccountsBackground()
	_, runtimes, summary := wui.mgr.Snapshot()
	var pkce *PKCEChallenge
	if wui.mgr.auth != nil {
		pkce = wui.mgr.auth.StatusForSession(wui.sessionToken(r))
	}
	wui.mgr.mu.RLock()
	flags := wui.mgr.supportedFlags
	wui.mgr.mu.RUnlock()

	accounts := wui.mgr.Accounts(r.Context(), false)
	freeDrives, _ := wui.mgr.AvailableDriveLetters()
	updSnap := UpdateStatus{
		OS:             runtime.GOOS,
		CurrentVersion: appReleaseVersion,
		Status:         "idle",
	}
	if wui.upd != nil {
		updSnap = wui.upd.Snapshot()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"bootId":                 wui.bootID,
		"os":                     runtime.GOOS,
		"summary":                summary,
		"mounts":                 runtimes,
		"accounts":               accounts,
		"gdriveAccounts":         wui.mgr.GoogleDriveAccounts(),
		"gdriveHasDefaultClient": HasDefaultGoogleDriveClient(),
		"availableDrives":        freeDrives,
		"pkce":                   pkce,
		"oauth":                  pkce,
		"supportedFlags":         flags,
		"update":                 updSnap,
	})
}

func (wui *WebUI) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if wui.upd == nil {
		writeJSON(w, http.StatusOK, UpdateStatus{
			OS:             runtime.GOOS,
			CurrentVersion: appReleaseVersion,
			Status:         "upto_date",
		})
		return
	}
	force := r.URL.Query().Get("force") == "1" || r.URL.Query().Get("force") == "true"
	snap := wui.upd.Check(r.Context(), force)
	writeJSON(w, http.StatusOK, snap)
}

func (wui *WebUI) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if wui.upd == nil {
		http.Error(w, "updater unavailable", http.StatusServiceUnavailable)
		return
	}
	snap, err := wui.upd.StartApply(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (wui *WebUI) handleConfigDispatch() http.Handler {
	getHandler := wui.sec.RequireReadAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg, _, _ := wui.mgr.Snapshot()
		wui.mgr.mu.RLock()
		flags := wui.mgr.supportedFlags
		wui.mgr.mu.RUnlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"config":         cfg,
			"supportedFlags": flags,
		})
	}))
	putHandler := wui.sec.RequireWriteAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ExpectedVersion int    `json:"expectedVersion"`
			Config          Config `json:"config"`
			DryRun          bool   `json:"dryRun"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid config JSON", http.StatusBadRequest)
			return
		}
		if err := req.Config.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.DryRun {
			wui.mgr.mu.RLock()
			flags := wui.mgr.supportedFlags
			confPath := wui.mgr.rcloneConfPath
			wui.mgr.mu.RUnlock()

			preview := make(map[string][]string, len(req.Config.Mounts))
			for _, mc := range req.Config.Mounts {
				args, err := BuildMountArgs(mc, req.Config.Manager, confPath, flags)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				preview[mc.ID] = args
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"dryRun": true,
				"args":   preview,
			})
			return
		}

		updated, err := wui.mgr.UpdateConfig(req.ExpectedVersion, &req.Config)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"config": updated,
		})
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			getHandler.ServeHTTP(w, r)
		case http.MethodPut:
			putHandler.ServeHTTP(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

func (wui *WebUI) handleMountAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/mounts/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	mountID, action := parts[0], parts[1]

	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}

	switch action {
	case "toggle":
		var req struct {
			Enabled bool `json:"enabled"`
			Force   bool `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		if err := wui.mgr.ToggleMount(r.Context(), mountID, req.Enabled, req.Force); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "refresh":
		var req struct {
			Dir       string `json:"dir"`
			Recursive bool   `json:"recursive"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := wui.mgr.RefreshCache(r.Context(), mountID, req.Dir, req.Recursive); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "bench-delta":
		var req struct {
			Dir string `json:"dir"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res, err := wui.mgr.BenchRefresh(r.Context(), mountID, req.Dir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case "open":
		_, runtimes, _ := wui.mgr.Snapshot()
		for _, rt := range runtimes {
			if rt.Config.ID == mountID {
				if err := OpenDriveFolder(mountOpenPath(rt.Config.DriveLetter)); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
		http.NotFound(w, r)
	case "open-web":
		_, runtimes, _ := wui.mgr.Snapshot()
		for _, rt := range runtimes {
			if rt.Config.ID == mountID {
				target := strings.TrimSpace(rt.Config.WebURL)
				if target == "" {
					for _, acc := range wui.mgr.Accounts(r.Context(), false) {
						if sliceContainsFold(acc.MountIDs, mountID) && acc.WebURL != "" {
							target = acc.WebURL
							break
						}
					}
				}
				if isGoogleDriveProvider(rt.Config.Provider) {
					target = sanitizeGoogleDriveWebURL(target)
				} else if target == "" {
					if strings.EqualFold(rt.Config.Provider, "mega") {
						target = "https://mega.nz/fm"
					} else {
						target = "https://www.office.com/launch/onedrive"
					}
				}
				if err := OpenApprovedURL(target); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
		http.NotFound(w, r)
	case "change-letter":
		var req struct {
			DriveLetter string `json:"driveLetter"`
			Force       bool   `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "dữ liệu không hợp lệ", http.StatusBadRequest)
			return
		}
		rt, err := wui.mgr.ChangeMountDriveLetter(r.Context(), mountID, req.DriveLetter, req.Force)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
	case "rename":
		var req struct {
			Label string `json:"label"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "dữ liệu không hợp lệ", http.StatusBadRequest)
			return
		}
		rt, err := wui.mgr.RenameMount(mountID, req.Label)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
	case "visibility":
		var req struct {
			Hidden bool `json:"hidden"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "dữ liệu không hợp lệ", http.StatusBadRequest)
			return
		}
		rt, err := wui.mgr.SetMountHidden(mountID, req.Hidden)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
	case "move":
		var req struct {
			Direction  string `json:"direction"`
			SkipHidden bool   `json:"skipHidden"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "dữ liệu không hợp lệ", http.StatusBadRequest)
			return
		}
		runtimes, err := wui.mgr.MoveMountOrder(mountID, req.Direction, req.SkipHidden)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mounts": runtimes})
	case "remove":
		var req struct {
			Force        bool  `json:"force"`
			DeleteRemote *bool `json:"deleteRemote"`
			ClearCache   *bool `json:"clearCache"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		delRem := true
		if req.DeleteRemote != nil {
			delRem = *req.DeleteRemote
		}
		clrCache := true
		if req.ClearCache != nil {
			clrCache = *req.ClearCache
		}
		if err := wui.mgr.RemoveMount(r.Context(), mountID, req.Force, delRem, clrCache); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (wui *WebUI) handleQueueAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/queue/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	mountID, action := parts[0], parts[1]

	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}

	switch action {
	case "retry":
		var req struct {
			ItemID     uint64 `json:"itemId"`
			ProcessSeq uint64 `json:"processSeq"`
			Force      bool   `json:"force"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ItemID == 0 {
			http.Error(w, "itemId is required", http.StatusBadRequest)
			return
		}
		if err := wui.mgr.RetryQueueItem(r.Context(), mountID, req.ItemID, req.ProcessSeq, req.Force); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "retry-all":
		var req struct {
			ProcessSeq uint64 `json:"processSeq"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		retried, skipped, err := wui.mgr.RetryEligiblePaused(r.Context(), mountID, req.ProcessSeq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"retried": retried, "skipped": skipped})
	default:
		http.NotFound(w, r)
	}
}

func (wui *WebUI) handlePKCEStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		MountID       string `json:"mountId"`
		ClientID      string `json:"clientId"`
		MinimalScopes bool   `json:"minimalScopes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MountID == "" {
		http.Error(w, "mountId is required", http.StatusBadRequest)
		return
	}
	_, runtimes, _ := wui.mgr.Snapshot()
	var remote string
	for _, rt := range runtimes {
		if rt.Config.ID == req.MountID {
			remote = rt.Config.Remote
			break
		}
	}
	if remote == "" {
		http.Error(w, "unknown mountId", http.StatusNotFound)
		return
	}
	if req.ClientID == "" {
		req.ClientID = "b15665d9-eda6-4092-8539-0eec376afd59"
	}
	scopes := []string{"Files.Read", "Files.ReadWrite", "Files.Read.All", "Files.ReadWrite.All", "Sites.Read.All", "offline_access"}
	if req.MinimalScopes {
		scopes = []string{"Files.Read", "Files.ReadWrite", "offline_access"}
	}
	ch, err := wui.mgr.auth.Start(remote, req.ClientID, "", defaultOAuthRedirectURI, scopes)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (wui *WebUI) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	mountID := q.Get("mountId")
	level := q.Get("level")
	search := q.Get("q")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 200
	}

	_, runtimes, _ := wui.mgr.Snapshot()
	var logPath string
	for _, rt := range runtimes {
		if rt.Config.ID == mountID {
			logPath = rt.Config.LogFile
			break
		}
	}
	if logPath == "" {
		http.Error(w, "mountId or log file not configured", http.StatusNotFound)
		return
	}
	lines, err := ReadLogs(logPath, limit, level, search)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"lines": []string{}})
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}

func (wui *WebUI) handleLogsExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tmpDir, err := os.MkdirTemp("", "winmgr-diag-*")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	zipPath := filepath.Join(tmpDir, "rclone-winmgr-diagnostics.zip")
	if err := wui.mgr.ExportDiagnostics(zipPath); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data, err := os.ReadFile(zipPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="rclone-winmgr-diagnostics.zip"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (wui *WebUI) handleTrashOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Target  string `json:"target"`
		MountID string `json:"mountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	switch req.Target {
	case "windows":
		if err := OpenRecycleBinFolder(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "cloud":
		cloudURL := wui.cloudTrash[req.MountID]
		if cloudURL == "" && req.MountID != "" {
			_, runtimes, _ := wui.mgr.Snapshot()
			for _, rt := range runtimes {
				if rt.Config.ID == req.MountID && strings.HasPrefix(strings.ToLower(rt.Config.WebURL), "https://") {
					cloudURL = rt.Config.WebURL
					break
				}
			}
		}
		if cloudURL == "" {
			for _, acc := range wui.mgr.Accounts(r.Context(), false) {
				if acc.WebURL != "" {
					cloudURL = acc.WebURL
					break
				}
			}
		}
		if cloudURL == "" {
			http.Error(w, "cloud recycle bin URL is not verified for this mount", http.StatusPreconditionFailed)
			return
		}
		if err := OpenApprovedURL(cloudURL); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.Error(w, "unsupported trash target", http.StatusBadRequest)
	}
}

func (wui *WebUI) handleMountsStopAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	errs := wui.mgr.ShutdownAll(ctx, req.Force)
	if len(errs) > 0 {
		msgMap := make(map[string]string, len(errs))
		for id, err := range errs {
			msgMap[id] = err.Error()
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":     false,
			"errors": msgMap,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wui *WebUI) handleMountsStartAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_, runtimes, _ := wui.mgr.Snapshot()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	msgMap := make(map[string]string)
	started := 0
	for _, rt := range runtimes {
		if !rt.Config.Enabled || rt.State == StateHealthy || rt.State == StateStarting || rt.State == StateDegraded {
			continue
		}
		if err := wui.mgr.StartMount(ctx, rt.Config.ID); err != nil {
			msgMap[rt.Config.ID] = err.Error()
		} else {
			started++
		}
	}
	if len(msgMap) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":      false,
			"started": started,
			"errors":  msgMap,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started})
}

func (wui *WebUI) handleAppQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	errs := wui.mgr.ShutdownAll(ctx, req.Force)
	if len(errs) > 0 {
		msgMap := make(map[string]string, len(errs))
		for id, err := range errs {
			msgMap[id] = err.Error()
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":     false,
			"errors": msgMap,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if wui.onQuit != nil {
		go wui.onQuit()
	}
}

func (wui *WebUI) sessionToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func sanitizeGoogleDriveWebURL(raw string) string {
	const fallback = "https://drive.google.com/drive/my-drive"
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return fallback
	}
	host := strings.ToLower(u.Hostname())
	if host != "drive.google.com" && host != "docs.google.com" {
		return fallback
	}
	return u.String()
}

func (wui *WebUI) handleOAuthLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req OAuthLoginRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		http.Error(w, "dữ liệu đăng nhập OAuth không hợp lệ", http.StatusBadRequest)
		return
	}
	sess := wui.sessionToken(r)
	idempKey := strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	if strings.EqualFold(strings.TrimSpace(req.Provider), "gdrive") {
		if idempKey == "" {
			http.Error(w, "thiếu X-Idempotency-Key cho Google Drive OAuth", http.StatusBadRequest)
			return
		}
		if !wui.mgr.CheckAndRecordRequest("oauth_login_start:" + sess + ":" + idempKey) {
			http.Error(w, "duplicate request rejected", http.StatusConflict)
			return
		}
	} else if !wui.mgr.CheckAndRecordRequest(idempKey) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	ch, err := wui.mgr.auth.StartInteractiveLoginForSession(req, sess)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrOAuthFlowBusy):
			status = http.StatusConflict
		case errors.Is(err, ErrForbiddenOAuthSession):
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (wui *WebUI) handleOAuthLoginStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"oauth": wui.mgr.auth.StatusForSession(wui.sessionToken(r))})
}

func (wui *WebUI) handleOAuthLoginReopen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := wui.mgr.auth.ReopenBrowser(wui.sessionToken(r)); err != nil {
		status := http.StatusConflict
		if errors.Is(err, ErrForbiddenOAuthSession) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wui *WebUI) handleOAuthLoginCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := wui.mgr.auth.CancelForSession(wui.sessionToken(r)); err != nil {
		status := http.StatusConflict
		if errors.Is(err, ErrForbiddenOAuthSession) {
			status = http.StatusForbidden
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wui *WebUI) handleGDriveDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	accountID := strings.TrimSpace(r.URL.Query().Get("accountId"))
	if accountID == "" {
		http.Error(w, "thiếu accountId", http.StatusBadRequest)
		return
	}
	res, err := wui.mgr.DiscoverGoogleDrive(r.Context(), accountID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wui *WebUI) handleGDriveFolders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	accountID := strings.TrimSpace(q.Get("accountId"))
	if accountID == "" {
		http.Error(w, "thiếu accountId", http.StatusBadRequest)
		return
	}
	page, err := wui.mgr.ListGoogleDriveFolders(r.Context(), accountID, q.Get("driveId"), q.Get("parentId"), q.Get("pageToken"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (wui *WebUI) handleGDriveAttach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	idempKey := strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	if idempKey == "" {
		http.Error(w, "thiếu X-Idempotency-Key", http.StatusBadRequest)
		return
	}
	if !wui.mgr.CheckAndRecordRequest("gdrive_attach:" + wui.sessionToken(r) + ":" + idempKey) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req AttachGoogleDriveRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "dữ liệu gắn ổ Google Drive không hợp lệ", http.StatusBadRequest)
		return
	}
	rt, err := wui.mgr.AttachGoogleDrive(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
}

func (wui *WebUI) handleGDriveDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	idempKey := strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
	if idempKey == "" {
		http.Error(w, "thiếu X-Idempotency-Key", http.StatusBadRequest)
		return
	}
	if !wui.mgr.CheckAndRecordRequest("gdrive_disconnect:" + wui.sessionToken(r) + ":" + idempKey) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req struct {
		AccountID string `json:"accountId"`
		Force     bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.AccountID) == "" {
		http.Error(w, "dữ liệu ngắt kết nối Google Drive không hợp lệ", http.StatusBadRequest)
		return
	}
	if err := wui.mgr.DisconnectGoogleDrive(r.Context(), req.AccountID, req.Force); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wui *WebUI) handleAccountsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	syncNow := r.URL.Query().Get("sync") == "1"
	accounts := wui.mgr.Accounts(r.Context(), syncNow)
	writeJSON(w, http.StatusOK, map[string]any{"accounts": accounts})
}

func (wui *WebUI) handleAccountDispatch() http.Handler {
	getHandler := wui.sec.RequireReadAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trimmed := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
		parts := strings.Split(strings.Trim(trimmed, "/"), "/")
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		accountID := parts[0]
		switch {
		case len(parts) == 2 && parts[1] == "avatar":
			data, ctype, ok := wui.mgr.accounts.Avatar(accountID)
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", ctype)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case len(parts) == 2 && parts[1] == "discover":
			q := r.URL.Query().Get("q")
			siteURL := r.URL.Query().Get("siteUrl")
			res, err := wui.mgr.DiscoverAccount(r.Context(), accountID, q, siteURL)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			writeJSON(w, http.StatusOK, res)
		case len(parts) == 4 && parts[1] == "sites" && parts[3] == "drives":
			siteName := r.URL.Query().Get("siteName")
			drives, err := wui.mgr.ListSiteDrives(r.Context(), accountID, parts[2], siteName)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"drives": drives})
		case len(parts) == 4 && parts[1] == "drives" && parts[3] == "folders":
			parentID := r.URL.Query().Get("parentId")
			folders, err := wui.mgr.ListDriveFolders(r.Context(), accountID, parts[2], parentID)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
		default:
			http.NotFound(w, r)
		}
	}))

	postHandler := wui.sec.RequireWriteAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
			http.Error(w, "duplicate request rejected", http.StatusConflict)
			return
		}
		trimmed := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
		parts := strings.Split(strings.Trim(trimmed, "/"), "/")
		if len(parts) == 2 && parts[1] == "disconnect" {
			var req struct {
				Force bool `json:"force"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if err := wui.mgr.DisconnectAccount(r.Context(), parts[0], req.Force); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			getHandler.ServeHTTP(w, r)
		case http.MethodPost:
			postHandler.ServeHTTP(w, r)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

func (wui *WebUI) handleAvailableDrives(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	drives, err := wui.mgr.AvailableDriveLetters()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drives": drives})
}

func (wui *WebUI) handleMountAttach(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req AttachMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "dữ liệu gắn ổ không hợp lệ", http.StatusBadRequest)
		return
	}
	rt, err := wui.mgr.AttachCloudDrive(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
}

func (wui *WebUI) handleMegaConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req MegaConnectRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "dữ liệu kết nối MEGA không hợp lệ", http.StatusBadRequest)
		return
	}
	rt, err := wui.mgr.ConnectMegaMount(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
}

func (wui *WebUI) handleMegaReconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req struct {
		MountID string `json:"mountId"`
		MegaConnectRequest
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "dữ liệu đăng nhập lại MEGA không hợp lệ", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.MountID) == "" {
		http.Error(w, "thiếu mã ổ đĩa cần đăng nhập lại", http.StatusBadRequest)
		return
	}
	rt, err := wui.mgr.ReconnectMegaMount(r.Context(), req.MountID, req.MegaConnectRequest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
}

func (wui *WebUI) handleMegaFolders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	remote := strings.TrimSpace(r.URL.Query().Get("remote"))
	parentPath := strings.TrimSpace(r.URL.Query().Get("path"))
	folders, err := wui.mgr.ListMegaFolders(r.Context(), remote, parentPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (wui *WebUI) handleMegaAttachSub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !wui.mgr.CheckAndRecordRequest(r.Header.Get("X-Idempotency-Key")) {
		http.Error(w, "duplicate request rejected", http.StatusConflict)
		return
	}
	var req AttachMegaSubpathRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "dữ liệu gắn thư mục MEGA không hợp lệ", http.StatusBadRequest)
		return
	}
	rt, err := wui.mgr.AttachMegaSubpath(r.Context(), req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mount": rt})
}

func (wui *WebUI) handleFeedbackCompose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req FeedbackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "dữ liệu góp ý không hợp lệ", http.StatusBadRequest)
		return
	}
	cfg, runtimes, _ := wui.mgr.Snapshot()
	res, err := ComposeFeedback(req, appReleaseVersion, &cfg, runtimes)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wui *WebUI) handleFeedbackOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	target := strings.TrimSpace(req.URL)
	if !isApprovedFeedbackOpenURL(target) {
		http.Error(w, "liên kết góp ý không được phép", http.StatusBadRequest)
		return
	}
	if err := OpenApprovedURL(target); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

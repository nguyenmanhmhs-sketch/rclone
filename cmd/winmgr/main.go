package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	var (
		configPath     = flag.String("config", defaultConfigPath(), "path to mounts.json")
		rclonePath     = flag.String("rclone", defaultRclonePath(), "path to rclone executable")
		rcloneConfPath = flag.String("rclone-config", "", "path to rclone.conf")
		noTray         = flag.Bool("no-tray", false, "run without Windows system tray UI")
		openUI         = flag.Bool("open-ui", false, "open dashboard window after startup")
		action         = flag.String("action", "", "optional one-shot shell action: share or trash")
		targetPath     = flag.String("path", "", "target path for shell action")
		linkType       = flag.String("type", "view", "share link type: view or edit")
		linkScope      = flag.String("scope", "organization", "share link scope: organization or anonymous")
		linkExpire     = flag.String("expire", "", "optional share link expiration")
		quiet          = flag.Bool("quiet", false, "suppress GUI dialog for share action")
		noUI           = flag.Bool("no-ui", false, "suppress GUI dialog for trash action")
	)
	flag.Parse()

	switch *action {
	case "share":
		os.Exit(runShareAction(shareRequest{
			ConfigPath:   *configPath,
			RclonePath:   *rclonePath,
			RcloneConfig: *rcloneConfPath,
			TargetPath:   *targetPath,
			LinkType:     *linkType,
			Scope:        *linkScope,
			Expire:       *linkExpire,
			Quiet:        *quiet,
		}))
	case "trash":
		os.Exit(runTrashAction(trashRequest{
			ConfigPath: *configPath,
			TargetPath: *targetPath,
			NoUI:       *noUI,
		}))
	}

	mutexHandle, acquired, err := AcquireSingleInstanceMutex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "winmgr mutex failed: %v\n", err)
		os.Exit(1)
	}
	if !acquired {
		// Existing instance was notified to raise its Dashboard window.
		return
	}
	defer func() { _ = mutexHandle }()

	cfg, createdFirstConfig, err := EnsureDefaultConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config %q: %v\n", *configPath, err)
		os.Exit(1)
	}

	mgr, err := NewManager(*configPath, cfg, *rclonePath, *rcloneConfPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init manager: %v\n", err)
		os.Exit(1)
	}
	probeCtx, cancelProbe := context.WithTimeout(context.Background(), 5*time.Second)
	mgr.ProbeSupportedFlags(probeCtx)
	cancelProbe()

	sessionTTL, err := time.ParseDuration(cfg.Manager.SessionTTL)
	if err != nil || sessionTTL <= 0 {
		sessionTTL = 8 * time.Hour
	}
	pairingTTL, err := time.ParseDuration(cfg.Manager.PairingTTL)
	if err != nil || pairingTTL <= 0 {
		pairingTTL = 30 * time.Second
	}
	sec := NewSecurityManager(cfg.Manager.ListenAddr, sessionTTL, pairingTTL)

	appCtx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()

	var tray *TrayHost
	quitApp := func() {
		sec.RevokeAll()
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
		_ = mgr.FlushAndShutdownAll(shutdownCtx, true)
		cancelShutdown()
		if tray != nil {
			tray.Close()
		}
		cancelApp()
	}

	wui := NewWebUI(mgr, sec, func(pairingID, _ string) {
		_ = sec.ApprovePairing(pairingID)
	}, quitApp)
	upd := NewUpdateManager(mgr.BumpSeq)
	upd.SetBusyCheck(mgr.HasLiveBusyFiles)
	wui.SetUpdater(upd)

	if !*noTray {
		tray = NewTrayHost(mgr, sec, cfg.Manager.ListenAddr, quitApp)
	}

	ln, err := net.Listen("tcp", cfg.Manager.ListenAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s failed: %v\n", cfg.Manager.ListenAddr, err)
		os.Exit(1)
	}

	httpSrv := &http.Server{
		Handler:           wui.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if srvErr := httpSrv.Serve(ln); srvErr != nil && !errors.Is(srvErr, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "http serve error: %v\n", srvErr)
		}
	}()

	for _, mc := range cfg.Mounts {
		if mc.Enabled {
			_ = mgr.StartMount(appCtx, mc.ID)
		}
	}
	mgr.HydrateAccountsBackground()

	if *openUI || createdFirstConfig {
		go func() {
			time.Sleep(350 * time.Millisecond)
			_ = LaunchDashboardWindow(cfg.Manager.ListenAddr)
		}()
	}

	if tray != nil {
		traySub := mgr.Subscribe()
		go func() {
			defer mgr.Unsubscribe(traySub)
			for {
				select {
				case <-appCtx.Done():
					return
				case _, ok := <-traySub:
					if !ok {
						return
					}
					tray.Refresh()
				}
			}
		}()
	}

	// Quick initial probe 2s after startup so tray transitions promptly from Starting -> Healthy even without UI open,
	// followed by the background 5-minute health loop when SSE dashboard clients are closed.
	go func() {
		select {
		case <-appCtx.Done():
			return
		case <-time.After(2 * time.Second):
			if wui.ActiveSSEClients() == 0 {
				mgr.PollOnce(appCtx)
			}
		}

		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-appCtx.Done():
				return
			case <-ticker.C:
				if wui.ActiveSSEClients() == 0 {
					mgr.PollOnce(appCtx)
				}
			}
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigCh:
			quitApp()
		case <-appCtx.Done():
		}
	}()

	if tray != nil {
		if err := tray.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "tray run error: %v\n", err)
		}
	} else {
		<-appCtx.Done()
	}

	httpCloseCtx, cancelHTTP := context.WithTimeout(context.Background(), 3*time.Second)
	_ = httpSrv.Shutdown(httpCloseCtx)
	cancelHTTP()
}

func defaultConfigPath() string {
	exe, err := os.Executable()
	if err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "mounts.json")
		if _, stErr := os.Stat(candidate); stErr == nil {
			return candidate
		}
	}
	return filepath.Join(defaultConfigDir(), "mounts.json")
}

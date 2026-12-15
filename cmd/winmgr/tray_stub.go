//go:build !windows && !linux

package main

// AcquireSingleInstanceMutex is a no-op stub outside Windows for multi-platform unit tests.
func AcquireSingleInstanceMutex() (uintptr, bool, error) {
	return 0, true, nil
}

// TrayHost is a headless stub on non-Windows platforms so tests can verify pairing/manager logic.
type TrayHost struct {
	mgr        *Manager
	sec        *SecurityManager
	listenAddr string
	onQuit     func()

	LastPairID string
	LastCode   string
}

// NewTrayHost creates a non-Windows TrayHost stub.
func NewTrayHost(mgr *Manager, sec *SecurityManager, listenAddr string, onQuit func()) *TrayHost {
	return &TrayHost{
		mgr:        mgr,
		sec:        sec,
		listenAddr: listenAddr,
		onQuit:     onQuit,
	}
}

// RequestPairingApproval records the most recent pairing challenge in memory for tests.
func (th *TrayHost) RequestPairingApproval(pairingID, code string) {
	th.LastPairID = pairingID
	th.LastCode = code
}

// Refresh is a no-op on non-Windows hosts.
func (th *TrayHost) Refresh() {}

// Close invokes onQuit if configured.
func (th *TrayHost) Close() {}

// Run returns immediately on non-Windows hosts.
func (th *TrayHost) Run() error { return nil }

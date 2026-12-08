package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/launcher"
)

const maxLaunchesPerSweep = 4

var (
	launchWarnMu   sync.Mutex
	lastLaunchWarn string
)

func warnLaunchClaimOnce(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	launchWarnMu.Lock()
	defer launchWarnMu.Unlock()
	if lastLaunchWarn == msg {
		return
	}
	lastLaunchWarn = msg
	fmt.Fprintf(os.Stderr, "23step reconcile: %s\n", msg)
}

// LoadOrCreateMachineID reads or persists a random per-machine identifier (0600)
// inside stateDir so two devices with the same hostname never claim each other's
// queued session launch jobs.
func LoadOrCreateMachineID(stateDir string) string {
	dir := strings.TrimSpace(stateDir)
	if dir == "" {
		dir = DefaultStateDir()
	}
	path := filepath.Join(dir, "machine-id")
	if raw, err := os.ReadFile(path); err == nil {
		id := strings.TrimSpace(string(raw))
		if contract.IsSafeLaunchID(id) && strings.HasPrefix(id, "m_") {
			return id
		}
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	id := "m_" + hex.EncodeToString(buf)
	if err := os.MkdirAll(dir, 0o700); err == nil {
		_ = os.WriteFile(path, []byte(id+"\n"), 0o600)
	}
	return id
}

func processPendingLaunches(ctx context.Context, cl *client.Client, host, stateDir string, opt Options, stats *Stats) {
	machineID := strings.TrimSpace(opt.MachineID)
	if machineID == "" {
		machineID = LoadOrCreateMachineID(stateDir)
	}
	if !contract.IsSafeLaunchID(machineID) {
		machineID = ""
	}
	claimCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := cl.ClaimSessionLaunches(claimCtx, contract.ClaimSessionLaunchesRequest{
		Hostname:   host,
		MachineID:  machineID,
		Limit:      maxLaunchesPerSweep,
		CLIVersion: opt.CLIVersion,
	})
	if err != nil {
		// Older servers without /sessions/launches/claim return 404/405/501; silently ignore.
		if client.IsUnsupportedStatus(err) {
			return
		}
		errMsg := err.Error()
		if strings.Contains(errMsg, "403") {
			if strings.Contains(strings.ToLower(errMsg), "disabled") {
				warnLaunchClaimOnce("remote session launches are disabled by organization policy")
			} else if strings.Contains(strings.ToLower(errMsg), "sessions:launch") || strings.Contains(strings.ToLower(errMsg), "scope") {
				warnLaunchClaimOnce("token is missing the `sessions:launch` scope; re-run `23step login --scopes \"runs:write runs:read sessions:launch\"` to claim remote launches")
			}
		}
		return
	}
	if len(resp.Launches) == 0 {
		return
	}
	stats.LaunchesClaimed += len(resp.Launches)
	allowFullAuto := opt.AllowFullAuto || launcher.EnvAllowFullAuto()
	allowedWS := opt.AllowedWorkspaces
	if len(allowedWS) == 0 {
		allowedWS = launcher.EnvAllowedWorkspaces()
	}
	for _, job := range resp.Launches {
		jobID := job.ID
		_, startErr := launcher.StartDetached(job, launcher.Options{
			AllowFullAuto:       allowFullAuto,
			AllowedWorkspaces:   allowedWS,
			DisablePIIRedaction: opt.DisablePIIRedaction,
			HomeDir:             opt.LaunchHomeDir,
			LogDir:              opt.LaunchLogDir,
			LookPath:            opt.LaunchLookPath,
			OnStatus: func(upd contract.UpdateSessionLaunchStatusRequest) {
				statusCtx, statusCancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer statusCancel()
				_ = cl.UpdateSessionLaunchStatus(statusCtx, jobID, upd)
			},
		})
		if startErr == nil {
			stats.LaunchesStarted++
		}
	}
}

package reconcile

import (
	"context"
	"time"

	"github.com/23Step/23step/cli/pkg/client"
	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/launcher"
)

const maxLaunchesPerSweep = 4

func processPendingLaunches(ctx context.Context, cl *client.Client, host string, opt Options, stats *Stats) {
	claimCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := cl.ClaimSessionLaunches(claimCtx, contract.ClaimSessionLaunchesRequest{
		Hostname:   host,
		Limit:      maxLaunchesPerSweep,
		CLIVersion: opt.CLIVersion,
	})
	if err != nil {
		// Older servers without /sessions/launches/claim return 404/405/501; silently ignore.
		if client.IsUnsupportedStatus(err) {
			return
		}
		return
	}
	if len(resp.Launches) == 0 {
		return
	}
	stats.LaunchesClaimed += len(resp.Launches)
	allowFullAuto := opt.AllowFullAuto || launcher.EnvAllowFullAuto()
	for _, job := range resp.Launches {
		jobID := job.ID
		_, startErr := launcher.StartDetached(job, launcher.Options{
			AllowFullAuto: allowFullAuto,
			HomeDir:       opt.LaunchHomeDir,
			LogDir:        opt.LaunchLogDir,
			LookPath:      opt.LaunchLookPath,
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

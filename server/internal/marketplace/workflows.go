package marketplace

import (
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

var (
	saKeyOrgID     = temporal.NewSearchAttributeKeyKeyword(SearchAttrOrgID)
	saKeySessionID = temporal.NewSearchAttributeKeyKeyword(SearchAttrSessionID)
	saKeyPluginID  = temporal.NewSearchAttributeKeyKeyword(SearchAttrPluginID)
)

func buildSearchAttributes(enabled bool, orgID, sessionID, pluginID string) temporal.SearchAttributes {
	if !enabled {
		return temporal.SearchAttributes{}
	}
	var updates []temporal.SearchAttributeUpdate
	if orgID != "" {
		updates = append(updates, saKeyOrgID.ValueSet(orgID))
	}
	if sessionID != "" {
		updates = append(updates, saKeySessionID.ValueSet(sessionID))
	}
	if pluginID != "" {
		updates = append(updates, saKeyPluginID.ValueSet(pluginID))
	}
	return temporal.NewSearchAttributes(updates...)
}

// WorkflowRegistrar matches both worker.Worker and testsuite.TestWorkflowEnvironment.
type WorkflowRegistrar interface {
	RegisterWorkflowWithOptions(w any, options workflow.RegisterOptions)
}

// AllPluginIDs enumerates every Session Marketplace plugin registered under its own
// canonical Temporal workflow type (step23.plugin.<id>.v1).
var AllPluginIDs = []string{
	"bundle",
	"lastlook",
	"lore",
	"stride",
	"aegis",
	"attest",
	"schemawatch",
	"debtradar",
	"polygraph",
	"guidecraft",
	"shiplog",
	"techradar",
	"testforge",
	"skilled",
}

var registeredPluginWorkflowSet = func() map[string]bool {
	m := make(map[string]bool, len(AllPluginIDs))
	for _, pid := range AllPluginIDs {
		m[pid] = true
	}
	return m
}()

// IsRegisteredPluginWorkflow reports whether pluginID has a dedicated step23.plugin.<id>.v1 workflow registered.
func IsRegisteredPluginWorkflow(pluginID string) bool {
	return registeredPluginWorkflowSet[pluginID]
}

func resolvePluginWorkflowName(pluginID string) string {
	if registeredPluginWorkflowSet[pluginID] {
		return PluginWorkflowName(pluginID)
	}
	return WorkflowPluginExecution
}

// RegisterWorkflows registers all Session Marketplace Temporal workflows under canonical names,
// including dedicated step23.plugin.<id>.v1 workflows for every Marketplace plugin.
func RegisterWorkflows(reg WorkflowRegistrar) {
	reg.RegisterWorkflowWithOptions(SessionLifecycleWorkflow, workflow.RegisterOptions{
		Name: WorkflowSessionLifecycle,
	})
	reg.RegisterWorkflowWithOptions(SessionDispatchWorkflow, workflow.RegisterOptions{
		Name: WorkflowSessionDispatch,
	})
	reg.RegisterWorkflowWithOptions(PluginExecutionWorkflow, workflow.RegisterOptions{
		Name: WorkflowPluginExecution,
	})
	reg.RegisterWorkflowWithOptions(BackfillOrgPluginWorkflow, workflow.RegisterOptions{
		Name: WorkflowPluginBackfill,
	})
	for _, pid := range AllPluginIDs {
		reg.RegisterWorkflowWithOptions(PluginExecutionWorkflow, workflow.RegisterOptions{
			Name: PluginWorkflowName(pid),
		})
	}
}

// SessionLifecycleWorkflow waits for a session's runs to remain quiet for QuietWindowMS
// (resetting its durable timer whenever new SignalSessionActivity signals arrive), then
// assembles the SessionSnapshotV1 into object storage and dispatches all entitled plugins.
func SessionLifecycleWorkflow(ctx workflow.Context, in SessionLifecycleParams) (int, error) {
	quiet := time.Duration(in.QuietWindowMS) * time.Millisecond
	if quiet <= 0 {
		quiet = DefaultSessionQuietWindow
	}
	sigCh := workflow.GetSignalChannel(ctx, SignalSessionActivity)

	for {
		for {
			var drained SessionActivitySignal
			if !sigCh.ReceiveAsync(&drained) {
				break
			}
		}

		timerCtx, cancelTimer := workflow.WithCancel(ctx)
		timerFut := workflow.NewTimer(timerCtx, quiet)
		reset := false

		sel := workflow.NewSelector(ctx)
		sel.AddReceive(sigCh, func(c workflow.ReceiveChannel, _ bool) {
			var sig SessionActivitySignal
			c.Receive(ctx, &sig)
			cancelTimer()
			reset = true
		})
		sel.AddFuture(timerFut, func(_ workflow.Future) {})
		sel.Select(ctx)

		if ctx.Err() != nil {
			cancelTimer()
			return 0, ctx.Err()
		}
		if reset {
			continue
		}
		break
	}

	actCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    15 * time.Second,
			MaximumAttempts:    3,
		},
	})
	var env SessionEnvelope
	if err := workflow.ExecuteActivity(actCtx, ActivityAssembleSessionSnapshot, AssembleSessionInput{
		OrgID:          in.OrgID,
		SessionID:      in.SessionID,
		TriggerSource:  TriggerAutoCompleted,
		RequireQuietMS: quiet.Milliseconds(),
	}).Get(ctx, &env); err != nil {
		return 0, err
	}
	if !env.Published {
		return env.SessionRevision, nil
	}
	env.EnableSearchAttrs = in.EnableSearchAttrs

	childOpts := workflow.ChildWorkflowOptions{
		WorkflowID: fmt.Sprintf("step23-dispatch:%s:%s:r%d:auto", env.OrgID, env.SessionID, env.SessionRevision),
	}
	if env.EnableSearchAttrs {
		childOpts.TypedSearchAttributes = buildSearchAttributes(true, env.OrgID, env.SessionID, env.TargetPlugin)
	}
	childCtx := workflow.WithChildOptions(ctx, childOpts)
	var results []PluginTaskResult
	if err := workflow.ExecuteChildWorkflow(childCtx, WorkflowSessionDispatch, env).Get(ctx, &results); err != nil {
		return env.SessionRevision, err
	}
	return env.SessionRevision, nil
}

// SessionDispatchWorkflow resolves the organization's active Marketplace plugin entitlements
// and fans out parallel PluginExecutionWorkflow child workflows across every entitled plugin.
func SessionDispatchWorkflow(ctx workflow.Context, env SessionEnvelope) ([]PluginTaskResult, error) {
	actCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    500 * time.Millisecond,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	})

	var plugins []string
	if err := workflow.ExecuteActivity(actCtx, ActivityResolveEntitledPlugins, ResolveEntitlementsInput{
		OrgID:          env.OrgID,
		TargetPlugin:   env.TargetPlugin,
		ExternalReview: env.ExternalReview,
	}).Get(ctx, &plugins); err != nil {
		return nil, err
	}
	if len(plugins) == 0 {
		return nil, nil
	}

	nowNano := workflow.Now(ctx).UTC().UnixNano()
	futures := make([]workflow.ChildWorkflowFuture, len(plugins))
	for i, pid := range plugins {
		childOpts := workflow.ChildWorkflowOptions{
			WorkflowID: fmt.Sprintf(
				"step23-plugin:%s:%s:%s:r%d:%s:%d",
				pid, env.OrgID, env.SessionID, env.SessionRevision, env.TriggerSource, nowNano,
			),
		}
		if env.EnableSearchAttrs {
			childOpts.TypedSearchAttributes = buildSearchAttributes(true, env.OrgID, env.SessionID, pid)
		}
		cctx := workflow.WithChildOptions(ctx, childOpts)
		futures[i] = workflow.ExecuteChildWorkflow(cctx, resolvePluginWorkflowName(pid), PluginTaskInput{
			PluginID: pid,
			Envelope: env,
		})
	}

	results := make([]PluginTaskResult, 0, len(plugins))
	var firstErr error
	for i, fut := range futures {
		var res PluginTaskResult
		if err := fut.Get(ctx, &res); err != nil {
			workflow.GetLogger(ctx).Warn("marketplace plugin child workflow failed", "plugin_id", plugins[i], "session_id", env.SessionID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		results = append(results, res)
	}
	return results, firstErr
}

// PluginExecutionWorkflow executes one Marketplace plugin's synthesis activity with automatic
// retries, followed by an isolated Stripe overage metering activity if the org exceeded its
// monthly included allowance.
func PluginExecutionWorkflow(ctx workflow.Context, in PluginTaskInput) (PluginTaskResult, error) {
	execCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 3 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
			MaximumAttempts:    3,
		},
	})

	var res PluginTaskResult
	if err := workflow.ExecuteActivity(execCtx, ActivityExecutePlugin, in).Get(ctx, &res); err != nil {
		return res, err
	}

	if res.Overage {
		meterCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			StartToCloseTimeout: 30 * time.Second,
			RetryPolicy: &temporal.RetryPolicy{
				InitialInterval:    time.Second,
				BackoffCoefficient: 2.0,
				MaximumInterval:    30 * time.Second,
				MaximumAttempts:    5,
			},
		})
		_ = workflow.ExecuteActivity(meterCtx, ActivityReportPluginOverage, ReportOverageInput{
			PluginID:        in.PluginID,
			OrgID:           res.OrgID,
			SessionID:       res.SessionID,
			SessionRevision: res.SessionRevision,
			Subscription:    res.Subscription,
		}).Get(ctx, nil)
	}
	return res, nil
}

// BackfillOrgPluginWorkflow backfills up to MaxSessions completed sessions from the past 7 days
// for a newly subscribed organization with bounded concurrency (at most 3 sessions in flight)
// so historical backfills never spike Vertex AI quotas.
func BackfillOrgPluginWorkflow(ctx workflow.Context, in BackfillPluginInput) (BackfillPluginResult, error) {
	if in.MaxSessions <= 0 {
		in.MaxSessions = 10
	}
	listCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    500 * time.Millisecond,
			BackoffCoefficient: 2.0,
			MaximumInterval:    10 * time.Second,
			MaximumAttempts:    3,
		},
	})

	var sessionIDs []string
	if err := workflow.ExecuteActivity(listCtx, ActivityListBackfillSessions, in).Get(ctx, &sessionIDs); err != nil {
		return BackfillPluginResult{OrgID: in.OrgID, PluginID: in.PluginID}, err
	}
	if len(sessionIDs) == 0 {
		return BackfillPluginResult{OrgID: in.OrgID, PluginID: in.PluginID, Replayed: 0}, nil
	}

	assembleCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Second,
			BackoffCoefficient: 2.0,
			MaximumInterval:    15 * time.Second,
			MaximumAttempts:    3,
		},
	})

	const maxConcurrent = 3
	nowNano := workflow.Now(ctx).UTC().UnixNano()
	replayed := 0

	for start := 0; start < len(sessionIDs); start += maxConcurrent {
		end := start + maxConcurrent
		if end > len(sessionIDs) {
			end = len(sessionIDs)
		}
		batch := sessionIDs[start:end]
		var childFuts []workflow.ChildWorkflowFuture

		for _, sid := range batch {
			var env SessionEnvelope
			if err := workflow.ExecuteActivity(assembleCtx, ActivityAssembleSessionSnapshot, AssembleSessionInput{
				OrgID:            in.OrgID,
				SessionID:        sid,
				TriggerSource:    TriggerBackfill,
				TargetPlugin:     in.PluginID,
				ForceNewRevision: true,
			}).Get(ctx, &env); err != nil || !env.Published {
				continue
			}
			env.EnableSearchAttrs = in.EnableSearchAttrs
			childOpts := workflow.ChildWorkflowOptions{
				WorkflowID: fmt.Sprintf(
					"step23-backfill-plugin:%s:%s:%s:r%d:%d",
					in.PluginID, in.OrgID, sid, env.SessionRevision, nowNano,
				),
			}
			if in.EnableSearchAttrs {
				childOpts.TypedSearchAttributes = buildSearchAttributes(true, in.OrgID, sid, in.PluginID)
			}
			cctx := workflow.WithChildOptions(ctx, childOpts)
			childFuts = append(childFuts, workflow.ExecuteChildWorkflow(cctx, resolvePluginWorkflowName(in.PluginID), PluginTaskInput{
				PluginID: in.PluginID,
				Envelope: env,
			}))
		}

		for _, fut := range childFuts {
			var res PluginTaskResult
			if err := fut.Get(ctx, &res); err == nil {
				replayed++
			}
		}
	}

	return BackfillPluginResult{
		OrgID:    in.OrgID,
		PluginID: in.PluginID,
		Replayed: replayed,
	}, nil
}

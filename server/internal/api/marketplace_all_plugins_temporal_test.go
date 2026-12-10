package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/server/internal/billing"
	"github.com/23Step/23step/server/internal/marketplace"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
)

// TestAllAvailablePluginsUseTemporal verifies that every available Session Marketplace
// plugin in the catalog is wired onto Temporal workflows, registered on Server.mpEngine,
// and executes its dedicated step23.plugin.<id>.v1 workflow inside Temporal's test suite.
func TestAllAvailablePluginsUseTemporal(t *testing.T) {
	srv, err := New(Config{
		Token:      testToken,
		MediaKey:   testMediaKey,
		Storage:    "local",
		LocalDir:   t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })

	if srv.mpEngine == nil {
		t.Fatal("expected Server.mpEngine to be initialized")
	}

	catalog := srv.plugins.Ordered()
	availableCount := 0
	var wfSuite testsuite.WorkflowTestSuite
	for _, spec := range catalog {
		if spec.ID == billing.PluginPRSync {
			// CodeStamp is an explicit synchronous agent-notifier plugin (/runs/{id}/feedback),
			// not a post-session Temporal synthesis worker. Verify it is paid-plan-only and non-Temporal.
			if spec.Free || !spec.PaidPlanOnly || spec.TemporalWorkflow != "" || spec.TemporalTaskQueue != "" {
				t.Fatalf("notifier-only plugin %q should be paid-plan-only (not free) with empty Temporal workflow/queue, got free=%v paid_only=%v wf=%q q=%q",
					spec.ID, spec.Free, spec.PaidPlanOnly, spec.TemporalWorkflow, spec.TemporalTaskQueue)
			}
			if marketplace.IsRegisteredPluginWorkflow(spec.ID) || srv.mpEngine.Activities().Plugin(spec.ID) != nil {
				t.Fatalf("notifier-only plugin %q should not register a Temporal workflow or mpEngine handler", spec.ID)
			}
			continue
		}
		wantWF := marketplace.PluginWorkflowName(spec.ID)
		if spec.TemporalWorkflow != wantWF {
			t.Fatalf("plugin %q TemporalWorkflow = %q, want %q", spec.ID, spec.TemporalWorkflow, wantWF)
		}
		if spec.TemporalTaskQueue != marketplace.DefaultTemporalTaskQueue {
			t.Fatalf("plugin %q TemporalTaskQueue = %q, want %q", spec.ID, spec.TemporalTaskQueue, marketplace.DefaultTemporalTaskQueue)
		}
		if !marketplace.IsRegisteredPluginWorkflow(spec.ID) {
			t.Fatalf("plugin %q missing dedicated Temporal workflow registration in marketplace.AllPluginIDs", spec.ID)
		}
		if !spec.Available {
			continue
		}
		availableCount++

		handler := srv.mpEngine.Activities().Plugin(spec.ID)
		if handler == nil {
			t.Fatalf("available plugin %q is not registered on Server.mpEngine via RegisterPlugin", spec.ID)
		}
		if strings.ToLower(strings.TrimSpace(handler.PluginID())) != spec.ID {
			t.Fatalf("plugin %q handler.PluginID() = %q", spec.ID, handler.PluginID())
		}

		// Execute the plugin's dedicated Temporal workflow (step23.plugin.<id>.v1) end-to-end.
		env := wfSuite.NewTestWorkflowEnvironment()
		env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: 10 * time.Second})
		marketplace.RegisterWorkflows(env)
		acts := marketplace.NewActivities(srv.accounts, serverObjectReader{srv: srv}, nil, nil, time.Now)
		acts.RegisterPlugin(stubPluginHandler{id: spec.ID})
		acts.RegisterActivities(env)

		env.ExecuteWorkflow(spec.TemporalWorkflow, marketplace.PluginTaskInput{
			PluginID: spec.ID,
			Envelope: marketplace.SessionEnvelope{
				OrgID:           "org_temporal_verify",
				SessionID:       "sess_temporal_verify_" + spec.ID,
				SessionRevision: 1,
				TriggerSource:   marketplace.TriggerOnDemand,
				Published:       true,
			},
		})
		if !env.IsWorkflowCompleted() {
			t.Fatalf("plugin %q Temporal workflow %s did not complete", spec.ID, spec.TemporalWorkflow)
		}
		if err := env.GetWorkflowError(); err != nil {
			t.Fatalf("plugin %q Temporal workflow %s failed: %v", spec.ID, spec.TemporalWorkflow, err)
		}
		var out marketplace.PluginTaskResult
		if err := env.GetWorkflowResult(&out); err != nil {
			t.Fatalf("plugin %q Temporal workflow %s result error: %v", spec.ID, spec.TemporalWorkflow, err)
		}
		if !out.Processed || out.PluginID != spec.ID {
			t.Fatalf("plugin %q Temporal workflow result = %+v", spec.ID, out)
		}
	}

	if availableCount != 4 {
		t.Fatalf("expected 4 consolidated available Temporal catalog items (bundle, lastlook, aegis, shiplog), got %d", availableCount)
	}
	for _, pid := range marketplace.AllPluginIDs {
		spec, ok := srv.plugins.Resolve(pid)
		if !ok {
			t.Fatalf("Temporal workflow plugin %q in marketplace.AllPluginIDs does not exist in billing catalog", pid)
		}
		if !spec.Available {
			continue
		}
		if srv.mpEngine.Activities().Plugin(pid) == nil {
			t.Fatalf("plugin %q missing handler registration on Server.mpEngine", pid)
		}
	}
}

type stubPluginHandler struct {
	id string
}

func (s stubPluginHandler) PluginID() string { return s.id }

func (s stubPluginHandler) HandleSession(_ context.Context, env marketplace.SessionEnvelope) (marketplace.PluginTaskResult, error) {
	return marketplace.PluginTaskResult{
		PluginID:        s.id,
		OrgID:           env.OrgID,
		SessionID:       env.SessionID,
		SessionRevision: env.SessionRevision,
		Processed:       true,
	}, nil
}

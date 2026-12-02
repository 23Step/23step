package reconcile

import (
	"testing"
	"time"
)

func TestCursorComposerActivity(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	recent := now.Add(-time.Minute).UnixMilli()

	generating, killed := cursorComposerActivity("aborted", 0, recent, recent, now)
	if !generating || killed {
		t.Fatalf("in-progress NAL abort: generating=%v killed=%v", generating, killed)
	}

	generating, killed = cursorComposerActivity("aborted", 0, 0, recent, now)
	if generating || !killed {
		t.Fatalf("user abort: generating=%v killed=%v", generating, killed)
	}

	generating, killed = cursorComposerActivity("completed", 0, 0, recent, now)
	if generating || killed {
		t.Fatalf("completed: generating=%v killed=%v", generating, killed)
	}

	generating, killed = cursorComposerActivity("running", 0, 0, now.Add(-31*time.Minute).UnixMilli(), now)
	if generating || killed {
		t.Fatalf("stale running: generating=%v killed=%v", generating, killed)
	}

	generating, killed = cursorComposerActivity("aborted", 0, now.Add(-31*time.Minute).UnixMilli(), now.Add(-31*time.Minute).UnixMilli(), now)
	if !generating || killed {
		t.Fatalf("long NAL turn stays in progress: generating=%v killed=%v", generating, killed)
	}
}

package contract

import (
	"strings"
	"testing"
)

func TestPinCoordinatesAndTextCap(t *testing.T) {
	ok, err := ReconcilePins(nil, []Pin{{ID: "pinok01", Text: "hello\nthere", X: 0, Y: 1}}, "owner@example.com", "2026-11-16T00:00:00Z")
	if err != nil || len(ok) != 1 || ok[0].Text != "hello\nthere" || ok[0].Author != "owner@example.com" {
		t.Fatalf("kept %+v %v", ok, err)
	}
	if _, err := ReconcilePins(nil, []Pin{{Text: "x", X: -0.01, Y: 0.2}}, "owner@example.com", "2026-11-16T00:00:00Z"); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("low x %v", err)
	}
	if _, err := ReconcilePins(nil, []Pin{{Text: "x", X: 0.2, Y: 1.01}}, "owner@example.com", "2026-11-16T00:00:00Z"); err == nil || !strings.Contains(err.Error(), "out of range") {
		t.Fatalf("high y %v", err)
	}
	long := strings.Repeat("a", 2001)
	capped, err := ReconcilePins(nil, []Pin{{Text: long, X: 0.5, Y: 0.5}}, "owner@example.com", "2026-11-16T00:00:00Z")
	if err != nil || len([]rune(capped[0].Text)) != 2000 {
		t.Fatalf("cap %d %v", len([]rune(capped[0].Text)), err)
	}
	if _, err := ReconcilePins(nil, []Pin{{Text: "x", X: 0.2, Y: 0.2}}, "", "2026-11-16T00:00:00Z"); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Fatalf("unsigned %v", err)
	}
}

func TestTextFramePinSelectionAndRegions(t *testing.T) {
	reconciled, err := ReconcilePins(nil, []Pin{{
		ID:             "txtpin01",
		Text:           "use -race here",
		SelectedText:   "go test ./internal/api",
		SelectionStart: 2,
		SelectionEnd:   24,
		Field:          "command",
		X:              0.4,
		Y:              0.3,
	}}, "owner@example.com", "2026-11-20T00:00:00Z")
	if err != nil || len(reconciled) != 1 {
		t.Fatalf("reconcile text pin: %+v %v", reconciled, err)
	}
	if err := ValidateTextFramePins(reconciled); err != nil {
		t.Fatalf("expected valid text pin: %v", err)
	}
	if err := ValidateTextFramePins([]Pin{{ID: "notsel01", Text: "missing quote", X: 0.5, Y: 0.5}}); err == nil {
		t.Fatal("expected ValidateTextFramePins to reject pin without selected_text")
	}

	// Existing pin preserves selected_text and field if updated payload omits them.
	updated, err := ReconcilePins(reconciled, []Pin{{
		ID:   "txtpin01",
		Text: "use -race and -count=1",
		X:    0.4,
		Y:    0.3,
	}}, "other@example.com", "2026-11-20T01:00:00Z")
	if err != nil || len(updated) != 1 {
		t.Fatalf("reconcile existing text pin: %+v %v", updated, err)
	}
	if updated[0].SelectedText != "go test ./internal/api" || updated[0].Field != "command" || updated[0].Author != "owner@example.com" {
		t.Fatalf("lost text selection metadata on update: %+v", updated[0])
	}

	if got := ImageRegion(0.1, 0.1); got != "top-left" {
		t.Fatalf("ImageRegion(0.1,0.1) = %q", got)
	}
	if got := ImageRegion(0.5, 0.5); got != "center" {
		t.Fatalf("ImageRegion(0.5,0.5) = %q", got)
	}
	if got := ImageRegion(0.85, 0.8); got != "bottom-right" {
		t.Fatalf("ImageRegion(0.85,0.8) = %q", got)
	}
}

package contract

import "testing"

func TestRunIDIsUUIDV4(t *testing.T) {
	id, err := NewRunID()
	if err != nil {
		t.Fatal(err)
	}
	if !ValidRunID(id) {
		t.Fatalf("id %q is not a uuid v4", id)
	}
	other, err := NewRunID()
	if err != nil {
		t.Fatal(err)
	}
	if id == other {
		t.Fatal("run ids collided")
	}
	if ValidRunID("not-a-uuid") || ValidRunID("aaaaaaaa-aaaa-1aaa-8aaa-aaaaaaaaaaaa") {
		t.Fatal("accepted a non-v4 id")
	}
}

func TestGaps(t *testing.T) {
	if len(Gaps(nil)) != 0 {
		t.Fatal("empty")
	}
	if len(Gaps([]int{1, 2, 3})) != 0 {
		t.Fatal("contiguous")
	}
	g := Gaps([]int{1, 2, 5})
	if len(g) != 1 || g[0].AfterSeq != 2 || len(g[0].Missing) != 2 || g[0].Missing[0] != 3 {
		t.Fatalf("gap = %+v", g)
	}
	g = Gaps([]int{3, 3, 1})
	if len(g) != 1 || g[0].AfterSeq != 1 || g[0].Missing[0] != 2 {
		t.Fatalf("unsorted gap = %+v", g)
	}
	g = Gaps([]int{2})
	if len(g) != 1 || g[0].AfterSeq != 0 || g[0].Missing[0] != 1 {
		t.Fatalf("leading gap = %+v", g)
	}
}

func TestValidateFrameCap(t *testing.T) {
	f := Frame{Seq: 1, Trigger: TriggerClick, Ts: "2026-01-01T00:00:00Z", X: 1, Y: 2}
	if _, err := ValidateFrame(f); err != nil {
		t.Fatal(err)
	}
	f.Seq = MaxSeq + 1
	if _, err := ValidateFrame(f); err == nil {
		t.Fatal("expected cap")
	}
	f.Seq = 1
	f.Trigger = "button"
	if _, err := ValidateFrame(f); err == nil {
		t.Fatal("expected trigger error")
	}
	f.Trigger = TriggerKey
	f.KeyCategory = "password"
	if _, err := ValidateFrame(f); err == nil {
		t.Fatal("expected category error")
	}
}

func TestObjectNames(t *testing.T) {
	if PNGKey("abc", 12) != "runs/abc/frames/000012.png" {
		t.Fatal(PNGKey("abc", 12))
	}
	if SidecarKey("abc", 12) != "runs/abc/frames/000012.json" {
		t.Fatal(SidecarKey("abc", 12))
	}
}

func TestCleanHostnameAndValidation(t *testing.T) {
	if got := CleanHostname("  macbook-pro.local.  "); got != "macbook-pro.local" {
		t.Fatalf("CleanHostname FQDN = %q", got)
	}
	if got := CleanHostname("dev\nbox\t01\x00"); got != "dev box 01" {
		t.Fatalf("CleanHostname control chars = %q", got)
	}
	if got := CleanHostname("   ...   "); got != "" {
		t.Fatalf("CleanHostname dots = %q", got)
	}
	fakeStripe := fakeToken("sk_live_", "abcdefghij123456")
	secret := CleanHostname("host " + fakeStripe)
	if secret == "" || secret == "host "+fakeStripe {
		t.Fatalf("CleanHostname did not redact secret: %q", secret)
	}
	long := ""
	for i := 0; i < MaxHostnameRunes+40; i++ {
		long += "h"
	}
	if got := CleanHostname(long); len([]rune(got)) != MaxHostnameRunes {
		t.Fatalf("CleanHostname rune len = %d, want %d", len([]rune(got)), MaxHostnameRunes)
	}

	req, err := ValidateCreate(CreateRunRequest{
		ScreenW:  1920,
		ScreenH:  1080,
		Scale:    2,
		Hostname: "  workstation-07.corp.internal. ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.Hostname != "workstation-07.corp.internal" {
		t.Fatalf("ValidateCreate Hostname = %q", req.Hostname)
	}

	frame, err := ValidateFrame(Frame{
		Seq:      1,
		Trigger:  TriggerClick,
		Ts:       "2026-01-01T00:00:00Z",
		X:        10,
		Y:        20,
		Hostname: "  runner-node-3.local. ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if frame.Hostname != "runner-node-3.local" {
		t.Fatalf("ValidateFrame Hostname = %q", frame.Hostname)
	}
}

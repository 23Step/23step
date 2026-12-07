package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// publishRollout writes what rollout-prod.sh writes and lets the servers' cached
// state come due.
func publishRollout(t *testing.T, distDir, body string, servers ...*Server) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(distDir, rolloutStateObject), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		s.rollout.reset()
	}
}

// taggedRunHosts sends a tagged Cloud Run host to the local server for it.
type taggedRunHosts map[string]string

func (m taggedRunHosts) RoundTrip(r *http.Request) (*http.Response, error) {
	local, ok := m[r.URL.Host]
	if !ok {
		return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
	}
	u, err := url.Parse(local)
	if err != nil {
		return nil, err
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(out)
}

type rolloutFleet struct {
	t       *testing.T
	distDir string
	servers map[string]*Server
	urls    map[string]string
}

// newRolloutFleet starts one server per revision. As in prod, each knows only the
// revisions deployed before it, and none has any rollout variable.
func newRolloutFleet(t *testing.T, team string, commits ...string) *rolloutFleet {
	t.Helper()
	f := &rolloutFleet{t: t, distDir: t.TempDir(), servers: map[string]*Server{}, urls: map[string]string{}}
	sharedDir := t.TempDir()
	hosts := taggedRunHosts{}
	var known []string
	for _, commit := range commits {
		rev := "rev-" + commit
		known = append(known, rev+"=https://"+rev+"---step23-app.a.run.app")
		srv, err := New(Config{
			Token: testToken, MediaKey: testMediaKey, SessionSecret: "shared-rollout-session-secret-0123456789",
			Storage: "local", LocalDir: sharedDir, DistDir: f.distDir,
			OwnerEmail: "konradjanica@23step.com", Team: team, AppURL: "https://app.23step.com", ServeApp: "1",
			AppVersion: "0.2.0+" + commit, AppCommit: commit, RevisionTag: rev,
			RevisionURLs: strings.Join(known, ","), Environment: "prod",
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = srv.Close() })
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		srv.revisionTransport = hosts
		hosts[rev+"---step23-app.a.run.app"] = ts.URL
		f.servers[rev], f.urls[rev] = srv, ts.URL
	}
	return f
}

func (f *rolloutFleet) publish(base, target string, pct int) {
	f.t.Helper()
	body := "{}"
	if base != "" {
		body = fmt.Sprintf(`{"base":%q,"target":%q,"pct":%d,"base_url":"https://%s---step23-app.a.run.app","target_url":"https://%s---step23-app.a.run.app"}`,
			base, target, pct, base, target)
	}
	var all []*Server
	for _, s := range f.servers {
		all = append(all, s)
	}
	publishRollout(f.t, f.distDir, body, all...)
}

// servedBy returns the revision that answers email when traffic lands on rev.
func (f *rolloutFleet) servedBy(rev, email string) string {
	f.t.Helper()
	srv := f.servers[rev]
	req, err := http.NewRequest(http.MethodGet, f.urls[rev]+"/app/steps", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Host = "app.23step.com"
	req.Header.Set("Accept", "text/html")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: signSession(srv.sessionKey(), email, time.Now().Add(time.Hour))})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	body := readBody(f.t, res)
	for other := range f.servers {
		if strings.Contains(body, fmt.Sprintf(`data-app-commit=%q`, strings.TrimPrefix(other, "rev-"))) {
			return other
		}
	}
	f.t.Fatalf("no revision footer (status %d):\n%s", res.StatusCode, body)
	return ""
}

func cohortUser(t *testing.T, target string, from, below int) string {
	t.Helper()
	for i := 0; i < 2000; i++ {
		email := fmt.Sprintf("member%d@customer.example", i)
		if cohortRevision(email, target, "base", from) == "base" && cohortRevision(email, target, "base", below) == target {
			return email
		}
	}
	t.Fatalf("no user in %d..%d", from, below)
	return ""
}

// The running revisions follow a rollout from start to finish and back, without
// either being redeployed.
func TestRolloutAdvancesOnRunningRevisions(t *testing.T) {
	const base, target = "rev-aaaa111", "rev-bbbb222"
	first := cohortUser(t, target, 0, 10)  // moves at 10%
	mid := cohortUser(t, target, 25, 50)   // moves at 50%
	last := cohortUser(t, target, 75, 100) // moves when the rollout completes
	f := newRolloutFleet(t, strings.Join([]string{first, mid, last}, ","), "aaaa111", "bbbb222")

	for _, step := range []struct {
		pct  int
		want map[string]string
	}{
		{0, map[string]string{first: base, mid: base, last: base}}, // announced
		{10, map[string]string{first: target, mid: base, last: base}},
		{25, map[string]string{first: target, mid: base, last: base}},
		{50, map[string]string{first: target, mid: target, last: base}},
		{75, map[string]string{first: target, mid: target, last: base}},
		{100, map[string]string{first: target, mid: target, last: target}}, // completing, traffic still split
		{0, map[string]string{first: base, mid: base, last: base}},         // rolling back, traffic still split
	} {
		f.publish(base, target, step.pct)
		for email, want := range step.want {
			for _, landed := range []string{base, target} {
				if got := f.servedBy(landed, email); got != want {
					t.Errorf("%d%%: %s landing on %s was served by %s, want %s", step.pct, email, landed, got, want)
				}
			}
		}
	}

	// Complete and rolled back both end with a clear state: traffic alone decides.
	f.publish("", "", 0)
	for _, email := range []string{first, mid, last} {
		for _, landed := range []string{base, target} {
			if got := f.servedBy(landed, email); got != landed {
				t.Errorf("after the rollout %s landing on %s was served by %s", email, landed, got)
			}
		}
	}
}

// An emergency deploy during a rollout must not send its users back.
func TestRolloutIgnoredByRevisionOutsideIt(t *testing.T) {
	const email = "member1@customer.example"
	f := newRolloutFleet(t, email, "aaaa111", "bbbb222", "cccc333")
	f.publish("rev-aaaa111", "rev-bbbb222", 50)
	if got := f.servedBy("rev-cccc333", email); got != "rev-cccc333" {
		t.Fatalf("served by %s", got)
	}
}

func TestRolloutStateNotServed(t *testing.T) {
	f := newRolloutFleet(t, "", "aaaa111", "bbbb222")
	f.publish("rev-aaaa111", "rev-bbbb222", 50)
	res, err := http.Get(f.urls["rev-aaaa111"] + "/dist/" + rolloutStateObject)
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, res); res.StatusCode == http.StatusOK || strings.Contains(body, "run.app") {
		t.Fatalf("GET /dist/%s = %d %s", rolloutStateObject, res.StatusCode, body)
	}
}

func TestRolloutStateOnlyRoutesAppHost(t *testing.T) {
	f := newRolloutFleet(t, "", "aaaa111", "bbbb222")
	f.publish("rev-aaaa111", "rev-bbbb222", 99)
	srv := f.servers["rev-aaaa111"]
	email := cohortUser(t, "rev-bbbb222", 0, 50)
	if _, ok := srv.cohortTarget(context.Background(), email); !ok {
		t.Fatal("app host did not route")
	}
	srv.serveApp = false
	if u, ok := srv.cohortTarget(context.Background(), email); ok {
		t.Fatalf("API host routed to %s", u)
	}
}

func TestRolloutStateCache(t *testing.T) {
	ctx := context.Background()
	f := newRolloutFleet(t, "", "aaaa111", "bbbb222")
	srv := f.servers["rev-bbbb222"]
	path := filepath.Join(f.distDir, rolloutStateObject)
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) int { return srv.rolloutAt(ctx, now.Add(d)).state.pct }

	// A missing object is a successful read of no rollout.
	if got := at(0); got != 0 {
		t.Fatalf("missing object pct = %d", got)
	}
	write(`{"base":"rev-aaaa111","target":"rev-bbbb222","pct":25}`)
	if got := at(rolloutStateTTL - time.Millisecond); got != 0 {
		t.Fatalf("read again before the TTL: %d", got)
	}
	if got := at(rolloutStateTTL); got != 25 {
		t.Fatalf("pct after TTL = %d", got)
	}
	// Failed reads keep the last state, then give up on it.
	write(`{"pct":`)
	if got := at(2 * rolloutStateTTL); got != 25 {
		t.Fatalf("pct after one bad read = %d", got)
	}
	if got := at(rolloutStateTTL + rolloutStateMaxAge); got != 0 {
		t.Fatalf("stale state still in use: %d", got)
	}
	write(`{"base":"rev-aaaa111","target":"rev-bbbb222","pct":75}`)
	if got := at(3*rolloutStateTTL + rolloutStateMaxAge); got != 75 {
		t.Fatalf("did not recover: %d", got)
	}
	// While one request refreshes, others use the state they have.
	write(`{}`)
	srv.rollout.refresh.Lock()
	if got := at(5*rolloutStateTTL + rolloutStateMaxAge); got != 75 {
		t.Fatalf("pct during refresh = %d", got)
	}
	srv.rollout.refresh.Unlock()
	if got := at(5*rolloutStateTTL + rolloutStateMaxAge); got != 0 {
		t.Fatalf("pct after refresh = %d", got)
	}
	// A server that is not a deployed revision never reads it.
	write(`{"base":"rev-aaaa111","target":"rev-bbbb222","pct":75}`)
	srv.revisionTag = ""
	if got := at(time.Hour); got != 0 {
		t.Fatalf("undeployed pct = %d", got)
	}
}

func TestParseRolloutState(t *testing.T) {
	for body, wantErr := range map[string]bool{
		`{}`: false,
		`{"base":"rev-a","target":"rev-b","pct":10,"base_url":"https://rev-a---x.a.run.app","target_url":"https://rev-b---x.a.run.app"}`: false,
		``:                                      true,
		`{"pct":101}`:                           true,
		`{"pct":-1}`:                            true,
		`{"target_url":"http://x.a.run.app"}`:   true,
		`{"target_url":"https://evil.example"}`: true,
		`{"target_url":"https://u:p@x.a.run.app"}`:          true,
		`{"target_url":"https://evil.example/.run.app"}`:    true,
		`{"target_url":"https://x.a.run.app.evil.example"}`: true,
	} {
		if _, err := parseRolloutState([]byte(body)); (err != nil) != wantErr {
			t.Errorf("%s: err = %v", body, err)
		}
	}
	for _, st := range []rolloutState{
		{},
		{base: "rev-a", target: "rev-a", pct: 50},
		{target: "rev-b", pct: 50},
	} {
		if st.inProgress() {
			t.Errorf("in progress: %+v", st)
		}
	}
}

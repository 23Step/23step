package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// A live update keeps the text entries and timeline markers that did not
// change. What it leaves on the page has to match a fresh load.
func TestLiveUpdateReusesUnchangedEntries(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner, Team: testMember,
		GoogleClient: "test-client.apps.googleusercontent.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	run := createRun(t, ts, 1280, 720, 1)
	t0 := time.Now().Add(-time.Hour).UTC()
	addCommand := func(seq int, at time.Time) {
		t.Helper()
		body := fmt.Sprintf(`{"seq":%d,"started_at":%q,"command":"go test ./pkg%d","cwd":"/repo","shell":"zsh","exit_code":0,"duration_ms":420}`, seq, at.Format(time.RFC3339), seq)
		res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/commands", body)
		if b := readBody(t, res); res.StatusCode != http.StatusCreated {
			t.Fatalf("command %d %s", res.StatusCode, b)
		}
	}
	const start = 40
	for i := 1; i <= start; i++ {
		addCommand(i, t0.Add(time.Duration(i)*10*time.Second))
	}
	up := postFrame(t, ts, run.RunID, contract.Frame{
		Seq: 1, Trigger: contract.TriggerClick, Ts: t0.Add(5 * time.Second).Format(time.RFC3339), X: 40, Y: 30, App: "Chrome", WindowTitle: "Billing",
	}, false)
	putPNG(t, up.UploadURL, colorPNG(t))
	var share contract.ShareResponse
	if err := decodeJSON(t, authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}"), &share); err != nil {
		t.Fatal(err)
	}

	port, _, logBuf := launchChrome(t)
	ws := waitPage(t, port, logBuf)
	cdpCall(t, ws, "Network.setCookie", map[string]any{"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL})
	load := func() {
		t.Helper()
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
		time.Sleep(400 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!window.__step`)
		evalJS(t, ws, `(function(){ window.__step.setView("text"); return ""; })()`)
		waitJS(t, ws, `document.querySelectorAll("#textlist > .text-entry").length > 0`)
	}
	entries := func(n int) string {
		return fmt.Sprintf(`document.querySelectorAll("#textlist > .text-entry").length === %d && document.querySelectorAll(".marker-bar").length === %d`, n, n)
	}
	// Every entry's and marker's content, without the current-moment highlight.
	const dump = `(function(){
		var out = [];
		document.querySelectorAll("#textlist > .text-entry").forEach(function (li) {
			out.push([li.getAttribute("data-index"), li.getAttribute("data-frame-key"), li.getAttribute("data-entry-kind"), li.getAttribute("data-collapsed"), li.textContent, li.querySelectorAll("img").length].join("|"));
		});
		document.querySelectorAll(".marker-bar").forEach(function (b) {
			out.push([b.className.replace(/ is-current/, ""), b.style.left, b.getAttribute("aria-label"), b.querySelector(".marker-cmt").hidden].join("|"));
		});
		return out.join("\n");
	})()`

	load()
	waitJS(t, ws, entries(start+1))
	evalJS(t, ws, `(function(){
		document.querySelectorAll("#textlist > .text-entry").forEach(function (li, i) { li.__old = i + 1; });
		document.querySelectorAll(".marker-bar").forEach(function (b, i) { b.__old = i + 1; });
		document.querySelector("#textlist").scrollTop = 300;
		return "";
	})()`)
	before := evalJS(t, ws, `document.querySelector("#textlist").scrollTop`)

	// An append keeps every existing entry and marker, and the scroll position.
	addCommand(start+1, t0.Add(time.Duration(start+1)*10*time.Second))
	waitJS(t, ws, entries(start+2))
	if got := evalJS(t, ws, `Array.prototype.filter.call(document.querySelectorAll("#textlist > .text-entry"), function (li) { return li.__old; }).length`); got != fmt.Sprint(start+1) {
		t.Fatalf("kept %s of %d text entries", got, start+1)
	}
	if got := evalJS(t, ws, `Array.prototype.filter.call(document.querySelectorAll(".marker-bar"), function (b) { return b.__old; }).length`); got != fmt.Sprint(start+1) {
		t.Fatalf("kept %s of %d markers", got, start+1)
	}
	if after := evalJS(t, ws, `document.querySelector("#textlist").scrollTop`); after != before {
		t.Fatalf("text scroll moved from %s to %s", before, after)
	}

	// One that sorts into the middle shifts the numbering of everything after it.
	addCommand(start+2, t0.Add(105*time.Second))
	waitJS(t, ws, entries(start+3))
	live := evalJS(t, ws, dump)
	if !strings.Contains(live, fmt.Sprintf("go test ./pkg%d", start+2)) {
		t.Fatal("out-of-order entry missing")
	}
	// Handlers act on the moment they now label.
	if got := evalJS(t, ws, `(function(){ var li = document.querySelectorAll("#textlist > .text-entry")[30]; li.click(); return window.__step.index + ":" + li.classList.contains("is-active"); })()`); got != "30:true" {
		t.Fatalf("entry 30 selected %s", got)
	}
	if got := evalJS(t, ws, `(function(){ document.querySelectorAll(".marker-bar")[20].click(); return window.__step.index; })()`); got != "20" {
		t.Fatalf("marker 20 selected %s", got)
	}

	load()
	waitJS(t, ws, entries(start+3))
	if fresh := evalJS(t, ws, dump); fresh != live {
		lf, ff := strings.Split(live, "\n"), strings.Split(fresh, "\n")
		for i := range lf {
			if i >= len(ff) || lf[i] != ff[i] {
				t.Fatalf("live update differs from a fresh load at %d:\nlive  %s\nfresh %s", i, lf[i], append(ff, "")[min(i, len(ff))])
			}
		}
		t.Fatal("live update differs from a fresh load")
	}
}

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProfileMenuKeyboard(t *testing.T) {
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
	_, shareID := seedStep(t, ts)

	port, _, logBuf := launchChrome(t)

	open := func(url string, mobile bool) string {
		t.Helper()
		ws := waitPage(t, port, logBuf)
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
		})
		if mobile {
			setChromeWindow(t, port, ws, 390, 844)
			cdpCall(t, ws, "Emulation.setDeviceMetricsOverride", map[string]any{
				"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
				"screenWidth": 390, "screenHeight": 844,
			})
		} else {
			cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
			setChromeWindow(t, port, ws, 1280, 900)
		}
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": url})
		time.Sleep(400 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.querySelector('[data-profile][data-ready="1"]') && !!document.querySelector(".avatar-btn") && !!document.querySelector("[role=menu]")`)
		return ws
	}

	ws := open(ts.URL+"/app", false)
	if bg := evalJS(t, ws, `getComputedStyle(document.body).backgroundColor`); bg != "rgb(11, 15, 23)" {
		t.Fatalf("background %s", bg)
	}
	if first := evalJS(t, ws, `document.querySelector('.site-nav a').textContent`); first != "Dashboard" {
		t.Fatalf("first link %s", first)
	}
	if cur := evalJS(t, ws, `document.querySelector('.site-nav a[aria-current="page"]').textContent`); cur != "Dashboard" {
		t.Fatalf("current link %s", cur)
	}
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === false && document.activeElement.textContent === "Account"`)
	saveShot(t, ws, "nav-dropdown-desktop.png")
	evalJS(t, ws, `document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true}))`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === true && document.activeElement.classList.contains("avatar-btn")`)
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === false`)
	evalJS(t, ws, `document.body.dispatchEvent(new MouseEvent("click", {bubbles: true}))`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === true`)

	ws = open(ts.URL+"/app/steps", true)
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === false`)
	if box := evalJS(t, ws, `(function(){var r=document.querySelector("[role=menu]").getBoundingClientRect(); return (r.left>=0 && r.right<=window.innerWidth && r.top>=0 && r.bottom<=window.innerHeight) ? "in" : "out";})()`); box != "in" {
		t.Fatalf("mobile menu %s", box)
	}
	saveShot(t, ws, "nav-dropdown-mobile.png")

	ws = open(ts.URL+"/app/settings", false)
	if cur := evalJS(t, ws, `document.querySelector('[role=menuitem][aria-current="page"]').textContent`); cur != "Settings" {
		t.Fatalf("settings current %s", cur)
	}
	saveShot(t, ws, "nav-current-desktop.png")
	ws = open(ts.URL+"/app/settings", true)
	saveShot(t, ws, "nav-current-mobile.png")

	ws = open(ts.URL+"/app/organization", false)
	if cur := evalJS(t, ws, `document.querySelector('[role=menuitem][aria-current="page"]').textContent`); cur != "Organization" {
		t.Fatalf("organization current %s", cur)
	}
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === false`)
	saveShot(t, ws, "organization-menu-desktop.png")

	ws = open(ts.URL+"/app/marketplace", false)
	if cur := evalJS(t, ws, `document.querySelector('[role=menuitem][aria-current="page"]').textContent`); cur != "Marketplace" {
		t.Fatalf("marketplace current %s", cur)
	}

	ws = open(ts.URL+"/s/"+shareID, false)
	waitJS(t, ws, `!!window.__step`)
	if links := evalJS(t, ws, `document.querySelectorAll(".site-nav a").length`); links != "7" {
		t.Fatalf("viewer links %s", links)
	}
	saveShot(t, ws, "step-viewer-desktop.png")
	ws = open(ts.URL+"/app/account", false)
	if cur := evalJS(t, ws, `document.querySelector('[role=menuitem][aria-current="page"]').textContent`); cur != "Account" {
		t.Fatalf("account current %s", cur)
	}
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	saveShot(t, ws, "account-menu-desktop.png")

	ws = open(ts.URL+"/app/billing", false)
	if cur := evalJS(t, ws, `document.querySelector('[role=menuitem][aria-current="page"]').textContent`); cur != "Billing" {
		t.Fatalf("billing current %s", cur)
	}
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	saveShot(t, ws, "billing-menu-desktop.png")
}

func TestAvatarScreenshots(t *testing.T) {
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
	if _, err := srv.accounts.EnsureUserOrg(context.Background(), "konrad.janica@example.com"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	initialsCookie := signSessionProfile(sum[:], "konrad.janica@example.com", "", "Konrad Janica", time.Now().Add(time.Hour))
	picture := "https://lh3.googleusercontent.com/a/konrad-janica"
	photoCookie := signSessionProfile(sum[:], "konrad.janica@example.com", picture, "Konrad Janica", time.Now().Add(time.Hour))

	port, _, logBuf := launchChrome(t)

	show := func(cookie string) string {
		t.Helper()
		ws := waitPage(t, port, logBuf)
		cdpCall(t, ws, "Network.setCacheDisabled", map[string]any{"cacheDisabled": true})
		cdpCall(t, ws, "Network.setCookie", map[string]any{
			"name": sessionCookie, "value": cookie, "url": ts.URL,
		})
		cdpCall(t, ws, "Emulation.clearDeviceMetricsOverride", map[string]any{})
		setChromeWindow(t, port, ws, 1280, 900)
		cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/app"})
		time.Sleep(400 * time.Millisecond)
		ws = waitPage(t, port, logBuf)
		waitJS(t, ws, `!!document.querySelector(".avatar-btn img") && document.querySelector(".avatar-btn img").complete && document.querySelector(".avatar-btn img").naturalWidth > 0`)
		return ws
	}

	initialsReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	initialsReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: initialsCookie})
	initialsRes, err := http.DefaultClient.Do(initialsReq)
	if err != nil {
		t.Fatal(err)
	}
	initialsBody := readBody(t, initialsRes)
	if !strings.Contains(initialsBody, ">KJ<") {
		t.Fatalf("initials image %s", initialsBody)
	}
	ws := show(initialsCookie)
	saveShot(t, ws, "avatar-initials-desktop.png")

	pngBytes := portraitPNG(t)
	prevClient := avatarClient
	t.Cleanup(func() { avatarClient = prevClient })
	avatarClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "lh3.googleusercontent.com" {
			t.Errorf("fetched %s", req.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
			Request:    req,
		}, nil
	})}
	photoReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	photoReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: photoCookie})
	photoRes, err := http.DefaultClient.Do(photoReq)
	if err != nil {
		t.Fatal(err)
	}
	if photoRes.Header.Get("Content-Type") != "image/png" || readBody(t, photoRes) != string(pngBytes) {
		t.Fatalf("photo response %s", photoRes.Header.Get("Content-Type"))
	}
	ws = show(photoCookie)
	evalJS(t, ws, `document.querySelector(".avatar-btn").click()`)
	waitJS(t, ws, `document.querySelector("[role=menu]").hidden === false`)
	saveShot(t, ws, "avatar-photo-desktop.png")
}

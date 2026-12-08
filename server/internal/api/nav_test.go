package api

import (
	"bytes"
	"crypto/sha256"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNavOnEveryPage(t *testing.T) {
	ts := newTestServer(t)
	_, shareID := seedStep(t, ts)

	signedIn := []struct {
		path    string
		current string
		inMenu  bool
	}{
		{"/app/account", "account", true},
		{"/app/organization", "organization", true},
		{"/app/billing", "billing", true},
		{"/app/marketplace", "marketplace", true},
		{"/app/marketplace/catalog", "marketplace", true},
		{"/app/settings", "settings", true},
		{"/app/sessions", "sessions", false},
		{"/app/runs", "runs", false},
		{"/app/steps", "runs", false},
		{"/app/plugins", "plugins", false},
		{"/app/dashboard", "dashboard", false},
		{"/s/" + shareID, "", false},
	}
	for _, page := range signedIn {
		res := sessionReq(t, http.MethodGet, ts.URL+page.path, "", testOwner)
		body := readBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s %d %s", page.path, res.StatusCode, body)
		}
		assertNav(t, page.path, body, true)
		if page.current != "" {
			href := "/app/" + page.current
			if page.inMenu {
				menuStart := strings.Index(body, `id="account-menu"`)
				if menuStart < 0 || !strings.Contains(body[menuStart:], `role="menuitem" href="`+href+`" aria-current="page"`) {
					t.Fatalf("%s did not highlight %s in account menu", page.path, href)
				}
				navStart := strings.Index(body, `<nav class="site-nav"`)
				navEnd := strings.Index(body[navStart:], `</nav>`)
				if strings.Contains(body[navStart:navStart+navEnd], `aria-current="page"`) {
					t.Fatalf("%s unexpectedly highlighted a primary site-nav link", page.path)
				}
			} else {
				navStart := strings.Index(body, `<nav class="site-nav"`)
				navEnd := strings.Index(body[navStart:], `</nav>`)
				if !strings.Contains(body[navStart:navStart+navEnd], `href="`+href+`" aria-current="page"`) {
					t.Fatalf("%s did not highlight %s in primary site-nav", page.path, href)
				}
			}
		}
		if page.path == "/app/account" && strings.Contains(body, `id="your-organizations"`) {
			t.Fatalf("/app/account should no longer render #your-organizations")
		}
		if page.path == "/app/settings" && (strings.Contains(body, `id="org-section"`) || strings.Contains(body, `id="confirm-remove-user-dialog"`)) {
			t.Fatalf("/app/settings should no longer render #org-section or remove-user dialog")
		}
		if page.path == "/app/organization" && (!strings.Contains(body, `id="your-organizations"`) || !strings.Contains(body, `id="org-section"`)) {
			t.Fatalf("/app/organization missing #your-organizations or #org-section")
		}
		if strings.Contains(body, "lh3.googleusercontent.com") || strings.Contains(body, `src="https://`) {
			t.Fatalf("%s embedded a remote avatar url", page.path)
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "img-src 'self'") {
			t.Fatalf("%s CSP %s", page.path, res.Header.Get("Content-Security-Policy"))
		}
		if strings.Contains(res.Header.Get("Content-Security-Policy"), "googleusercontent") {
			t.Fatalf("%s CSP allows remote images", page.path)
		}
	}

	step := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shareID, "", "")
	stepBody := readBody(t, step)
	if step.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed-out step %d", step.StatusCode)
	}
	assertNav(t, "gate", stepBody, false)

	font := sessionReq(t, http.MethodGet, ts.URL+"/app/font/inter-latin.woff2", "", "")
	fontBody := readBody(t, font)
	if font.StatusCode != http.StatusOK || !strings.HasPrefix(font.Header.Get("Content-Type"), "font/woff2") || len(fontBody) < 1000 {
		t.Fatalf("font %d %s (%d bytes)", font.StatusCode, font.Header.Get("Content-Type"), len(fontBody))
	}

	wantMark, wantFav := markPNG, faviconPNG
	if BuildEdition == "cloud" {
		wantMark, wantFav = cloudMarkPNG, cloudFaviconPNG
	}

	mark := sessionReq(t, http.MethodGet, ts.URL+"/app/mark.png", "", "")
	markBody := readBody(t, mark)
	if mark.StatusCode != http.StatusOK || mark.Header.Get("Content-Type") != "image/png" || markBody != string(wantMark) {
		t.Fatalf("mark %d %s (%d bytes)", mark.StatusCode, mark.Header.Get("Content-Type"), len(markBody))
	}

	fav := sessionReq(t, http.MethodGet, ts.URL+"/favicon.ico", "", "")
	favBody := readBody(t, fav)
	if fav.StatusCode != http.StatusOK || fav.Header.Get("Content-Type") != "image/png" || favBody != string(wantFav) {
		t.Fatalf("favicon %d %s (%d bytes)", fav.StatusCode, fav.Header.Get("Content-Type"), len(favBody))
	}
}

func TestSelfHostAndCloudBrandLogos(t *testing.T) {
	if bytes.Equal(markPNG, cloudMarkPNG) {
		t.Fatal("self-host green markPNG and cloud blue cloudMarkPNG must differ")
	}
	if bytes.Equal(faviconPNG, cloudFaviconPNG) {
		t.Fatal("self-host green faviconPNG and cloud blue cloudFaviconPNG must differ")
	}

	assertPalette := func(t *testing.T, label string, raw []byte, wantSize int, wantBlue bool) {
		t.Helper()
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s png.Decode: %v", label, err)
		}
		b := img.Bounds()
		if b.Dx() != wantSize || b.Dy() != wantSize {
			t.Fatalf("%s size = %dx%d, want %dx%d", label, b.Dx(), b.Dy(), wantSize, wantSize)
		}
		var sumR, sumG, sumB, n uint64
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl, a := img.At(x, y).RGBA()
				r8, g8, b8, a8 := r>>8, g>>8, bl>>8, a>>8
				if a8 > 200 && !(r8 > 230 && g8 > 230 && b8 > 230) {
					sumR += uint64(r8)
					sumG += uint64(g8)
					sumB += uint64(b8)
					n++
				}
			}
		}
		if n == 0 {
			t.Fatalf("%s had no opaque non-white pixels", label)
		}
		if wantBlue {
			if sumB <= sumG || sumB <= sumR {
				t.Fatalf("%s expected blue palette (B > G && B > R), got sums R=%d G=%d B=%d", label, sumR, sumG, sumB)
			}
		} else {
			if sumG <= sumB || sumG <= sumR {
				t.Fatalf("%s expected emerald green palette (G > B && G > R), got sums R=%d G=%d B=%d", label, sumR, sumG, sumB)
			}
		}
	}

	cases := []struct {
		name     string
		edition  string
		wantMark []byte
		wantFav  []byte
		wantBlue bool
	}{
		{name: "cloud", edition: "cloud", wantMark: cloudMarkPNG, wantFav: cloudFaviconPNG, wantBlue: true},
		{name: "oss_selfhost", edition: "oss", wantMark: markPNG, wantFav: faviconPNG, wantBlue: false},
		{name: "enterprise_selfhost", edition: "enterprise", wantMark: markPNG, wantFav: faviconPNG, wantBlue: false},
		{
			name:     "default_build_edition",
			edition:  "",
			wantMark: map[bool][]byte{true: cloudMarkPNG, false: markPNG}[BuildEdition == "cloud"],
			wantFav:  map[bool][]byte{true: cloudFaviconPNG, false: faviconPNG}[BuildEdition == "cloud"],
			wantBlue: BuildEdition == "cloud",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := New(Config{
				Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
				OwnerEmail: testOwner, Edition: tc.edition,
			})
			if err != nil {
				t.Fatalf("New(edition=%q): %v", tc.edition, err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)

			markRes, err := http.Get(ts.URL + "/app/mark.png")
			if err != nil {
				t.Fatalf("GET /app/mark.png: %v", err)
			}
			markBody := []byte(readBody(t, markRes))
			if markRes.StatusCode != http.StatusOK || markRes.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("GET /app/mark.png -> %d %q", markRes.StatusCode, markRes.Header.Get("Content-Type"))
			}
			if !bytes.Equal(markBody, tc.wantMark) {
				t.Fatalf("edition=%q GET /app/mark.png returned %d bytes, want %d bytes", tc.edition, len(markBody), len(tc.wantMark))
			}
			assertPalette(t, tc.name+"/mark.png", markBody, 64, tc.wantBlue)

			favRes, err := http.Get(ts.URL + "/favicon.ico")
			if err != nil {
				t.Fatalf("GET /favicon.ico: %v", err)
			}
			favBody := []byte(readBody(t, favRes))
			if favRes.StatusCode != http.StatusOK || favRes.Header.Get("Content-Type") != "image/png" {
				t.Fatalf("GET /favicon.ico -> %d %q", favRes.StatusCode, favRes.Header.Get("Content-Type"))
			}
			if !bytes.Equal(favBody, tc.wantFav) {
				t.Fatalf("edition=%q GET /favicon.ico returned %d bytes, want %d bytes", tc.edition, len(favBody), len(tc.wantFav))
			}
			assertPalette(t, tc.name+"/favicon.ico", favBody, 32, tc.wantBlue)
		})
	}
}

func assertNav(t *testing.T, name, body string, signedIn bool) {
	t.Helper()
	if !strings.Contains(body, `class="brand" href="/app/dashboard"`) {
		t.Fatalf("%s brand does not link to /app/dashboard", name)
	}
	if !strings.Contains(body, `src="/app/mark.png"`) || !strings.Contains(body, `alt="23step"`) {
		t.Fatalf("%s missing landing page logo mark or alt text", name)
	}
	if strings.Contains(body, `<span>23step</span>`) {
		t.Fatalf("%s unexpectedly renders 23step text next to logo", name)
	}
	orderedHrefs := []string{`href="/app/dashboard"`, `href="/app/sessions"`, `href="/app/runs"`, `href="/app/launch"`, `href="/app/brain"`, `href="/app/plugins"`}
	navStart := strings.Index(body, `<nav class="site-nav"`)
	if navStart < 0 {
		t.Fatalf("%s missing primary site-nav", name)
	}
	navEnd := strings.Index(body[navStart:], `</nav>`)
	if navEnd < 0 {
		t.Fatalf("%s unclosed primary site-nav", name)
	}
	navBody := body[navStart : navStart+navEnd]
	prevPos := -1
	for _, href := range orderedHrefs {
		pos := strings.Index(navBody, href)
		if pos < 0 {
			t.Fatalf("%s missing %s", name, href)
		}
		if pos <= prevPos {
			t.Fatalf("%s navbar order wrong for %s in %s", name, href, navBody)
		}
		prevPos = pos
	}
	for _, movedHref := range []string{`href="/app/organization"`, `href="/app/marketplace"`, `href="/app/settings"`, `href="/app/admin"`} {
		if strings.Contains(navBody, movedHref) {
			t.Fatalf("%s primary site-nav unexpectedly contains moved link %s", name, movedHref)
		}
	}
	if strings.Contains(body, "&lt;header") || strings.Contains(body, "&lt;nav") {
		t.Fatalf("%s escaped the header", name)
	}
	if signedIn {
		for _, bit := range []string{
			`class="avatar-btn"`,
			`aria-haspopup="menu"`,
			`aria-expanded="false"`,
			`role="menu"`,
			`href="/app/account"`,
			`>Account</a>`,
			`href="/app/organization"`,
			`>Organization</a>`,
			`href="/app/billing"`,
			`>Billing</a>`,
			`href="/app/marketplace"`,
			`>Marketplace</a>`,
			`href="/app/settings"`,
			`>Settings</a>`,
			`method="post" action="/auth/logout"`,
			`>Log out</button>`,
			`src="/app/avatar"`,
			navScript,
		} {
			if !strings.Contains(body, bit) {
				t.Fatalf("%s missing %s", name, bit)
			}
		}
		if strings.Contains(body, `fetch("/auth/logout"`) {
			t.Fatalf("%s still logs out with fetch", name)
		}
		return
	}
	if strings.Contains(body, `action="/auth/logout"`) || strings.Contains(body, navScript) {
		t.Fatalf("%s showed a signed-in menu", name)
	}
}

func TestAdminNavOnlyInProfileMenuAndOrganizationPost(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: "staff@23step.com", Team: testMember,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	adminRes := sessionReq(t, http.MethodGet, ts.URL+"/app/admin", "", "staff@23step.com")
	adminBody := readBody(t, adminRes)
	if adminRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/admin = %d %s", adminRes.StatusCode, adminBody)
	}
	assertNav(t, "/app/admin", adminBody, true)
	menuStart := strings.Index(adminBody, `id="account-menu"`)
	if menuStart < 0 || !strings.Contains(adminBody[menuStart:], `role="menuitem" href="/app/admin" aria-current="page">Admin</a>`) {
		t.Fatalf("admin page missing active Admin link inside #account-menu")
	}

	csrf := srv.csrfToken("staff@23step.com")
	formRes := postFormCookies(t, ts, "/app/organization", url.Values{
		"csrf":      {csrf},
		"action":    {"team_create"},
		"team_name": {"Core"},
	}, "text/html", stepCookie("staff@23step.com"))
	readBody(t, formRes)
	if formRes.StatusCode != http.StatusSeeOther || formRes.Header.Get("Location") != "/app/organization" {
		t.Fatalf("POST /app/organization form = %d loc=%q", formRes.StatusCode, formRes.Header.Get("Location"))
	}

	orgRes := sessionReq(t, http.MethodGet, ts.URL+"/app/organization", "", "staff@23step.com")
	orgBody := readBody(t, orgRes)
	if orgRes.StatusCode != http.StatusOK || !strings.Contains(orgBody, "Core") {
		t.Fatalf("GET /app/organization after team_create missing Core: %d", orgRes.StatusCode)
	}

	// Non-admin member cannot mutate via POST /app/organization.
	forbidRes := postFormCookies(t, ts, "/app/organization", url.Values{
		"csrf":      {srv.csrfToken(testMember)},
		"action":    {"team_create"},
		"team_name": {"Rogue"},
	}, "application/json", stepCookie(testMember))
	readBody(t, forbidRes)
	if forbidRes.StatusCode != http.StatusForbidden {
		t.Fatalf("member POST /app/organization = %d, want 403", forbidRes.StatusCode)
	}
}

func TestAvatarProxyAndInitials(t *testing.T) {
	if !allowedAvatarURL("https://lh3.googleusercontent.com/a/example") {
		t.Fatal("google avatar host rejected")
	}
	rejected := []string{
		"http://lh3.googleusercontent.com/a/example",
		"https://evil.example/a.png",
		"https://lh3.googleusercontent.com.evil/a.png",
		"https://user:pw@lh3.googleusercontent.com/a",
		"https://lh3.googleusercontent.com/a\nSet-Cookie",
		"https://lh3.googleusercontent.com:444/a",
	}
	for _, raw := range rejected {
		if allowedAvatarURL(raw) {
			t.Fatalf("allowed %q", raw)
		}
	}
	if avatarInitials("", "owner@example.com") != "O" || avatarInitials("", "konrad.janica@example.com") != "K" || avatarInitials("", "ada_lovelace@example.com") != "A" {
		t.Fatalf("email first letter %q %q %q", avatarInitials("", "owner@example.com"), avatarInitials("", "konrad.janica@example.com"), avatarInitials("", "ada_lovelace@example.com"))
	}
	if avatarInitials("Konrad Janica", "owner@example.com") != "KJ" || avatarInitials("Cher", "cher@example.com") != "C" || avatarInitials("Mary Ann Smith", "m@example.com") != "MS" {
		t.Fatalf("name initials %q %q %q", avatarInitials("Konrad Janica", "owner@example.com"), avatarInitials("Cher", "cher@example.com"), avatarInitials("Mary Ann Smith", "m@example.com"))
	}
	if nameFromClaims(map[string]any{"name": " Konrad Janica "}) != "Konrad Janica" {
		t.Fatalf("name claim %q", nameFromClaims(map[string]any{"name": " Konrad Janica "}))
	}
	if nameFromClaims(map[string]any{"given_name": "Konrad", "family_name": "Janica"}) != "Konrad Janica" {
		t.Fatalf("given+family %q", nameFromClaims(map[string]any{"given_name": "Konrad", "family_name": "Janica"}))
	}
	if nameFromClaims(map[string]any{"name": "Konrad Janica", "given_name": "Other", "family_name": "Person"}) != "Konrad Janica" {
		t.Fatal("name claim should win over given and family")
	}

	ts := newTestServer(t)
	anon := sessionReq(t, http.MethodGet, ts.URL+"/app/avatar", "", "")
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon avatar %d", anon.StatusCode)
	}
	initialsRes := sessionReq(t, http.MethodGet, ts.URL+"/app/avatar", "", testOwner)
	body := readBody(t, initialsRes)
	if initialsRes.StatusCode != http.StatusOK || initialsRes.Header.Get("Content-Type") != "image/svg+xml; charset=utf-8" || !strings.Contains(body, ">O<") {
		t.Fatalf("initials avatar %d %s %s", initialsRes.StatusCode, initialsRes.Header.Get("Content-Type"), body)
	}
	if cc := initialsRes.Header.Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=300") {
		t.Fatalf("avatar Cache-Control = %q, want private max-age=300", cc)
	}
	if vary := initialsRes.Header.Get("Vary"); !strings.Contains(vary, "Cookie") {
		t.Fatalf("avatar Vary = %q, want Cookie", vary)
	}
	etag := initialsRes.Header.Get("ETag")
	if etag == "" {
		t.Fatal("avatar missing ETag")
	}
	revalReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	revalReq.AddCookie(stepCookie(testOwner))
	revalReq.Header.Set("If-None-Match", etag)
	revalRes, err := http.DefaultClient.Do(revalReq)
	if err != nil {
		t.Fatal(err)
	}
	revalBody := readBody(t, revalRes)
	if revalRes.StatusCode != http.StatusNotModified || revalBody != "" {
		t.Fatalf("avatar If-None-Match %q -> %d %q", etag, revalRes.StatusCode, revalBody)
	}

	sum := sha256.Sum256([]byte("step23-session:" + testToken))
	picture := "https://lh3.googleusercontent.com/a/konrad-janica"
	named := signSessionProfile(sum[:], "konrad.janica@example.com", "", "Konrad Janica", time.Now().Add(time.Hour))
	email, gotPicture, gotName, ok := openSession(sum[:], named, time.Now())
	if !ok || email != "konrad.janica@example.com" || gotPicture != "" || gotName != "Konrad Janica" {
		t.Fatalf("named session %q %q %q %v", email, gotPicture, gotName, ok)
	}
	namedReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	namedReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: named})
	namedHTTP, err := http.DefaultClient.Do(namedReq)
	if err != nil {
		t.Fatal(err)
	}
	namedBody := readBody(t, namedHTTP)
	if namedHTTP.StatusCode != http.StatusOK || !strings.Contains(namedBody, ">KJ<") {
		t.Fatalf("named initials %d %s", namedHTTP.StatusCode, namedBody)
	}

	cookie := &http.Cookie{Name: sessionCookie, Value: signSessionPicture(sum[:], testOwner, picture, time.Now().Add(time.Hour))}
	email, gotPicture, gotName, ok = openSession(sum[:], cookie.Value, time.Now())
	if !ok || email != testOwner || gotPicture != picture || gotName != "" {
		t.Fatalf("session picture %q %q %q %v", email, gotPicture, gotName, ok)
	}
	oldEmail, oldPicture, oldName, oldOK := openSession(sum[:], signSession(sum[:], testOwner, time.Now().Add(time.Hour)), time.Now())
	if !oldOK || oldEmail != testOwner || oldPicture != "" || oldName != "" {
		t.Fatalf("legacy session %q %q %q %v", oldEmail, oldPicture, oldName, oldOK)
	}

	pngBytes := portraitPNG(t)
	prevClient := avatarClient
	t.Cleanup(func() { avatarClient = prevClient })
	avatarClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "lh3.googleusercontent.com" {
			t.Errorf("avatar fetch %s", req.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
			Request:    req,
		}, nil
	})}
	photo := signSessionProfile(sum[:], "konrad.janica@example.com", picture, "Konrad Janica", time.Now().Add(time.Hour))
	photoReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	photoReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: photo})
	photoRes, err := http.DefaultClient.Do(photoReq)
	if err != nil {
		t.Fatal(err)
	}
	got := readBody(t, photoRes)
	if photoRes.StatusCode != http.StatusOK || photoRes.Header.Get("Content-Type") != "image/png" || got != string(pngBytes) {
		t.Fatalf("proxy %d %s %d bytes", photoRes.StatusCode, photoRes.Header.Get("Content-Type"), len(got))
	}

	avatarClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Body:       io.NopCloser(strings.NewReader("<html></html>")),
			Request:    req,
		}, nil
	})}
	fallbackReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	fallbackReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: photo})
	fallbackRes, err := http.DefaultClient.Do(fallbackReq)
	if err != nil {
		t.Fatal(err)
	}
	fallbackBody := readBody(t, fallbackRes)
	if fallbackRes.Header.Get("Content-Type") != "image/svg+xml; charset=utf-8" || !strings.Contains(fallbackBody, ">KJ<") {
		t.Fatalf("bad picture fell back to %s %s", fallbackRes.Header.Get("Content-Type"), fallbackBody)
	}

	emailOnly := signSessionProfile(sum[:], "konrad.janica@example.com", picture, "", time.Now().Add(time.Hour))
	emailOnlyReq, err := http.NewRequest(http.MethodGet, ts.URL+"/app/avatar", nil)
	if err != nil {
		t.Fatal(err)
	}
	emailOnlyReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: emailOnly})
	emailOnlyRes, err := http.DefaultClient.Do(emailOnlyReq)
	if err != nil {
		t.Fatal(err)
	}
	emailOnlyBody := readBody(t, emailOnlyRes)
	if emailOnlyRes.Header.Get("Content-Type") != "image/svg+xml; charset=utf-8" || !strings.Contains(emailOnlyBody, ">K<") {
		t.Fatalf("email fallback avatar %s %s", emailOnlyRes.Header.Get("Content-Type"), emailOnlyBody)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func portraitPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			dx, dy := x-48, y-42
			switch {
			case dx*dx+dy*dy < 28*28:
				img.SetNRGBA(x, y, color.NRGBA{R: 224, G: 176, B: 140, A: 255})
			case y < 46 && dx*dx+(y-36)*(y-36) < 34*34:
				img.SetNRGBA(x, y, color.NRGBA{R: 42, G: 32, B: 28, A: 255})
			default:
				img.SetNRGBA(x, y, color.NRGBA{R: 14, G: 116, B: 144, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

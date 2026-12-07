package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLogoutClearsTheSessionCookie(t *testing.T) {
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	form := logoutReq(t, ts, "application/x-www-form-urlencoded", ts.URL, "same-origin", false)
	if form.code != http.StatusSeeOther || form.header.Get("Location") != "/" {
		t.Fatalf("form logout %d %q", form.code, form.header.Get("Location"))
	}
	assertClearedSession(t, form.header, false)
	if form.header.Get("Clear-Site-Data") != `"cookies"` {
		t.Fatalf("clear-site-data %q", form.header.Get("Clear-Site-Data"))
	}

	asJSON := logoutReq(t, ts, "application/json", "", "", true)
	if asJSON.code != http.StatusOK || !strings.Contains(asJSON.body, `"ok":true`) || asJSON.header.Get("Location") != "" {
		t.Fatalf("json logout %d %q %s", asJSON.code, asJSON.header.Get("Location"), asJSON.body)
	}
	assertClearedSession(t, asJSON.header, true)

	cross := logoutReq(t, ts, "application/x-www-form-urlencoded", "https://evil.example", "cross-site", true)
	if cross.code != http.StatusForbidden || strings.Contains(cross.header.Get("Set-Cookie"), sessionCookie) {
		t.Fatalf("cross-site logout %d cookie %q", cross.code, cross.header.Get("Set-Cookie"))
	}
	safari := logoutReq(t, ts, "application/x-www-form-urlencoded", "null", "same-origin", false)
	if safari.code != http.StatusSeeOther || safari.header.Get("Location") != "/" {
		t.Fatalf("safari origin null %d %q", safari.code, safari.header.Get("Location"))
	}
	assertClearedSession(t, safari.header, false)
	opaque := logoutReq(t, ts, "application/x-www-form-urlencoded", "null", "cross-site", false)
	if opaque.code != http.StatusForbidden || strings.Contains(opaque.header.Get("Set-Cookie"), sessionCookie) {
		t.Fatalf("opaque cross-site logout %d cookie %q", opaque.code, opaque.header.Get("Set-Cookie"))
	}
	bareNull := logoutReq(t, ts, "application/x-www-form-urlencoded", "null", "", false)
	if bareNull.code != http.StatusForbidden || strings.Contains(bareNull.header.Get("Set-Cookie"), sessionCookie) {
		t.Fatalf("origin null without fetch-site %d cookie %q", bareNull.code, bareNull.header.Get("Set-Cookie"))
	}
}

func logoutReq(t *testing.T, ts *httptest.Server, contentType, origin, site string, https bool) hostResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	if strings.Contains(contentType, "json") {
		req.Header.Set("Accept", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	if https {
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	req.AddCookie(stepCookie(testOwner))
	res, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return hostResponse{code: res.StatusCode, header: res.Header.Clone(), body: string(body)}
}

func assertClearedSession(t *testing.T, h http.Header, secure bool) {
	t.Helper()
	raw := h.Get("Set-Cookie")
	if !strings.Contains(raw, sessionCookie+"=") || !strings.Contains(raw, "Path=/") || !strings.Contains(raw, "HttpOnly") || !strings.Contains(raw, "SameSite=Lax") || !strings.Contains(raw, "Max-Age=0") {
		t.Fatalf("cleared cookie %q", raw)
	}
	if secure && !strings.Contains(raw, "Secure") {
		t.Fatalf("https logout cookie is not Secure: %q", raw)
	}
	if !secure && strings.Contains(raw, "Secure") {
		t.Fatalf("http logout cookie is Secure: %q", raw)
	}
	var exp time.Time
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "Expires=") {
			parsed, err := time.Parse(http.TimeFormat, strings.TrimPrefix(part, "Expires="))
			if err != nil {
				t.Fatal(err)
			}
			exp = parsed
		}
	}
	if exp.IsZero() || !exp.Before(time.Now()) {
		t.Fatalf("expires %v cookie %q", exp, raw)
	}
}

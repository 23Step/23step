package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestSelfHostLocalFirstRunSetupAndLogin(t *testing.T) {
	srv, err := New(Config{
		Storage:  "local",
		LocalDir: t.TempDir(),
		MediaKey: "0123456789abcdef0123456789abcdef",
		ServeApp: "1",
		Edition:  "oss",
	})
	if err != nil {
		t.Fatalf("New oss server: %v", err)
	}
	defer srv.Close()

	// OSS mode with no external OAuth automatically enables local auth.
	if !srv.hasLocalAuth() {
		t.Fatalf("expected OSS server with no external auth to enable local auth")
	}

	// Visiting / redirects to /auth/local.
	req := httptest.NewRequest(http.MethodGet, "http://app.local/", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/local") {
		t.Fatalf("GET / = %d loc=%q, want redirect to /auth/local", rec.Code, rec.Header().Get("Location"))
	}

	// GET /auth/local shows first-run admin setup form.
	req = httptest.NewRequest(http.MethodGet, "http://app.local/auth/local", nil)
	req.Header.Set("Accept", "text/html")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/auth/local/setup") {
		t.Fatalf("GET /auth/local = %d body=%s", rec.Code, rec.Body.String())
	}

	// POST /auth/local/setup creates the first admin and issues a real session cookie.
	setupBody := `{"email":"founder@acme.internal","password":"correct-horse-battery","display_name":"Founder"}`
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local/setup", strings.NewReader(setupBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /auth/local/setup = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie after setup")
	}

	// Second setup attempt must fail closed with 403.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local/setup", strings.NewReader(`{"email":"attacker@evil.test","password":"attacker-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("second POST /auth/local/setup = %d, want 403", rec.Code)
	}

	// Wrong password is rejected.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local", strings.NewReader(`{"email":"founder@acme.internal","password":"wrong-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password POST /auth/local = %d, want 401", rec.Code)
	}

	// Valid credentials succeed and can call /auth/me as a real human session.
	req = httptest.NewRequest(http.MethodPost, "http://app.local/auth/local", strings.NewReader(`{"email":"founder@acme.internal","password":"correct-horse-battery"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /auth/local = %d body=%s", rec.Code, rec.Body.String())
	}
	var sessionCookieVal *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			sessionCookieVal = c
		}
	}
	if sessionCookieVal == nil {
		t.Fatalf("missing %s cookie", sessionCookie)
	}
	req = httptest.NewRequest(http.MethodGet, "http://app.local/auth/me", nil)
	req.AddCookie(sessionCookieVal)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "founder@acme.internal") {
		t.Fatalf("GET /auth/me = %d body=%s", rec.Code, rec.Body.String())
	}
}


package center

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestWebSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	open := func() *Server {
		t.Helper()
		store, err := Open(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return New(store, "admin-password", "view-password")
	}
	s := open()
	defer func() { s.Store.Close() }()
	call := func(method, path, body, token, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://center.example"+path, strings.NewReader(body))
		r.Header.Set("X-PTO-Request", "1")
		r.Header.Set("Origin", origin)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		s.AdminHandler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, want)
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("WWW-Authenticate") != "" {
			t.Fatal("unexpected browser cache or authentication challenge")
		}
		return w
	}
	login := func(body string) string {
		t.Helper()
		res := call("POST", "/api/login", body, "", "https://center.example", 200)
		var out struct{ Token string }
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || !p.Digest.MatchString(out.Token) {
			t.Fatal("missing session token")
		}
		return out.Token
	}
	const admin = `{"username":"admin","password":"admin-password"}`
	const viewer = `{"username":"viewer","password":"view-password"}`
	if !strings.Contains(call("GET", "/", "", "", "", 200).Body.String(), `id="login-form"`) {
		t.Fatal("anonymous entry lacks login form")
	}
	call("GET", "/api/state", "", "", "", 401)
	call("POST", "/api/login", admin, "", "https://center.example:8444", 403)
	call("POST", "/api/login", `{"username":"admin","password":"wrong"}`, "", "", 401)
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(admin))
	w := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatal("login accepted a simple form submission")
	}
	a, v := login(admin), login(viewer)
	var count int
	if err := s.Store.db.QueryRow("SELECT COUNT(*) FROM web_sessions WHERE digest IN (?,?)", a, v).Scan(&count); err != nil || count != 0 {
		t.Fatal("database retained a usable session token", err)
	}
	if err := s.Store.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	for role, token := range map[string]string{"admin": a, "viewer": v} {
		res := call("GET", "/api/state", "", token, "", 200)
		var state struct{ Role string }
		if err := json.Unmarshal(res.Body.Bytes(), &state); err != nil || state.Role != role {
			t.Fatalf("wrong role after reopening center for %s", role)
		}
	}
	call("POST", "/api/invite", `{"name":"hidden"}`, v, "", 403)
	call("GET", "/tool-release.yml", "", v, "", 200)
	call("POST", "/api/logout", "", a, "https://other.example", 403)
	call("GET", "/api/version", "", a, "", 200)
	call("POST", "/api/logout", "", a, "", 204)
	call("GET", "/api/version", "", a, "", 401)
	call("GET", "/api/version", "", v, "", 200)
	s.Viewer = "rotated-password"
	call("GET", "/api/version", "", v, "", 401)
	a = login(admin)
	if _, err := s.Store.db.Exec("UPDATE web_sessions SET expires=0 WHERE role='admin'"); err != nil {
		t.Fatal(err)
	}
	call("GET", "/api/version", "", a, "", 401)
	_ = login(admin)
	if err := s.Store.db.QueryRow("SELECT COUNT(*) FROM web_sessions WHERE expires=0").Scan(&count); err != nil || count != 0 {
		t.Fatal("expired sessions retained after new login", err)
	}
}

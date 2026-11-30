package center

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

const webSessionLifetime = 8 * time.Hour

func (s *Server) password(role string) string {
	switch role {
	case "admin":
		return s.Admin
	case "viewer":
		return s.Viewer
	}
	return ""
}

func (s *Server) validPassword(role, password string) bool {
	want := s.password(role)
	return want != "" && equal(password, want)
}

// Binding the lookup to the current role credential invalidates its sessions on rotation.
func (s *Server) sessionDigest(role, token string) string {
	password := s.password(role)
	if password == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte(role + ":" + token))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(w, r, &in, 4096); err != nil {
		problem(w, http.StatusBadRequest, errors.New("登录请求格式无效"))
		return
	}
	if !s.validPassword(in.Username, in.Password) {
		problem(w, http.StatusUnauthorized, errors.New("账号或密码错误"))
		return
	}
	now := time.Now()
	token := Token()
	ctx := r.Context()
	_, err := s.Store.db.ExecContext(ctx, "DELETE FROM web_sessions WHERE expires<=?", now.Unix())
	if err == nil {
		_, err = s.Store.db.ExecContext(ctx, "INSERT INTO web_sessions(digest,role,expires) VALUES(?,?,?)",
			s.sessionDigest(in.Username, token), in.Username, now.Add(webSessionLifetime).Unix())
	}
	if err != nil {
		problem(w, http.StatusInternalServerError, errors.New("无法建立登录会话"))
		return
	}
	respond(w, http.StatusOK, map[string]string{"token": token})
}

func (s *Server) webRole(ctx context.Context, token string) (string, error) {
	if !p.Digest.MatchString(token) {
		return "", nil
	}
	var role string
	err := s.Store.db.QueryRowContext(ctx, `SELECT role FROM web_sessions WHERE expires > ?
		AND ((role='admin' AND digest=?) OR (role='viewer' AND digest=?))`,
		time.Now().Unix(), s.sessionDigest("admin", token), s.sessionDigest("viewer", token)).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

func validWebPost(r *http.Request) bool {
	scheme := "https"
	if r.TLS == nil {
		scheme = "http"
	}
	origin := r.Header.Get("Origin")
	return r.Header.Get("X-PTO-Request") == "1" && (origin == "" || origin == scheme+"://"+r.Host)
}

func webBearer(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return token
}

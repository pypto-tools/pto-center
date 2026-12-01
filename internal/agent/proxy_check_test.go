package agent

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestProxyCheckHTTPOutcomes(t *testing.T) {
	var followed atomic.Int32
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/google":
			w.WriteHeader(http.StatusNoContent)
		case "/login":
			http.Redirect(w, r, "/unexpected", http.StatusFound)
		case "/unexpected":
			followed.Add(1)
		case "/slow":
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer site.Close()
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	untrusted := proxyCheckClient("")
	defer untrusted.CloseIdleConnections()
	if untrusted.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("direct check inherited a service proxy")
	}
	if result := checkProxySite(context.Background(), untrusted, "test", "GET", site.URL, 200); result.Problem != "TLS 证书校验失败" {
		t.Fatal(result)
	}
	client := proxyCheckClient("")
	defer client.CloseIdleConnections()
	client.Transport.(*http.Transport).TLSClientConfig = site.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	for _, tc := range []struct {
		method, path string
		want, actual int
		ok           bool
	}{
		{"HEAD", "/", 200, 200, true}, {"GET", "/google", 204, 204, true},
		{"GET", "/", 204, 200, false}, {"GET", "/login", 200, 302, false},
	} {
		result := checkProxySite(context.Background(), client, "test", tc.method, site.URL+tc.path, tc.want)
		if result.HTTPStatus != tc.actual || (result.Problem == "") != tc.ok || result.ElapsedMS < 0 {
			t.Fatalf("%s: %+v", tc.path, result)
		}
	}
	if followed.Load() != 0 {
		t.Fatal("followed redirect outside the test target")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if result := checkProxySite(ctx, client, "test", "GET", site.URL+"/slow", 200); result.Problem != "连接超时" {
		t.Fatal(result)
	}
}

func TestProxyCheckSuccessfulTunnel(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer origin.Close()
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			var tunnels atomic.Int32
			proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "CONNECT" || r.Host != origin.Listener.Addr().String() {
					http.Error(w, "unexpected origin", http.StatusForbidden)
					return
				}
				upstream, err := net.DialTimeout("tcp", origin.Listener.Addr().String(), time.Second)
				if err != nil {
					t.Error(err)
					return
				}
				defer upstream.Close()
				conn, buffered, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				upstream.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					t.Error(err)
					return
				}
				tunnels.Add(1)
				go io.Copy(upstream, buffered)
				io.Copy(conn, upstream)
			}))
			if scheme == "https" {
				proxy.StartTLS()
			} else {
				proxy.Start()
			}
			defer proxy.Close()
			client := proxyCheckClient(p.UpdateProxy(proxy.URL))
			defer client.CloseIdleConnections()
			client.Transport.(*http.Transport).TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			res := checkProxySite(ctx, client, "test", "GET", origin.URL, 204)
			if res.HTTPStatus != 204 || res.Problem != "" || tunnels.Load() != 1 {
				t.Fatal(res, tunnels.Load())
			}
		})
	}
}

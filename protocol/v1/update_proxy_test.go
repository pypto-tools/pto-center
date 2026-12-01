package protocol

import (
	"slices"
	"testing"
)

func TestUpdateProxyEndpoints(t *testing.T) {
	for _, addr := range []UpdateProxy{"", "http://127.0.0.1:7890", "https://proxy.netbird.cloud", "http://[::1]:3128/", "http://proxy"} {
		if err := addr.Validate(); err != nil {
			t.Fatalf("%q: %v", addr, err)
		}
	}
	for _, addr := range []UpdateProxy{"127.0.0.1:7890", "file:///tmp/proxy", "http://a:b@example.com", "http://a.b/path", "http://a?", "http://a#", "http://a:", "http://a:65536", "http://a:0", "http://[xyz]", "http://proxy\nFOO=bar", "http://proxy%0a.test", "http://foo..bar"} {
		if addr.Validate() == nil {
			t.Errorf("accepted %q", addr)
		}
	}
	if env := UpdateProxy("").Environment(); len(env) != 0 {
		t.Fatal(env)
	}
	addr := UpdateProxy("http://proxy:7890")
	if env := addr.Environment(); !slices.Equal(env, []string{"http_proxy=http://proxy:7890", "https_proxy=http://proxy:7890", "HTTP_PROXY=http://proxy:7890", "HTTPS_PROXY=http://proxy:7890"}) {
		t.Fatal(env)
	}
}

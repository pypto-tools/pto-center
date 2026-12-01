// Package executorclient connects to a socket-activated node component on this host.
package executorclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func Client(socket string, timeout time.Duration) *http.Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Read the live process, including after socket activation. Older executors
// answer 204 without a version header.
func Version(ctx context.Context, socket string) (string, error) {
	client := Client(socket, 3*time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/ready", nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	version := res.Header.Get(p.ExecutorVersionHeader)
	if res.StatusCode != http.StatusNoContent || !p.Version.MatchString(version) {
		return "", errors.New("执行器尚未报告实际运行版本")
	}
	return version, nil
}

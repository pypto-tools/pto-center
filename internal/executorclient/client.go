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
	info, err := Ready(ctx, socket)
	return info.Version, err
}

type Info struct {
	Version           string
	SignedMaintenance bool
	IdleWait          bool
}

func Ready(ctx context.Context, socket string) (Info, error) {
	client := Client(socket, 3*time.Second)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/ready", nil)
	if err != nil {
		return Info{}, err
	}
	res, err := client.Do(req)
	if err != nil {
		return Info{}, err
	}
	defer res.Body.Close()
	version := res.Header.Get(p.ExecutorVersionHeader)
	if res.StatusCode != http.StatusNoContent || !p.Version.MatchString(version) {
		return Info{}, errors.New("执行器尚未报告实际运行版本")
	}
	return Info{Version: version, SignedMaintenance: res.Header.Get(p.SignedMaintenanceHeader) == "1",
		IdleWait: res.Header.Get(p.IdleWaitHeader) == "1"}, nil
}

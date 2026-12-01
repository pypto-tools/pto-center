package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"syscall"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type proxyConnectStatus int

func (s proxyConnectStatus) Error() string {
	switch s {
	case http.StatusForbidden:
		return "代理拒绝访问此站点"
	case http.StatusProxyAuthRequired:
		return "代理要求身份验证"
	default:
		return "代理未能建立 HTTPS 连接"
	}
}

func proxyCheckClient(endpoint p.UpdateProxy) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10,
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
			if resp.StatusCode != http.StatusOK {
				return proxyConnectStatus(resp.StatusCode)
			}
			return nil
		},
	}
	if endpoint != "" {
		// The frame reader validated the endpoint. Leave Proxy nil for an
		// explicit direct test, independently of the Agent service environment.
		proxy, _ := url.Parse(string(endpoint))
		transport.Proxy = http.ProxyURL(proxy)
	}
	return &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func checkUpdateProxy(ctx context.Context, request p.ProxyCheckRequest) p.ProxyCheckReport {
	ctx, cancel := context.WithTimeout(ctx, p.ProxyCheckTimeout)
	defer cancel()
	client := proxyCheckClient(request.Proxy)
	defer client.CloseIdleConnections()
	report := p.ProxyCheckReport{ID: request.ID, Sites: make([]p.ProxySiteResult, len(p.ProxyCheckSites))}
	var group sync.WaitGroup
	for i := range p.ProxyCheckSites {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			target := p.ProxyCheckSites[i]
			report.Sites[i] = checkProxySite(ctx, client, target.Name, target.Method, target.URL, target.ExpectedStatus)
		}(i)
	}
	group.Wait()
	return report
}

func checkProxySite(ctx context.Context, client *http.Client, name, method, address string, expected int) p.ProxySiteResult {
	result := p.ProxySiteResult{Site: name}
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		result.Problem = "测试地址无效"
		return result
	}
	start := time.Now()
	resp, err := client.Do(req)
	result.ElapsedMS = time.Since(start).Milliseconds()
	if err != nil {
		var tunnel proxyConnectStatus
		var cert *tls.CertificateVerificationError
		var dns *net.DNSError
		var op *net.OpError
		var networkError net.Error
		switch {
		case errors.As(err, &tunnel):
			result.HTTPStatus, result.Problem = int(tunnel), tunnel.Error()
		case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) ||
			(errors.As(err, &networkError) && networkError.Timeout()):
			result.Problem = "连接超时"
		case errors.As(err, &cert):
			result.Problem = "TLS 证书校验失败"
		case errors.As(err, &op) && op.Op == "proxyconnect":
			result.Problem = "无法连接代理"
		case errors.As(err, &dns):
			result.Problem = "域名解析失败"
		case errors.Is(err, syscall.ECONNREFUSED):
			result.Problem = "连接被拒绝"
		case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
			result.Problem = "网络不可达"
		case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			result.Problem = "连接被提前关闭"
		default:
			result.Problem = "未能建立 HTTPS 连接"
		}
		return result
	}
	resp.Body.Close()
	result.HTTPStatus = resp.StatusCode
	if resp.StatusCode != expected {
		result.Problem = fmt.Sprintf("预期 HTTP %d", expected)
	}
	return result
}

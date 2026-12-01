package protocol

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const UpdateProxyHeader = "X-PTO-Update-Proxy"

// UpdateProxy is an HTTP(S) endpoint on the target node's network. Its value
// can appear in inventory and task history, so it must never carry credentials.
type UpdateProxy string

var proxyHostname = regexp.MustCompile(`^(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)*[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.?$`)
var errProxyAddress = errors.New("请输入 HTTP 或 HTTPS 代理地址，仅含主机和可选端口，不含账号、密码、路径或查询参数")

func (p UpdateProxy) Validate() error {
	if p == "" {
		return nil
	}
	raw := string(p)
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || (u.Path != "" && u.Path != "/") || strings.ContainsAny(raw, "%?#") || strings.HasSuffix(u.Host, ":") {
		return errProxyAddress
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() {
			return errProxyAddress
		}
	} else if len(host) > 253 || !proxyHostname.MatchString(host) {
		return errProxyAddress
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return errProxyAddress
		}
	}
	return nil
}

func (p UpdateProxy) Environment() []string {
	if p == "" {
		return nil
	}
	address := string(p)
	return []string{"http_proxy=" + address, "https_proxy=" + address, "HTTP_PROXY=" + address, "HTTPS_PROXY=" + address}
}

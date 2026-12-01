package protocol

import "time"

const ProxyCheckHeader = "X-PTO-Proxy-Check"
const ProxyCheckTimeout = 8 * time.Second

// Both ends use the same ordered list. A console request selects a node and a
// proxy, while the Agent owns the outbound destinations and expected responses.
var ProxyCheckSites = [...]struct {
	Name, Method, URL string
	ExpectedStatus    int
}{
	{"GitHub", "HEAD", "https://github.com/", 200},
	{"Google", "GET", "https://www.google.com/generate_204", 204},
	{"npm", "GET", "https://registry.npmjs.org/-/ping", 200},
}

type ProxyCheckRequest struct {
	ID    string      `json:"id"`
	Proxy UpdateProxy `json:"proxy"`
}

type ProxySiteResult struct {
	Site       string `json:"site"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	ElapsedMS  int64  `json:"elapsedMs"`
	Problem    string `json:"problem,omitempty"`
}

type ProxyCheckReport struct {
	ID    string            `json:"id"`
	Sites []ProxySiteResult `json:"sites,omitempty"`
	Busy  bool              `json:"busy,omitempty"`
}

func (r ProxyCheckReport) ValidSites() bool {
	if len(r.Sites) != len(ProxyCheckSites) {
		return false
	}
	for i, result := range r.Sites {
		target := ProxyCheckSites[i]
		if result.Site != target.Name || result.ElapsedMS < 0 || len(result.Problem) > 256 ||
			(result.HTTPStatus != 0 && (result.HTTPStatus < 100 || result.HTTPStatus > 599)) ||
			(result.Problem == "" && result.HTTPStatus != target.ExpectedStatus) {
			return false
		}
	}
	return true
}

// A diagnostic is scoped to the live connection. Regular Task and Reply
// frames keep their original wire representation and journal semantics.
type NodeCommand struct {
	*Task
	ProxyCheck *ProxyCheckRequest `json:"proxyCheck,omitempty"`
}

type NodeResponse struct {
	*Reply
	ProxyCheck *ProxyCheckReport `json:"proxyCheck,omitempty"`
}

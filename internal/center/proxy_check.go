package center

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type nodePeer struct {
	registration int64
	proxy        bool // update proxy support is independent of proxy diagnostics
	cancel       context.CancelFunc
	wake         chan struct{}
	done         chan struct{}
	checks       chan *nodeProxyCall // nil for Agents without proxy diagnostics
	testing      sync.Mutex
}

type nodeProxyCall struct {
	ctx     context.Context
	request p.ProxyCheckRequest
	result  chan p.ProxyCheckReport
}

func (s *Server) testNodeProxy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string         `json:"name"`
		Registration int64          `json:"registration"`
		Proxy        *p.UpdateProxy `json:"proxy"`
	}
	if err := decode(w, r, &in, 2048); err != nil {
		problem(w, 400, err)
		return
	}
	if !p.Name.MatchString(in.Name) || in.Proxy == nil {
		problem(w, 400, errors.New("请选择主机并提供要测试的代理地址"))
		return
	}
	if err := in.Proxy.Validate(); err != nil {
		problem(w, 400, err)
		return
	}
	s.mu.Lock()
	peer := s.peers[in.Name]
	s.mu.Unlock()
	if peer == nil {
		problem(w, 409, errors.New("节点未在线，请在 Agent 连回 Center 后测试"))
		return
	}
	if in.Registration != 0 && peer.registration != in.Registration {
		problem(w, http.StatusConflict, errNodeReplaced)
		return
	}
	if peer.checks == nil {
		problem(w, 409, errors.New("此 Agent 尚不支持代理测试，请先升级 Agent"))
		return
	}
	if !peer.testing.TryLock() {
		problem(w, 409, errors.New("这台主机正在测试连接"))
		return
	}
	defer peer.testing.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), p.ProxyCheckTimeout+5*time.Second)
	defer cancel()
	call := &nodeProxyCall{ctx: ctx, request: p.ProxyCheckRequest{ID: Token(), Proxy: *in.Proxy}, result: make(chan p.ProxyCheckReport, 1)}
	select {
	case peer.checks <- call:
	default:
		problem(w, 409, errors.New("这台主机还有待处理的连接测试"))
		return
	}
	select {
	case <-ctx.Done():
		problem(w, 504, errors.New("等待 Agent 测试结果超时"))
	case <-peer.done:
		problem(w, 503, errors.New("测试期间 Agent 已离线，请在重连后重试"))
	case result := <-call.result:
		switch {
		case result.Busy:
			problem(w, 409, errors.New("这台主机正在测试连接"))
		case !result.ValidSites():
			problem(w, 502, errors.New("Agent 返回了无效的测试结果"))
		default:
			respond(w, 200, result.Sites)
		}
	}
}

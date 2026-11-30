package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func (a Agent) systemStep(ctx context.Context, t p.Task, key string) p.Result {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", a.ExecutorSocket)
	}}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: p.ExecutorRunLimit + p.ExecutorRecoveryLimit + time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://localhost/tasks/"+t.ID, nil)
	if err != nil {
		return p.Result{Status: "failed", Summary: "系统任务 ID 无效"}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-PTO-Task-Digest", t.Fingerprint())
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ECONNREFUSED) {
			return p.Result{Status: "failed", Summary: "无法连接本机 root 执行器，请检查 pto-executor.socket 及其权限"}
		}
		return p.Result{Status: "unknown", Summary: "无法取得本机 root 执行器回执，请检查 pto-executor.socket 和服务日志"}
	}
	defer resp.Body.Close()
	var res p.Result
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&res) != nil || !p.Final(res.Status) {
		return p.Result{Status: "unknown", Summary: "本机 root 执行器回执无效，请核对服务状态"}
	}
	return res
}

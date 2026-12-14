package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/pypto-tools/pto-center/internal/executorclient"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func (a Agent) systemStep(ctx context.Context, t p.Task, key string) p.Result {
	socket := a.ExecutorSocket
	if t.Tool == p.ExecutorTool {
		socket = a.UpdaterSocket
	}
	client := executorclient.Client(socket, p.ExecutorRunLimit+p.ExecutorRecoveryLimit+time.Minute)
	defer client.CloseIdleConnections()
	if t.UpdateProxy != "" || t.Adoption != nil {
		readyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		check, err := http.NewRequestWithContext(readyCtx, http.MethodGet, "http://localhost/ready", nil)
		if err != nil {
			return p.Result{Status: "failed", Summary: "无法检查本机执行器"}
		}
		resp, err := client.Do(check)
		if err != nil {
			return p.Result{Status: "failed", Summary: "无法连接本机 root 执行器以检查任务支持"}
		}
		resp.Body.Close()
		if t.Adoption != nil && (resp.StatusCode != http.StatusNoContent || resp.Header.Get(p.IdleWaitHeader) != "1") {
			return p.Result{Status: "failed", Summary: "请先升级支持接管与等待空闲的 root 执行器"}
		}
		if t.UpdateProxy != "" && (resp.StatusCode != http.StatusNoContent || resp.Header.Get(p.UpdateProxyHeader) != "1") {
			return p.Result{Status: "failed", Summary: "请先升级本机 root 执行器，再执行使用更新代理的系统任务"}
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://localhost/tasks/"+t.ID, nil)
	if err != nil {
		return p.Result{Status: "failed", Summary: "系统任务 ID 无效"}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-PTO-Task-Digest", t.Fingerprint())
	result, err := postSystemTask(client, req)
	if t.Tool == p.ExecutorTool && (err != nil || result.Status == "unknown") && !errors.Is(err, os.ErrPermission) {
		// A restarting updater may already have committed the switch. Retrieve
		// its receipt with the same task ID across the systemd restart delay.
		for _, delay := range []time.Duration{time.Second, 4 * time.Second, 8 * time.Second} {
			select {
			case <-ctx.Done():
				return p.Result{Status: "unknown", Summary: "执行器升级连接中断，等待重新连接后核对运行版本"}
			case <-time.After(delay):
			}
			if result, err = postSystemTask(client, req); err == nil && result.Status != "unknown" {
				return result
			}
		}
		if err == nil {
			return result
		}
		return p.Result{Status: "unknown", Summary: "尚未取得升级回执，请检查 pto-executor-update.service 日志和执行器运行版本"}
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ECONNREFUSED) {
		return p.Result{Status: "failed", Summary: "无法连接本机 root 执行器，请检查其 Unix 套接字及权限"}
	}
	if err != nil {
		return p.Result{Status: "unknown", Summary: "无法取得本机 root 执行器回执，请核对服务日志"}
	}
	return result
}

func postSystemTask(client *http.Client, req *http.Request) (p.Result, error) {
	resp, err := client.Do(req.Clone(req.Context()))
	if err != nil {
		return p.Result{}, err
	}
	defer resp.Body.Close()
	var res p.Result
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&res) != nil ||
		(!p.Final(res.Status) && res.Status != p.WaitingIdle) {
		return p.Result{}, errors.New("本机 root 执行器回执无效")
	}
	return res, nil
}

func (a Agent) handleExecutor(ctx context.Context, key string, t p.Task, emit func(p.Result) error) p.Reply {
	reply := p.Reply{ID: t.ID}
	if !p.Digest.MatchString(t.Bundle) || !p.Version.MatchString(t.Version) || t.RepositorySigned || t.UpdateProxy != "" {
		reply.Result = p.Result{Status: "failed", Summary: "无效的平台执行器任务"}
		return reply
	}
	switch t.Action {
	case "probe":
		reply.Result = p.Result{Status: "succeeded", Summary: "已读取本机执行器版本"}
	case "update", "rollback":
		if !t.RequiresExecutor || a.UpdaterSocket == "" {
			reply.Result = p.Result{Status: "failed", Summary: "请先使用支持网页升级的安装包引导执行器"}
			return reply
		}
		if emit != nil {
			_ = emit(p.Result{Status: "progress", Summary: "等待本机升级单元验签、切换并回读执行器版本"})
		}
		// The independent updater owns the durable receipt. Redelivery uses
		// the identical task and cannot repeat an already completed switch.
		reply.Result = a.systemStep(ctx, t, key)
	default:
		reply.Result = p.Result{Status: "failed", Summary: "执行器操作无效"}
		return reply
	}
	inv := a.selfInventory()
	if inv.ExecutorVersion != "" {
		component := p.AgentInventory(inv.ExecutorVersion, inv.Platform, inv.ExecutorManaged)
		reply.Inventory = &component
	}
	if reply.Result.Status == "succeeded" || reply.Result.Status == "skipped" {
		if reply.Inventory == nil || t.Action != "probe" && reply.Inventory.Running != t.Version {
			reply.Result = p.Result{Status: "unknown", Summary: "未能从执行器进程核实目标运行版本"}
		}
	}
	return reply
}

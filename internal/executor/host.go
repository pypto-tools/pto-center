package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	f "github.com/pypto-tools/pto-center/internal/localfiles"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

var validUnit = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,120}(@[a-zA-Z0-9][a-zA-Z0-9_.-]{0,100})?\.service$`)

type Host struct {
	Directory      string
	NativeUnits    map[string]string
	Systemctl      func(context.Context, ...string) error
	UnitType       func(context.Context, string) (string, error)
	CheckProxyFile func(context.Context, string, string) error
}

// Native packages may provide a root-owned oneshot unit as part of host
// provisioning. Neither its name nor its command line comes from task params.
func (h Host) maintenance(ctx context.Context, journal string, t p.Task, r p.Release) p.Result {
	unit := "pto-maint-" + t.Tool + "-" + t.Action + "@" + t.ID + ".service"
	if h.UnitType == nil {
		return failure("failed", errors.New("缺少本机维护单元检查"))
	}
	typ, err := h.UnitType(ctx, unit)
	if err != nil || typ != "oneshot" {
		return failure("failed", fmt.Errorf("需要预置 Type=oneshot 的维护单元 %s", unit))
	}
	proxyFile := filepath.Join(journal, "requests", t.ID, "update-proxy.env")
	if t.UpdateProxy != "" {
		if err := t.UpdateProxy.Validate(); err != nil {
			return failure("failed", err)
		}
		if h.CheckProxyFile == nil {
			return failure("failed", errors.New("本机维护单元缺少更新代理支持"))
		}
		if err = h.CheckProxyFile(ctx, unit, proxyFile); err != nil {
			return failure("failed", err)
		}
	}
	dir, err := stageMaintenanceRequest(journal, t, r.Payload)
	if err != nil {
		return failure("failed", err)
	}
	if t.UpdateProxy != "" {
		// Only these four validated variables enter the root-owned EnvironmentFile.
		err = f.Create(proxyFile, []byte(strings.Join(t.UpdateProxy.Environment(), "\n")+"\n"), 0400)
	}
	if err != nil {
		os.RemoveAll(dir)
		return failure("failed", err)
	}
	if err = h.Systemctl(ctx, "start", unit); err != nil {
		return failure("unknown", fmt.Errorf("%s 未确认成功，输入已保留供核对：%w", unit, err))
	}
	if err = os.RemoveAll(dir); err != nil {
		return failure("unknown", err)
	}
	return p.Result{Status: "succeeded", Summary: "本机维护单元已完成 " + unit}
}

// Only the executor creates these inputs, from the task fetched directly from
// the Center and the independently verified release.
func stageMaintenanceRequest(journal string, t p.Task, payload []byte) (string, error) {
	base := filepath.Join(journal, "requests")
	if err := trustedDirectory(base, 0700); err != nil {
		return "", err
	}
	dir := filepath.Join(base, t.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	raw, err := json.Marshal(t)
	if err == nil {
		err = f.Create(filepath.Join(dir, "task.json"), raw, 0400)
	}
	if err == nil {
		err = f.Create(filepath.Join(dir, "payload"), payload, 0400)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func signedMaintenance(ctx context.Context, journal string, t p.Task, release p.Release) p.Result {
	dir, err := stageMaintenanceRequest(journal, t, release.Payload)
	if err != nil {
		return failure("failed", err)
	}
	defer os.RemoveAll(dir)
	program := filepath.Join(dir, "maintenance")
	if err = f.Create(program, release.MaintenanceProgram, 0500); err != nil {
		return failure("failed", err)
	}
	cmd, err := startMaintenanceProgram(ctx, program, t.UpdateProxy)
	if err != nil {
		return failure("failed", fmt.Errorf("签名维护程序启动失败：%w", err))
	}
	if err = cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || errors.As(err, &exit) && exit.ExitCode() < 0 {
			return failure("unknown", fmt.Errorf("签名维护程序中断，请核对本机状态：%w", err))
		}
		// Only an explicit pre-write refusal may be retried. Never forward
		// arbitrary process output or infer a wait from an exit code alone.
		raw, readErr := f.ReadLimit(filepath.Join(dir, "result.json"), 4096)
		var report p.Result
		if readErr == nil && json.Unmarshal(raw, &report) == nil && report.Summary != "" {
			switch report.Status {
			case "failed", "conflict", "unknown":
				return failure(report.Status, errors.New(report.Summary))
			case p.WaitingIdle:
				if exit != nil && exit.ExitCode() == 75 {
					return failure(p.WaitingIdle, errors.New(report.Summary))
				}
			}
		}
		return failure("failed", fmt.Errorf("签名维护程序执行失败：%w", err))
	}
	return p.Result{Status: "succeeded", Summary: "签名维护程序已完成 " + t.Action}
}

func startMaintenanceProgram(ctx context.Context, program string, proxy p.UpdateProxy) (*exec.Cmd, error) {
	program, err := filepath.Abs(program)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(program)
	for attempt := 0; ; attempt++ {
		cmd := exec.CommandContext(ctx, program)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "HOME=" + dir}, proxy.Environment()...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Start()
		if err == nil {
			return cmd, nil
		}
		// A concurrently forked child can briefly retain a writable descriptor.
		// ETXTBSY from Start means the program has never executed.
		if !errors.Is(err, syscall.ETXTBSY) || attempt >= 5 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(1<<attempt) * 10 * time.Millisecond):
		}
	}
}

// The install paths have trusted parents. All subdirectories are created and
// owned by the executor; service users only read releases and configuration.
func trustedDirectory(path string, mode os.FileMode) error {
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm()&0022 != 0 || (mode == 0700 && st.Mode().Perm()&0077 != 0) || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("untrusted service directory %s", path)
	}
	return nil
}

func activeRelease(dir string) (string, error) {
	target, err := os.Readlink(filepath.Join(dir, "current"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	digest, ok := strings.CutPrefix(target, "releases/")
	if !ok || !p.Digest.MatchString(digest) {
		return "", errors.New("invalid managed release link")
	}
	return target, nil
}

func switchRelease(dir, target string) error {
	if target == "" {
		if err := os.Remove(filepath.Join(dir, "current")); err != nil {
			return err
		}
		return f.SyncDir(dir)
	}
	staging, err := os.MkdirTemp(dir, ".switch-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	tmp := filepath.Join(staging, "link")
	if err = os.Symlink(target, tmp); err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(dir, "current")); err != nil {
		return err
	}
	return f.SyncDir(dir)
}

func stageRelease(dir string, t p.Task, payload []byte) error {
	releases := filepath.Join(dir, "releases")
	if err := trustedDirectory(releases, 0755); err != nil {
		return err
	}
	dest := filepath.Join(releases, t.Bundle)
	if _, err := os.Lstat(dest); err == nil {
		if err = trustedDirectory(dest, 0755); err != nil {
			return err
		}
		data, err := f.ReadLimit(filepath.Join(dest, "program"), p.MaxBundle)
		if err != nil || !bytes.Equal(data, payload) {
			return errors.New("已暂存的程序与签名包不一致")
		}
		version, err := f.ReadLimit(filepath.Join(dest, "version"), 128)
		if err != nil || string(version) != t.Version+"\n" {
			return errors.New("已暂存的版本记录不一致")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.MkdirTemp(releases, ".release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err = f.Create(filepath.Join(tmp, "program"), payload, 0755); err != nil {
		return err
	}
	if err = f.Create(filepath.Join(tmp, "version"), []byte(t.Version+"\n"), 0644); err != nil {
		return err
	}
	if err = os.Chmod(tmp, 0755); err != nil {
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return err
	}
	return f.SyncDir(releases)
}

// A release may add a schema or tighten an existing one. Validate the actual
// configuration before switching the program, even when rolling back.
func initialServiceConfig(path string, schema p.Values) ([]byte, error) {
	if schema == nil {
		return nil, nil
	}
	data, err := f.ReadLimit(path, p.MaxTaskBytes)
	if err == nil {
		var config p.Values
		if json.Unmarshal(data, &config) != nil || config == nil {
			return nil, errors.New("现有配置应为 JSON 对象")
		}
		if err = p.Validate(schema, config); err != nil {
			return nil, fmt.Errorf("现有配置与目标版本不兼容：%w", err)
		}
		return nil, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	defaults := schema["default"]
	if defaults == nil {
		defaults = p.Values{}
	}
	if err = p.Validate(schema, defaults); err != nil {
		return nil, errors.New("首次部署需要符合 Schema 的默认配置")
	}
	data, err = json.Marshal(defaults)
	if err != nil || len(data) > p.MaxTaskBytes {
		return nil, errors.New("默认配置过大或无法编码")
	}
	return data, nil
}

// The managed template waits three seconds before an automatic restart. An exit
// during this two-second startup window therefore cannot be hidden by a restart.
func (h Host) verifyStartup(ctx context.Context, unit string) error {
	if err := h.Systemctl(ctx, "is-active", "--quiet", unit); err != nil {
		return err
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return h.Systemctl(ctx, "is-active", "--quiet", unit)
	}
}

func (h Host) deploy(ctx context.Context, dir, unit, old string, t p.Task, r p.Release) p.Result {
	if t.Action == "install" && old != "" {
		return failure("conflict", errors.New("系统服务已有安装"))
	}
	if t.Action != "install" && old == "" {
		return failure("conflict", errors.New("缺少可供切换的已有安装"))
	}
	configPath := filepath.Join(dir, "config.json")
	initial, err := initialServiceConfig(configPath, r.Schema)
	if err != nil {
		return failure("failed", err)
	}
	if err := recordReleasePin(dir, t, old); err != nil {
		return failure("failed", err)
	}
	if err := stageRelease(dir, t, r.Payload); err != nil {
		return failure("failed", err)
	}
	if initial != nil {
		if err := f.Create(configPath, initial, 0644); err != nil {
			return failure("failed", err)
		}
	}
	if err := switchRelease(dir, "releases/"+t.Bundle); err != nil {
		return failure("unknown", err)
	}
	if old == "" {
		err = h.Systemctl(ctx, "enable", "--now", unit)
	} else {
		err = h.Systemctl(ctx, "restart", unit)
	}
	if err == nil {
		err = h.verifyStartup(ctx, unit)
	}
	if err != nil {
		// The previous immutable image stays on disk until we can recover it.
		recovery, cancel := context.WithTimeout(context.Background(), p.ExecutorRecoveryLimit)
		defer cancel()
		var restore error
		if old == "" {
			restore = h.Systemctl(recovery, "disable", "--now", unit)
		}
		if restore == nil {
			restore = switchRelease(dir, old)
		}
		if restore == nil && initial != nil {
			restore = os.Remove(configPath)
			if restore == nil {
				restore = f.SyncDir(dir)
			}
		}
		if restore == nil && old != "" {
			restore = h.Systemctl(recovery, "restart", unit)
			if restore == nil {
				restore = h.verifyStartup(recovery, unit)
			}
		}
		if restore != nil {
			return failure("unknown", fmt.Errorf("启动失败，恢复状态待核对：%v；%w", err, restore))
		}
		return failure("failed", fmt.Errorf("启动失败，已恢复先前安装状态：%w", err))
	}
	if old != "" && old != "releases/"+t.Bundle {
		if err := f.Replace(filepath.Join(dir, "previous"), []byte(strings.TrimPrefix(old, "releases/")), 0600); err != nil {
			return failure("unknown", err)
		}
	}
	return p.Result{Status: "succeeded", Summary: "已部署签名程序并启动 " + unit}
}

func (h Host) configure(ctx context.Context, dir, unit string, t p.Task, r p.Release) p.Result {
	path := filepath.Join(dir, "config.json")
	old, err := f.ReadLimit(path, p.MaxTaskBytes)
	if err != nil {
		return failure("failed", err)
	}
	var values p.Values
	if json.Unmarshal(old, &values) != nil || values == nil {
		return failure("failed", errors.New("现有配置应为 JSON 对象"))
	}
	version, err := f.ReadLimit(filepath.Join(dir, "current/version"), 128)
	if err != nil || string(version) != t.Version+"\n" {
		return failure("conflict", errors.New("已安装版本已变化"))
	}
	for field, value := range t.Values {
		before, found := values[field]
		expected, had := t.Expected[field]
		if !(found && p.Same(before, value)) && (had != found || !p.Same(before, expected)) {
			return failure("conflict", fmt.Errorf("%s 的本机值已变化", field))
		}
		values[field] = value
	}
	if err = p.Validate(r.Schema, values); err != nil {
		return failure("failed", err)
	}
	data, _ := json.Marshal(values)
	if len(data) > p.MaxTaskBytes {
		return failure("failed", errors.New("配置过大"))
	}
	if err = f.Replace(path, data, 0644); err != nil {
		return failure("unknown", err)
	}
	if err = h.Systemctl(ctx, "restart", unit); err != nil {
		recovery, cancel := context.WithTimeout(context.Background(), p.ExecutorRecoveryLimit)
		defer cancel()
		if restore := f.Replace(path, old, 0644); restore != nil {
			return failure("unknown", restore)
		}
		if restore := h.Systemctl(recovery, "restart", unit); restore != nil {
			return failure("unknown", restore)
		}
		return failure("failed", fmt.Errorf("应用失败，已恢复原配置：%w", err))
	}
	return p.Result{Status: "succeeded", Summary: "已写入配置并重启 " + unit}
}

func (h Host) apply(ctx context.Context, t p.Task, op string, r p.Release) p.Result {
	unit := "pto-managed@" + t.Tool + ".service"
	if verb, native := strings.CutSuffix(op, "-native"); native {
		unit = h.NativeUnits[t.Tool]
		if unit == "" {
			return failure("failed", errors.New("本机未登记此工具对应的原生 systemd 单元"))
		}
		op = verb
	} else {
		dir := filepath.Join(h.Directory, t.Tool)
		if err := trustedDirectory(dir, 0755); err != nil {
			return failure("failed", err)
		}
		old, err := activeRelease(dir)
		if err != nil {
			return failure("failed", err)
		}
		if op == "deploy" {
			return h.deploy(ctx, dir, unit, old, t, r)
		}
		if old == "" {
			return failure("failed", errors.New("本机尚未安装这个受管服务"))
		}
		if op == "configure" {
			return h.configure(ctx, dir, unit, t, r)
		}
	}
	switch op {
	case "restart", "reload", "start", "stop":
		if err := h.Systemctl(ctx, op, unit); err != nil {
			return failure("unknown", err)
		}
		return p.Result{Status: "succeeded", Summary: unit + " · " + op}
	default:
		return failure("failed", errors.New("不支持该系统操作"))
	}
}

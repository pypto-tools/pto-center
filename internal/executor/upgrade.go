// The bootstrap updater runs in its own systemd service. Its executable,
// socket and recovery trigger are outside the signed worker replacement set.
package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/pypto-tools/pto-center/internal/executorclient"
	f "github.com/pypto-tools/pto-center/internal/localfiles"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type Updater struct {
	server                     *Server
	base, units, state, socket string
	systemctl                  func(context.Context, ...string) error
	restart                    chan struct{}
}

func NewUpdater(s *Server, base, units, socket string) (*Updater, error) {
	dir := filepath.Join(s.journal, "update")
	if err := trustedDirectory(dir, 0700); err != nil {
		return nil, err
	}
	if err := trustedDirectory(filepath.Join(dir, "previous"), 0700); err != nil {
		return nil, err
	}
	if err := f.SyncDir(s.journal); err != nil {
		return nil, err
	}
	return &Updater{server: s, base: base, units: units, state: dir, socket: socket,
		systemctl: s.host.Systemctl, restart: make(chan struct{}, 1)}, nil
}

// RestartNeeded tells the independent systemd service to drain its HTTP
// requests and restart recovery even if no Agent reconnects to its socket.
func (u *Updater) RestartNeeded() <-chan struct{} { return u.restart }

func (u *Updater) retryRecovery(err error) p.Result {
	select {
	case u.restart <- struct{}{}:
	default:
	}
	return failure("unknown", err)
}

type upgradeIntent struct {
	ID, Hash, Previous, Target string
}

type upgradeFile struct {
	path  string
	mode  os.FileMode
	limit int64
}

func (u *Updater) files() []upgradeFile {
	files := []upgradeFile{{filepath.Join(u.base, "app", "pto-executor"), 0755, p.MaxAgentBinary}}
	for _, name := range p.ExecutorUnitNames() {
		files = append(files, upgradeFile{filepath.Join(u.units, name), 0644, p.MaxExecutorUnit})
	}
	return append(files, upgradeFile{filepath.Join(u.base, "config", "executor-installed.json"), 0600, 8192})
}

func (u *Updater) lock(ctx context.Context) (*os.File, error) {
	// The offline installer locks this same, root-owned directory.
	dir, err := os.Open(u.base)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			dir.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			dir.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func readUpgradeFile(file upgradeFile) ([]byte, error) {
	for _, path := range []string{filepath.Dir(file.path), file.path} {
		st, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Mode().Perm()&0022 != 0 ||
			(path == file.path && !st.Mode().IsRegular()) || (path != file.path && !st.IsDir()) {
			return nil, fmt.Errorf("执行器文件或目录的所有者、类型或权限异常：%s", path)
		}
	}
	return f.ReadLimit(file.path, file.limit)
}

func installedDigests(raw []byte) (map[string]string, error) {
	var digests map[string]string
	if err := json.Unmarshal(raw, &digests); err != nil || digests == nil {
		return nil, errors.New("执行器安装记录无效，请先完成节点引导")
	}
	return digests, nil
}

// Snapshot the exact installer-owned files before touching systemd. Local
// edits are surfaced rather than overwritten. A partially staged snapshot
// has no effect until the pending record is synced.
func (u *Updater) snapshot(files []upgradeFile, replacements map[string][]byte) error {
	manifest := files[len(files)-1]
	raw, err := readUpgradeFile(manifest)
	if err != nil {
		return err
	}
	digests, err := installedDigests(raw)
	if err != nil {
		return err
	}
	for _, file := range files {
		name := filepath.Base(file.path)
		data, err := readUpgradeFile(file)
		if err != nil {
			return err
		}
		if file.path != manifest.path {
			if digests[name] != p.Hash(data) {
				return fmt.Errorf("本机文件与安装记录不符：%s", name)
			}
			digests[name] = p.Hash(replacements[name])
		}
		if err = f.Replace(filepath.Join(u.state, "previous", name), data, 0600); err != nil {
			return err
		}
	}
	replacements[filepath.Base(manifest.path)], err = json.Marshal(digests)
	return err
}

func (u *Updater) activate(ctx context.Context, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := u.systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	// Clear a failed candidate's start limit before attempting the fallback.
	_ = u.systemctl(ctx, "reset-failed", "pto-executor.service", "pto-executor.socket")
	if err := u.systemctl(ctx, "start", "pto-executor.socket"); err != nil {
		return err
	}
	var last error
	for ctx.Err() == nil {
		running, err := executorclient.Version(ctx, u.socket)
		if err == nil {
			if running != version {
				return fmt.Errorf("执行器实际运行 %s，预期 %s", running, version)
			}
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("执行器启动验收超时：%w", errors.Join(ctx.Err(), last))
}

func (u *Updater) switchFiles(ctx context.Context, files []upgradeFile, replacements map[string][]byte, version string) error {
	// Stop the socket and worker together. The worker drains already accepted
	// system operations before systemd completes this stop transaction.
	if err := u.systemctl(ctx, "stop", "pto-executor.socket", "pto-executor.service"); err != nil {
		return err
	}
	for _, file := range files {
		name := filepath.Base(file.path)
		data := replacements[name]
		if len(data) == 0 {
			return fmt.Errorf("缺少执行器文件 %s", name)
		}
		if err := f.Replace(file.path, data, file.mode); err != nil {
			return err
		}
	}
	return u.activate(ctx, version)
}

func (u *Updater) prior(id, hash string) (*p.Result, error) {
	raw, err := f.ReadLimit(filepath.Join(u.state, id+".json"), 8192)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var prior receipt
	if json.Unmarshal(raw, &prior) != nil || prior.Hash != hash || !p.Final(prior.Result.Status) {
		return nil, errors.New("执行器升级回执与任务不符")
	}
	return &prior.Result, nil
}

func (u *Updater) clearPending() error {
	if err := os.Remove(filepath.Join(u.state, "pending.json")); err != nil {
		return err
	}
	return f.SyncDir(u.state)
}

func (u *Updater) record(id, hash string, result p.Result) error {
	raw, err := json.Marshal(receipt{Hash: hash, Result: result})
	if err != nil {
		return err
	}
	return f.Replace(filepath.Join(u.state, id+".json"), raw, 0600)
}

func (u *Updater) complete(intent upgradeIntent, result p.Result) error {
	if err := u.record(intent.ID, intent.Hash, result); err != nil {
		return err
	}
	return u.clearPending()
}

func (u *Updater) restore(intent upgradeIntent, cause error) (p.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), p.ExecutorRunLimit+p.ExecutorRecoveryLimit)
	defer cancel()
	files := u.files()
	// Check the entire backup before stopping the currently running worker.
	previous := make(map[string][]byte, len(files))
	for _, file := range files {
		name := filepath.Base(file.path)
		backup := upgradeFile{filepath.Join(u.state, "previous", name), 0600, file.limit}
		data, err := readUpgradeFile(backup)
		if err != nil {
			return p.Result{}, err
		}
		previous[name] = data
	}
	digests, err := installedDigests(previous["executor-installed.json"])
	if err != nil {
		return p.Result{}, err
	}
	for _, file := range files[:len(files)-1] {
		name := filepath.Base(file.path)
		if p.Hash(previous[name]) != digests[name] {
			return p.Result{}, fmt.Errorf("执行器恢复文件校验失败：%s", name)
		}
	}
	if err := u.switchFiles(ctx, files, previous, intent.Previous); err != nil {
		return p.Result{}, fmt.Errorf("%v；恢复 %s 未完成：%w", cause, intent.Previous, err)
	}
	result := failure("failed", fmt.Errorf("%v，已恢复 %s", cause, intent.Previous))
	return result, u.complete(intent, result)
}

func (u *Updater) recoverLocked() error {
	raw, err := f.ReadLimit(filepath.Join(u.state, "pending.json"), 8192)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var intent upgradeIntent
	if json.Unmarshal(raw, &intent) != nil || !p.Digest.MatchString(intent.ID) || !p.Digest.MatchString(intent.Hash) ||
		!p.Version.MatchString(intent.Previous) || !p.Version.MatchString(intent.Target) {
		return errors.New("执行器升级恢复记录无效")
	}
	prior, err := u.prior(intent.ID, intent.Hash)
	if err != nil {
		return err
	}
	if prior != nil {
		return u.clearPending()
	}
	_, err = u.restore(intent, errors.New("上次执行器升级中断"))
	return err
}

// Called on socket activation and at boot when the persistent path unit
// observes an unfinished transaction.
func (u *Updater) Recover(ctx context.Context) error {
	lock, err := u.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	return u.recoverLocked()
}

func (u *Updater) authorized(ctx context.Context, id, hash, key string) (p.Task, error) {
	a, err := u.server.authorizedTask(ctx, id, hash, key)
	if err != nil {
		return p.Task{}, err
	}
	t := a.Task
	if t.Tool != p.ExecutorTool || a.Publisher != nil || t.RepositorySigned || t.UpdateProxy != "" ||
		!p.Version.MatchString(t.Version) || (t.Action != "update" && t.Action != "rollback") {
		return p.Task{}, errors.New("需要平台执行器升级或回退任务")
	}
	return t, nil
}

func (u *Updater) apply(ctx context.Context, id, hash, key string) p.Result {
	fail := func(err error) p.Result { return failure("failed", err) }
	t, err := u.authorized(ctx, id, hash, key)
	if err != nil {
		return fail(err)
	}
	lock, err := u.lock(ctx)
	if err != nil {
		return fail(err)
	}
	defer lock.Close()
	if err = u.recoverLocked(); err != nil {
		return u.retryRecovery(err)
	}
	prior, err := u.prior(id, hash)
	if err != nil {
		return failure("unknown", err)
	}
	if prior != nil {
		return *prior
	}
	old, err := executorclient.Version(ctx, u.socket)
	if err != nil {
		return fail(err)
	}
	if reason := p.VersionActionProblem(old, t.Version, t.Action); reason != "" {
		return failure("conflict", errors.New(reason))
	}
	raw, err := u.server.get(ctx, "/bundles/"+t.Bundle, key, p.MaxAgentBundle)
	if err != nil {
		return fail(err)
	}
	var bundle p.Bundle
	if err = json.Unmarshal(raw, &bundle); err != nil {
		return fail(err)
	}
	tool, err := bundle.Verify(u.server.key)
	if err != nil {
		return fail(err)
	}
	if tool.Manifest.ID != p.ExecutorTool || tool.Digest != t.Bundle || tool.Version != t.Version {
		return fail(errors.New("签名包与执行器升级任务不符"))
	}
	if old == t.Version {
		result := p.Result{Status: "skipped", Summary: "执行器已运行目标版本 " + old}
		if err := u.record(id, hash, result); err != nil {
			return failure("unknown", err)
		}
		return result
	}
	image, err := bundle.Release.ExecutorImage(runtime.GOOS + "/" + runtime.GOARCH)
	if err != nil {
		return fail(err)
	}
	files := u.files()
	data := map[string][]byte{"pto-executor": image}
	for name, unit := range bundle.Release.ExecutorUnits {
		data[filepath.Base(name)] = unit
	}
	if err = u.snapshot(files, data); err != nil {
		return fail(err)
	}
	if _, err = u.authorized(ctx, id, hash, key); err != nil {
		return fail(err)
	}
	intent := upgradeIntent{ID: id, Hash: hash, Previous: old, Target: t.Version}
	marker, _ := json.Marshal(intent)
	if err = f.Replace(filepath.Join(u.state, "pending.json"), marker, 0600); err != nil {
		return u.retryRecovery(err)
	}
	// The durable intent transfers ownership to the independent root unit.
	op, cancel := context.WithTimeout(context.Background(), p.ExecutorRunLimit+p.ExecutorRecoveryLimit)
	defer cancel()
	if err = u.switchFiles(op, files, data, t.Version); err != nil {
		result, restoreErr := u.restore(intent, err)
		if restoreErr != nil {
			return u.retryRecovery(restoreErr)
		}
		return result
	}
	result := p.Result{Status: "succeeded", Summary: "执行器已启动并核实运行版本 " + t.Version}
	if err = u.complete(intent, result); err != nil {
		return u.retryRecovery(err)
	}
	return result
}

func (u *Updater) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	serveTask(w, r, u.apply)
}

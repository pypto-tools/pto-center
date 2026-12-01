package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pypto-tools/pto-center/internal/buildversion"
	"github.com/pypto-tools/pto-center/internal/executor"
	f "github.com/pypto-tools/pto-center/internal/localfiles"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

const config = "/home/pypto-tools/pto-agent/config"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildversion.Current())
		return
	}
	updating := len(os.Args) == 2 && os.Args[1] == "--update-service"
	if len(os.Args) != 1 && !updating {
		log.Fatal("unknown executor mode")
	}
	if err := run(updating); err != nil {
		log.Fatal(err)
	}
}

func checkPath(path string, directory bool) error {
	for current := path; ; current = filepath.Dir(current) {
		st, err := os.Lstat(current)
		if err != nil {
			return err
		}
		isDir := directory || current != path
		if (isDir && !st.IsDir()) || (!isDir && !st.Mode().IsRegular()) || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != 0 {
			return fmt.Errorf("执行器需要 root 管理的路径：%s", current)
		}
		if current == "/" {
			return nil
		}
	}
}

func run(updating bool) error {
	if os.Geteuid() != 0 || os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return errors.New("请通过 pto-executor.socket 以 root 启动")
	}
	fd := os.NewFile(3, "pto-executor.socket")
	listener, err := net.FileListener(fd)
	fd.Close()
	if err != nil {
		return err
	}
	defer listener.Close()
	socket := "/run/pto-executor.sock"
	if updating {
		socket = "/run/pto-executor-update.sock"
	}
	if listener.Addr().Network() != "unix" || listener.Addr().String() != socket {
		return errors.New("需要执行器本机 Unix 套接字")
	}
	for _, dir := range []string{"/opt", "/var/lib", config} {
		if err := checkPath(dir, true); err != nil {
			return err
		}
	}
	for _, name := range []string{"agent.env", "center-ca.pem", "release.pub", "executor-units.json"} {
		if err := checkPath(filepath.Join(config, name), false); err != nil {
			return err
		}
	}
	ca, err := os.ReadFile(filepath.Join(config, "center-ca.pem"))
	if err != nil {
		return err
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: x509.NewCertPool()}
	if !tlsConfig.RootCAs.AppendCertsFromPEM(ca) {
		return errors.New("invalid center CA")
	}
	key, err := f.Public(filepath.Join(config, "release.pub"))
	if err != nil {
		return err
	}
	raw, err := f.ReadLimit(filepath.Join(config, "executor-units.json"), 1<<16)
	if err != nil {
		return err
	}
	var units map[string]string
	if err = json.Unmarshal(raw, &units); err != nil {
		return err
	}
	host := executor.Host{Directory: "/opt/pto-managed", NativeUnits: units,
		UnitType: func(ctx context.Context, unit string) (string, error) {
			out, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=Type", "--value", unit).Output()
			return strings.TrimSpace(string(out)), err
		},
		CheckProxyFile: func(ctx context.Context, unit, path string) error {
			out, err := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--property=EnvironmentFiles", "--value", unit).Output()
			if err != nil || !slices.Contains(strings.Fields(string(out)), path) {
				return errors.New("维护单元未加载任务的更新代理配置，请安装新版执行器及配套 systemd 文件并执行 daemon-reload")
			}
			return nil
		},
		Systemctl: func(ctx context.Context, args ...string) error {
			cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
			cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "SYSTEMD_PAGER=cat"}
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("systemctl %s: %w", args[0], err)
			}
			return nil
		}}
	handler, err := executor.New(os.Getenv("NODE_NAME"), os.Getenv("CENTER_URL"), tlsConfig, key, "/var/lib/pto-executor", host)
	if err != nil {
		return err
	}
	var service http.Handler = handler
	var recovery <-chan struct{}
	if updating {
		base := filepath.Dir(config)
		for _, dir := range []string{filepath.Join(base, "app"), "/etc/systemd/system", "/etc/systemd/system/pto-maint-.service.d"} {
			if err := checkPath(dir, true); err != nil {
				return err
			}
		}
		updater, err := executor.NewUpdater(handler, base, "/etc/systemd/system", "/run/pto-executor.sock")
		if err != nil {
			return err
		}
		if err = updater.Recover(context.Background()); err != nil {
			return err
		}
		service = updater
		recovery = updater.RestartNeeded()
	}
	server := http.Server{Handler: service, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: p.ExecutorRunLimit + p.ExecutorRecoveryLimit + 30*time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- server.Serve(listener) }()
	select {
	case err := <-exited:
		return err
	case <-stop.Done():
	case <-recovery:
		err = errors.New("执行器仍有待恢复事务，重新启动升级单元")
	}
	// Let in-flight operations record their receipt before systemd takes over.
	drain, done := context.WithTimeout(context.Background(), p.ExecutorRunLimit+p.ExecutorRecoveryLimit+45*time.Second)
	defer done()
	return errors.Join(err, server.Shutdown(drain))
}

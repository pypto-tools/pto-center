"""Entry point of the per-Center Agent installer built by package-agent-installer.py."""
import argparse
import fcntl
import getpass
import grp
import hashlib
import http.client
import json
import os
import platform
import pwd
import re
import secrets
import shutil
import socket
import ssl
import stat
import subprocess
import sys
import tempfile
import warnings
import zipfile
from pathlib import Path
from urllib.parse import urlsplit


BASE = Path("/home/pypto-tools/pto-agent")
UNIT = Path("/etc/systemd/system/pto-agent.service")
EXECUTOR_PENDING = Path("/var/lib/pto-executor/update/pending.json")
SERVICE = "pto-agent"
TOKEN = re.compile(rb"[a-f0-9]{64}")


def request(center, tls, method, path, data=None):
    url = urlsplit(center)
    conn = http.client.HTTPSConnection(url.hostname, url.port or 443, context=tls, timeout=10)
    try:
        body = json.dumps(data).encode() if data is not None else None
        conn.request(method, path, body=body, headers={"Content-Type": "application/json"})
        return conn.getresponse().status
    finally:
        conn.close()


def read_invite(path):
    if path is None:
        if not sys.stdin.isatty():
            raise ValueError("请在终端输入注册码，或使用 --invite-file 指定注册码文件")
        with warnings.catch_warnings():
            warnings.simplefilter("error", getpass.GetPassWarning)
            value = getpass.getpass("粘贴本节点的一次性注册码（输入隐藏）：").strip().encode()
    else:
        with path.open("rb") as source:
            value = source.read(128).strip()
            if source.read(1):
                raise ValueError("注册码文件过长")
    if not TOKEN.fullmatch(value):
        raise ValueError("注册码应为 Center 为该节点生成的 64 位小写十六进制字符串")
    return value.decode("ascii")


def verify_executor(expected_version=None):
    conn = http.client.HTTPConnection("localhost", timeout=15)
    try:
        conn.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        conn.sock.settimeout(conn.timeout)
        conn.sock.connect("/run/pto-executor.sock")
        conn.request("GET", "/ready")
        response = conn.getresponse()
        if response.status != 204:
            raise ValueError("执行器未通过启动检查，请查看 pto-executor.service 日志")
        if expected_version and response.getheader("X-PTO-Executor-Version") != expected_version:
            raise ValueError(f"执行器进程未报告安装包版本 {expected_version}，请查看 pto-executor.service 日志")
    except (OSError, http.client.HTTPException) as err:
        raise ValueError(f"执行器启动检查失败，请查看 pto-executor.service 日志：{err}") from err
    finally:
        conn.close()


def directory(path, uid=None, gid=None, mode=0o755):
    try:
        path.mkdir(mode=mode)
    except FileExistsError:
        pass
    else:
        if uid is not None:
            os.chown(path, uid, gid)
        path.chmod(mode)
    info = path.lstat()
    owner = os.geteuid() if uid is None else uid
    if (not stat.S_ISDIR(info.st_mode) or info.st_uid != owner or info.st_mode & 0o022
            or (mode == 0o700 and (info.st_mode & 0o777 != mode or info.st_gid != gid))):
        raise ValueError(f"请检查目录的所有者及权限：{path}")


def write_new(path, data, mode, uid=None, gid=None):
    # Publish complete files without replacing an existing identity. Sync the
    # credential before the Center can consume its one-use invitation.
    with tempfile.NamedTemporaryFile(dir=path.parent) as tmp:
        tmp.write(data)
        tmp.flush()
        if uid is not None:
            os.fchown(tmp.fileno(), uid, gid)
        os.fchmod(tmp.fileno(), mode)
        os.fsync(tmp.fileno())
        os.link(tmp.name, path, follow_symlinks=False)
        fd = os.open(str(path.parent), os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


def replace_file(path, data, mode):
    fd, name = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as dest:
            dest.write(data)
            dest.flush()
            os.fchmod(dest.fileno(), mode)
            os.fsync(dest.fileno())
        os.replace(name, path)
        directory_fd = os.open(path.parent, os.O_DIRECTORY | os.O_RDONLY)
        try:
            os.fsync(directory_fd)
        finally:
            os.close(directory_fd)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def existing_credential(path, uid):
    try:
        fd = os.open(str(path), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, "rb") as src:
        info = os.fstat(src.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_uid != uid or info.st_mode & 0o077:
            raise ValueError(f"节点凭据的所有者或权限异常：{path}")
        key = src.read(65)
        if not TOKEN.fullmatch(key):
            raise ValueError(f"已有节点凭据格式异常，请检查 {path}")
        return key


def account():
    try:
        group = grp.getgrnam(SERVICE)
    except KeyError:
        subprocess.run(["groupadd", "--system", SERVICE], check=True)
        group = grp.getgrnam(SERVICE)
    try:
        user = pwd.getpwnam(SERVICE)
    except KeyError:
        subprocess.run(["useradd", "--system", "--gid", SERVICE, "--no-create-home",
                        "--home-dir", str(BASE), "--shell", shutil.which("nologin") or "/bin/false", SERVICE], check=True)
        user = pwd.getpwnam(SERVICE)
    if not user.pw_uid or not group.gr_gid or user.pw_gid != group.gr_gid:
        raise ValueError("pto-agent 应使用独立的非 root 服务账号及同名主组")
    return user.pw_uid, group.gr_gid


def install(profile, assets, arch, node, invite_file, tls, add_executor=False):
    directory(BASE.parent)
    directory(BASE)
    lock = os.open(str(BASE), os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX)
        provision(profile, assets, arch, node, invite_file, tls, add_executor)
    finally:
        os.close(lock)


def provision(profile, assets, arch, node, invite_file, tls, add_executor):
    center = profile["center"]
    if "pto-executor-" + arch in assets and os.path.lexists(EXECUTOR_PENDING):
        raise ValueError("上次执行器网页升级尚待恢复，请启动 pto-executor-update.service 并核对结果后重试")
    config, state = BASE / "config", BASE / "state"
    for parent in (config, BASE / "app"):
        directory(parent)
    env_file = config / "agent.env"
    files = {env_file: (f"NODE_NAME={node}\nCENTER_URL={center}\n".encode(), 0o644),
             config / "center-ca.pem": (assets["center-ca.pem"], 0o644),
             config / "release.pub": (assets["release.pub"], 0o644),
             BASE / "app/pto-agent": (assets["pto-agent-" + arch], 0o755),
             UNIT: (assets["pto-agent.service"], 0o644)}
    has_executor = "pto-executor-" + arch in assets
    executor_files = {}
    previous = {}
    manifest = config / "executor-installed.json"
    replacements = set()
    if add_executor:
        if not has_executor or not all(path.is_file() for path in files):
            raise ValueError("加装需要含执行器的安装包和已有的标准 Agent 安装")
        # Existing supervisors and managed worker versions are upgraded separately.
        program = BASE / "app/pto-agent"
        info = program.lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022:
            raise ValueError("已有 Agent 基础程序权限异常")
        del files[program]
    if has_executor:
        executor_files[BASE / "app/pto-executor"] = (assets["pto-executor-" + arch], 0o755)
        for unit in ("pto-executor.socket", "pto-executor.service", "pto-managed@.service"):
            executor_files[UNIT.parent / unit] = (assets[unit], 0o644)
        if "80-pto-update-proxy.conf" in assets:
            dropin = UNIT.parent / "pto-maint-.service.d"
            directory(dropin)
            executor_files[dropin / "80-pto-update-proxy.conf"] = (assets["80-pto-update-proxy.conf"], 0o644)
        if "pto-executor-update.socket" in assets:
            # The independently installed bootstrap stays runnable while the
            # managed executor executable and systemd units are being replaced.
            executor_files[BASE / "app/pto-executor-updater"] = (assets["pto-executor-" + arch], 0o755)
            for unit in ("pto-executor-update.socket", "pto-executor-update.path", "pto-executor-update.service"):
                executor_files[UNIT.parent / unit] = (assets[unit], 0o644)
        files.update(executor_files)
        mapping = config / "executor-units.json"
        if not add_executor or not mapping.exists():
            files[mapping] = (assets["executor-units.json"], 0o644)
        elif mapping.is_symlink() or not mapping.is_file() or mapping.stat().st_uid != os.geteuid() or mapping.stat().st_mode & 0o022:
            raise ValueError(f"请检查原生服务映射的权限：{mapping}")
        if manifest.is_symlink() or (manifest.exists() and (not manifest.is_file() or manifest.stat().st_uid != os.geteuid()
                or manifest.stat().st_mode & 0o077 or manifest.stat().st_size > 4096)):
            raise ValueError(f"请检查执行器安装记录：{manifest}")
        if manifest.exists():
            previous = json.loads(manifest.read_bytes())
            if not isinstance(previous, dict):
                raise ValueError(f"执行器安装记录格式异常：{manifest}")
    # Check every existing file before writing any of them or contacting /enroll.
    for path, (data, mode) in files.items():
        try:
            info = path.lstat()
        except FileNotFoundError:
            continue
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022
                or (mode == 0o755 and not info.st_mode & 0o111)):
            raise ValueError(f"已有安装文件权限异常：{path}")
        current = path.read_bytes()
        if current != data:
            if add_executor and path in executor_files and previous.get(path.name) == hashlib.sha256(current).hexdigest():
                replacements.add(path)
                continue
            raise ValueError(f"已有配置或安装文件不同：{path}。请核对节点名、中心、基础版本或服务单元")
    if not env_file.exists() and (state.is_symlink() or (state.exists() and any(state.iterdir()))):
        raise ValueError("存在未绑定配置的 Agent 状态目录，请核对其节点身份")
    uid, gid = account()
    directory(state, uid, gid, 0o700)
    credential = state / "credential"
    key = existing_credential(credential, uid)
    if add_executor and key is None:
        raise ValueError("已有 Agent 节点凭据缺失")
    receipt = config / "enrolled.sha256"
    fingerprint = hashlib.sha256(key).hexdigest().encode() if key else None
    if receipt.is_symlink() or (receipt.exists() and (not receipt.is_file() or receipt.stat().st_uid != os.geteuid()
            or receipt.stat().st_mode & 0o022 or receipt.read_bytes() != fingerprint)):
        raise ValueError("本机的注册记录与节点凭据不匹配，请核对状态目录")

    # Older manual installations may still have an invitation beside agent.env.
    old_invite = config / "invite"
    if old_invite.is_symlink() or (old_invite.exists() and not old_invite.is_file()):
        raise ValueError(f"已有注册码路径应为常规文件：{old_invite}")
    invite = None
    if not add_executor and not receipt.exists():
        invite = read_invite(invite_file or (old_invite if old_invite.is_file() else None))
    # Until /enroll accepts the pair, keep a recoverable key for this specific
    # Center and name. A typo must not bind the machine to the wrong node.
    binding = hashlib.sha256((center + "\n" + node).encode()).hexdigest()
    pending = config / ("pending-" + binding + ".key")
    if key is None:
        key = existing_credential(pending, os.geteuid())
        if key is None:
            key = secrets.token_hex(32).encode()
            write_new(pending, key, 0o600)
    if invite is not None:
        status = request(center, tls, "POST", "/enroll",
                         {"node": node, "invite": invite, "credential": key.decode("ascii")})
        if status == 403:
            raise ValueError("Center 拒绝注册，请核对节点名及该机的注册码。可用正确的注册码重跑")
        if status != 204:
            raise ValueError(f"Center 注册返回 HTTP {status}，请用同一节点名重试")
    for path, (data, mode) in files.items():
        if path in replacements:
            replace_file(path, data, mode)
        elif not path.exists():
            write_new(path, data, mode)
    installed_key = existing_credential(credential, uid)
    if installed_key is None:
        write_new(credential, key, 0o600, uid, gid)
    elif installed_key != key:
        raise ValueError("注册期间本机节点凭据发生了变化，请核对状态目录")
    if not receipt.exists() and not add_executor:
        write_new(receipt, hashlib.sha256(key).hexdigest().encode(), 0o600)
    if pending.exists():
        pending.unlink()
    subprocess.run(["systemctl", "daemon-reload"], check=True)
    if has_executor:
        installed = {path.name: hashlib.sha256(data).hexdigest() for path, (data, _) in executor_files.items()}
        subprocess.run(["systemctl", "enable", "--now", "pto-executor.socket"], check=True)
        if previous and previous.get("pto-executor.socket") != installed["pto-executor.socket"]:
            subprocess.run(["systemctl", "restart", "pto-executor.socket"], check=True)
        subprocess.run(["systemctl", "is-active", "--quiet", "pto-executor.socket"], check=True)
        if previous and installed != previous:
            subprocess.run(["systemctl", "try-restart", "pto-executor.service"], check=True)
        if "pto-executor-update.socket" in assets:
            subprocess.run(["systemctl", "enable", "--now", "pto-executor-update.socket", "pto-executor-update.path"], check=True)
            for unit in ("pto-executor-update.socket", "pto-executor-update.path"):
                if unit in previous and previous[unit] != installed[unit]:
                    subprocess.run(["systemctl", "restart", "--no-block", unit], check=True)
            if any(previous.get(name) != installed[name] for name in ("pto-executor-updater", "pto-executor-update.service")):
                subprocess.run(["systemctl", "try-restart", "--no-block", "pto-executor-update.service"], check=True)
        verify_executor(profile["version"] if "pto-executor-update.socket" in assets else None)
        if installed != previous:
            replace_file(manifest, json.dumps(installed, sort_keys=True).encode(), 0o600)
    if add_executor:
        print(f"{node} 的 root 执行器已就绪。请在 Center 核对 Agent 工作进程版本。")
        return
    subprocess.run(["systemctl", "enable", "--now", UNIT.name], check=True)
    subprocess.run(["systemctl", "is-active", "--quiet", UNIT.name], check=True)
    result = "Center 已确认注册" if invite is not None else "沿用本机已登记的节点凭据"
    print(f"{node}：{result}，服务已启动并设为开机自启。请在 Center「主机清单」核对在线状态与运行版本。")


def main():
    parser = argparse.ArgumentParser(description="将这台 Linux 服务器接入安装包指定的 PTO Center")
    parser.add_argument("--node", help="在 Center 登记的节点名")
    parser.add_argument("--invite-file", type=Path, help="从文件读取该节点的一次性注册码，默认在终端隐藏输入")
    parser.add_argument("--check", action="store_true", help="仅检查安装包、架构、systemd 和节点端口 TLS")
    parser.add_argument("--add-executor", action="store_true", help="为已接入的标准 Agent 加装 root 执行器")
    args = parser.parse_args()
    if args.add_executor and args.invite_file:
        parser.error("已接入节点加装执行器使用本机原有凭据")
    if not args.check and not re.fullmatch(r"[a-z][a-z0-9-]{0,62}", args.node or ""):
        parser.error("--node 应以小写字母开头，仅使用小写字母、数字或连字符，最多 63 个字符")
    arch = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(platform.machine())
    if sys.platform != "linux" or not arch:
        raise ValueError("支持 Linux x86_64（amd64）和 aarch64（arm64）")
    if not Path("/run/systemd/system").is_dir() or not shutil.which("systemctl"):
        raise ValueError("请在使用 systemd 的目标服务器上运行")
    with zipfile.ZipFile(sys.argv[0]) as package:
        profile = json.loads(package.read("profile.json"))
        assets = {}
        names = ["release.pub", "center-ca.pem", "pto-agent.service", "pto-agent-" + arch]
        if "pto-executor-" + arch in profile["sha256"]:
            names.extend(["pto-executor-" + arch, "pto-executor.socket", "pto-executor.service",
                          "pto-managed@.service", "executor-units.json"])
            if "80-pto-update-proxy.conf" in profile["sha256"]:
                names.append("80-pto-update-proxy.conf")
            if "pto-executor-update.socket" in profile["sha256"]:
                names.extend(["pto-executor-update.socket", "pto-executor-update.service", "pto-executor-update.path"])
        elif args.add_executor:
            raise ValueError("所选平台发行包未提供 root 执行器")
        for name in names:
            assets[name] = package.read(name)
            if hashlib.sha256(assets[name]).hexdigest() != profile["sha256"][name]:
                raise ValueError(f"安装包内的 {name} 校验失败")
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cadata=assets["center-ca.pem"].decode("ascii"))
    center = profile["center"]
    try:
        status = request(center, tls, "GET", "/connect")
    except (OSError, http.client.HTTPException) as err:
        raise ValueError(f"无法连接节点端口 {center}，请核对 NetBird 连通性和中心证书：{err}") from err
    if status != 403:
        raise ValueError(f"{center} 未返回 Agent 节点端口预期的认证响应，请核对节点地址")
    print(f"检查通过：linux/{arch}、基础版 {profile['version']}、中心节点端口 {center}", flush=True)
    if not args.check:
        if os.geteuid() != 0:
            raise ValueError("安装需要 root 权限，请使用 sudo 运行同一命令")
        install(profile, assets, arch, args.node, args.invite_file, tls, args.add_executor)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, EOFError, http.client.HTTPException, getpass.GetPassWarning,
            zipfile.BadZipFile, subprocess.CalledProcessError) as err:
        sys.exit(f"接入未完成：{err}")

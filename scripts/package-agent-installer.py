#!/usr/bin/env python3
"""Build a site-specific, offline Linux Agent installer from a signed release."""
import argparse
import hashlib
import io
import json
import os
import re
import ssl
import subprocess
import tarfile
import tempfile
import zipfile
from pathlib import Path
from urllib.parse import urlsplit


REPO = Path(__file__).resolve().parents[1]
# SHA-256 of the official Ed25519 PEM published in docs/running.md.
PUBLISHER = "b478b3f94184c63e488b806c57dc589a40b8c125e83c34b9d82df4bacd04dfc6"


def build(release, center, ca_path, output, native_units=None, publisher_sha256=None):
    url = urlsplit(center)
    if (url.scheme != "https" or not url.hostname or not re.fullmatch(r"[A-Za-z0-9.:\[\]-]+", url.netloc)
            or url.path not in ("", "/") or url.query or url.fragment or url.port == 0
            or not center.isascii() or any(c.isspace() for c in center)):
        raise ValueError("请填写 HTTPS 节点地址，例如 https://100.64.0.10:8081")
    ca = ca_path.read_bytes()
    cert = rb"-----BEGIN CERTIFICATE-----[A-Za-z0-9+/=\s]+-----END CERTIFICATE-----"
    if not ca.strip() or re.sub(cert, b"", ca).strip():
        raise ValueError("CA 文件只能包含公开的 PEM 证书")
    ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT).load_verify_locations(cadata=ca.decode("ascii"))

    # Verify the exact bytes used below, including when a release directory is being refreshed.
    pem = (release / "release.pem").read_bytes()
    expected = PUBLISHER if publisher_sha256 is None else publisher_sha256.lower()
    if not re.fullmatch(r"[0-9a-f]{64}", expected) or hashlib.sha256(pem).hexdigest() != expected:
        raise ValueError("平台发布公钥指纹不符")
    with tempfile.TemporaryDirectory() as verify:
        work = Path(verify)
        sums = (release / "SHA256SUMS").read_bytes()
        (work / "release.pem").write_bytes(pem)
        (work / "SHA256SUMS").write_bytes(sums)
        (work / "signature").write_bytes((release / "SHA256SUMS.sig").read_bytes())
        subprocess.run(["openssl", "pkeyutl", "-verify", "-pubin", "-inkey", "release.pem", "-rawin",
                        "-in", "SHA256SUMS", "-sigfile", "signature"], cwd=work, check=True)
    checksums = {name: digest for digest, name in (line.split() for line in sums.decode("ascii").splitlines())}

    def verified(name):
        data = (release / name).read_bytes()
        if hashlib.sha256(data).hexdigest() != checksums.get(name):
            raise ValueError(f"{name} 与签名校验清单不符")
        return data

    versions = [name[len("pto-center-"):-len("-linux-amd64.tar.gz")] for name in checksums
                if re.fullmatch(r"pto-center-v[0-9]+\.[0-9]+\.[0-9]+(?:[.-][0-9A-Za-z.-]+)?-linux-amd64\.tar\.gz", name)]
    if len(versions) != 1:
        raise ValueError("签名清单应当只含一个首装版本")
    version = versions[0]
    assets = {"release.pub": verified("release.pub"), "center-ca.pem": ca}
    executor_arches = []
    proxy_arches = []
    updater_arches = []
    for arch in ("amd64", "arm64"):
        archive = verified(f"pto-center-{version}-linux-{arch}.tar.gz")
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as tar:
            entries = [("bin/pto-agent", "pto-agent-" + arch), ("deploy/pto-agent.service", "pto-agent.service")]
            if "bin/pto-executor" in tar.getnames():
                executor_arches.append(arch)
                entries.append(("bin/pto-executor", "pto-executor-" + arch))
                entries.extend(("deploy/" + unit, unit) for unit in ("pto-executor.socket", "pto-executor.service", "pto-managed@.service"))
                dropin = "deploy/pto-maint-.service.d/80-pto-update-proxy.conf"
                if dropin in tar.getnames():
                    proxy_arches.append(arch)
                    entries.append((dropin, "80-pto-update-proxy.conf"))
                updater_units = ("pto-executor-update.socket", "pto-executor-update.service", "pto-executor-update.path")
                if any("deploy/" + unit in tar.getnames() for unit in updater_units):
                    if dropin not in tar.getnames() or not all("deploy/" + unit in tar.getnames() for unit in updater_units):
                        raise ValueError("执行器升级单元不完整")
                    updater_arches.append(arch)
                    entries.extend(("deploy/" + unit, unit) for unit in updater_units)
            for source, name in entries:
                member = tar.getmember(source)
                if not member.isfile():
                    raise ValueError(f"发布归档缺少常规文件 {source}")
                contents = tar.extractfile(member).read()
                if name in assets and assets[name] != contents:
                    raise ValueError(f"两个架构的 {name} 不一致")
                assets[name] = contents
    if updater_arches and updater_arches != ["amd64", "arm64"]:
        raise ValueError("两个架构都需要提供执行器升级单元")
    if executor_arches:
        if len(executor_arches) != 2:
            raise ValueError("两个架构都需要提供执行器")
        if proxy_arches and proxy_arches != executor_arches:
            raise ValueError("两个架构的维护单元更新代理文件不一致")
        units = json.loads(native_units.read_bytes()) if native_units else {}
        if (not isinstance(units, dict) or any(not re.fullmatch(r"[a-z][a-z0-9-]{0,62}", tool)
                or not isinstance(unit, str) or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]{0,120}(@[a-zA-Z0-9][a-zA-Z0-9_.-]{0,100})?\.service", unit)
                for tool, unit in units.items())):
            raise ValueError("原生服务映射必须是工具 ID 到固定 .service 名称的 JSON 对象")
        mapping = json.dumps(units, sort_keys=True).encode()
        if len(mapping) > 65536:
            raise ValueError("原生服务映射超过 64 KiB")
        assets["executor-units.json"] = mapping
    elif native_units:
        raise ValueError("所选平台发行包未提供 root 执行器")

    profile = {"center": "https://" + url.netloc, "version": version,
               "sha256": {name: hashlib.sha256(data).hexdigest() for name, data in assets.items()}}
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=output.parent) as tmp:
        tmp.write(b"#!/usr/bin/env python3\n")
        with zipfile.ZipFile(tmp, "w", compression=zipfile.ZIP_DEFLATED) as package:
            package.write(REPO / "deploy/install-agent.py", "__main__.py")
            package.writestr("profile.json", json.dumps(profile))
            for name, data in assets.items():
                package.writestr(name, data)
        tmp.flush()
        os.fchmod(tmp.fileno(), 0o755)
        os.link(tmp.name, output)
    print(f"{output}  ({version}, linux/amd64 + linux/arm64, {profile['center']})")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release-dir", type=Path, required=True, help="已下载的发行附件目录")
    parser.add_argument("--center", required=True, help="Agent 使用的 HTTPS 节点地址")
    parser.add_argument("--ca", type=Path, required=True, help="签发中心 HTTPS 证书的公开 CA")
    parser.add_argument("--out", type=Path, required=True, help="新安装包路径")
    parser.add_argument("--native-units", type=Path, help="原生服务重启/重载的工具到 systemd 单元映射（JSON）")
    parser.add_argument("--publisher-sha256", help="通过可信渠道获得的发布者公钥 PEM 的 SHA-256，默认为官方指纹")
    args = parser.parse_args()
    try:
        build(args.release_dir, args.center, args.ca, args.out, args.native_units, args.publisher_sha256)
    except (OSError, ValueError, KeyError, tarfile.TarError, subprocess.CalledProcessError) as err:
        parser.exit(1, f"打包失败：{err}\n")

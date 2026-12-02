"""Exercise offline onboarding in a temporary host layout."""
import hashlib
import importlib.util
import io
import json
import os
import secrets
import subprocess
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, Path(__file__).resolve().parents[1] / path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


installer = load("installer", "deploy/install-agent.py")
packager = load("packager", "scripts/package-agent-installer.py")


class Installation(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.base = self.root / "tools/pto-agent"
        self.code = self.root / "invite"
        self.code.write_text(secrets.token_hex(32))
        self.profile = {"center": "https://center.example:8081", "version": "v1.0.0"}
        self.assets = {"center-ca.pem": b"cert", "release.pub": b"key", "pto-agent-amd64": b"agent",
                       "pto-agent.service": b"unit"}
        for name, value in (("BASE", self.base), ("UNIT", self.root / "pto-agent.service"),
                            ("EXECUTOR_PENDING", self.root / "pending.json")):
            patcher = patch.object(installer, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        for module, name, result in ((installer, "account", (os.geteuid(), os.getegid())),
                                     (installer, "request", 204), (installer, "verify_executor", None),
                                     (subprocess, "run", None)):
            patcher = patch.object(module, name, return_value=result)
            setattr(self, name + "_mock", patcher.start())
            self.addCleanup(patcher.stop)

    def install(self, node="ci-one", invite=None, add_executor=False):
        installer.install(self.profile, self.assets, "amd64", node, invite, None, add_executor)

    def executor_assets(self):
        self.assets.update({"pto-executor-amd64": b"executor", "executor-units.json": b"{}",
                            **{name: name.encode() for name in ("pto-executor.socket", "pto-executor.service", "pto-managed@.service")}})

    def test_new_node_enables_socket_before_agent(self):
        self.executor_assets()
        self.assets["80-pto-update-proxy.conf"] = b"[Service]\nEnvironmentFile=-/var/lib/pto-executor/requests/%i/update-proxy.env\n"
        self.install(invite=self.code)
        self.assertEqual((self.root / "pto-maint-.service.d/80-pto-update-proxy.conf").read_bytes(),
                         self.assets["80-pto-update-proxy.conf"])
        enabled = [c.args[0][-1] for c in self.run_mock.call_args_list if "enable" in c.args[0]]
        self.assertEqual(enabled, ["pto-executor.socket", "pto-agent.service"])
        self.assertEqual((self.base / "app/pto-executor").stat().st_mode & 0o777, 0o755)

    def test_add_executor_and_upgrade_keep_the_original_agent_and_identity(self):
        self.install(invite=self.code)
        identity = (self.base / "state/credential").read_bytes()
        receipt = self.base / "config/enrolled.sha256"
        receipt.unlink()  # A standard pre-installer host already has a credential.
        self.executor_assets()
        self.assets["pto-agent-amd64"] = b"new worker version"
        self.run_mock.reset_mock()
        with patch.object(installer, "read_invite", side_effect=AssertionError("unexpected re-enrollment")):
            self.install(add_executor=True)
            self.install(add_executor=True)
            mapping = self.base / "config/executor-units.json"
            mapping.write_bytes(b'{"queue":"queue.service"}')
            self.assets["pto-executor-amd64"] = b"new executor"
            self.install(add_executor=True)
            self.assertEqual(mapping.read_bytes(), b'{"queue":"queue.service"}')
            self.assertEqual((self.base / "app/pto-executor").read_bytes(), b"new executor")
            self.assertIn(["systemctl", "try-restart", "pto-executor.service"], [c.args[0] for c in self.run_mock.call_args_list])
            (self.base / "app/pto-executor").write_bytes(b"local modification")
            with self.assertRaisesRegex(ValueError, "安装文件不同"):
                self.install(add_executor=True)
        self.assertEqual((self.base / "state/credential").read_bytes(), identity)
        self.assertEqual((self.base / "app/pto-agent").read_bytes(), b"agent")
        self.assertFalse(receipt.exists())
        self.request_mock.assert_called_once()

    def test_socket_rebind_and_readiness_precede_recording_the_upgrade(self):
        self.executor_assets()
        self.install(invite=self.code)
        manifest = self.base / "config/executor-installed.json"
        old = manifest.read_bytes()
        self.assets["pto-executor.socket"] = b"changed socket mode"
        self.verify_executor_mock.side_effect = OSError("socket activation failed")
        with self.assertRaisesRegex(OSError, "activation"):
            self.install(add_executor=True)
        self.assertEqual(manifest.read_bytes(), old)
        self.verify_executor_mock.side_effect = None
        self.install(add_executor=True)
        self.assertNotEqual(manifest.read_bytes(), old)
        rebind = ["systemctl", "restart", "pto-executor.socket"]
        self.assertEqual([c.args[0] for c in self.run_mock.call_args_list].count(rebind), 2)

    def test_bootstraps_existing_executor_and_keeps_web_recovery_state(self):
        self.executor_assets()
        self.install(invite=self.code)
        credential = (self.base / "state/credential").read_bytes()
        units = ("pto-executor-update.socket", "pto-executor-update.service", "pto-executor-update.path")
        self.assets.update({name: name.encode() for name in units})
        self.assets["80-pto-update-proxy.conf"] = b"dropin"
        self.assets["pto-executor-amd64"] = b"executor with updater support"
        self.install(add_executor=True)
        self.verify_executor_mock.assert_called_with(self.profile["version"])
        bootstrap = self.base / "app/pto-executor-updater"
        self.assertEqual(bootstrap.read_bytes(), self.assets["pto-executor-amd64"])
        manifest = json.loads((self.base / "config/executor-installed.json").read_bytes())
        for name in ("pto-executor-updater", *units):
            path = bootstrap if name == bootstrap.name else self.root / name
            self.assertEqual(manifest[name], hashlib.sha256(path.read_bytes()).hexdigest())
        self.assertIn(["systemctl", "enable", "--now", units[0], units[2]],
                      [c.args[0] for c in self.run_mock.call_args_list])
        self.assertEqual((self.base / "state/credential").read_bytes(), credential)
        self.request_mock.assert_called_once()
        installer.EXECUTOR_PENDING.write_text("pending")
        self.run_mock.reset_mock()
        with self.assertRaisesRegex(ValueError, "尚待恢复"):
            self.install(add_executor=True)
        self.run_mock.assert_not_called()

    def test_retry_reuses_persisted_credential_and_does_not_keep_invite(self):
        self.request_mock.side_effect = [403, OSError("connection interrupted"), 204]
        with self.assertRaisesRegex(ValueError, "Center 拒绝"):
            self.install(invite=self.code)
        self.run_mock.assert_not_called()
        with self.assertRaises(OSError):
            self.install(invite=self.code)
        self.install(invite=self.code)
        self.code.unlink()
        self.install(invite=self.code)
        key = self.base / "state/credential"
        self.assertEqual(key.stat().st_mode & 0o777, 0o600)
        for call in self.request_mock.call_args_list:
            self.assertEqual(call.args[4]["credential"], key.read_text())
        self.assertEqual(self.request_mock.call_count, 3)
        self.assertFalse((self.base / "config/invite").exists())
        self.assertEqual(len([c for c in self.run_mock.call_args_list if "enable" in c.args[0]]), 2)
        with self.assertRaisesRegex(ValueError, "agent.env"):
            self.install("ci-two", self.code)
        self.assertEqual(self.request_mock.call_count, 3)

    def test_rejected_name_can_be_corrected_on_a_fresh_host(self):
        self.request_mock.side_effect = [403, 204]
        with self.assertRaisesRegex(ValueError, "Center 拒绝"):
            self.install("typo", self.code)
        self.assertFalse((self.base / "config/agent.env").exists())
        self.install("ci-one", self.code)
        self.assertIn("NODE_NAME=ci-one\n", (self.base / "config/agent.env").read_text())

    def test_startup_failure_can_be_retried_without_original_invitation(self):
        self.run_mock.side_effect = subprocess.CalledProcessError(1, "systemctl")
        with self.assertRaises(subprocess.CalledProcessError):
            self.install(invite=self.code)
        self.run_mock.side_effect = None
        self.install()
        self.request_mock.assert_called_once()

    def test_unbound_state_and_substituted_credential_are_rejected(self):
        state = self.base / "state"
        state.mkdir(parents=True)
        (state / "journal").mkdir()
        with self.assertRaisesRegex(ValueError, "未绑定"):
            self.install(invite=self.code)
        self.request_mock.assert_not_called()
        (state / "journal").rmdir()
        state.chmod(0o700)
        self.install(invite=self.code)
        (state / "credential").unlink()
        (state / "credential").symlink_to(self.code)
        with self.assertRaises(OSError):
            self.install()


class Packaging(unittest.TestCase):
    def test_bootstrap_contains_the_matching_installer_source(self):
        archive_builder = load("release_packager", "scripts/package-release.py")
        root = Path(__file__).resolve().parents[1]
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp) / "bootstrap.tar.gz"
            archive_builder.write_bootstrap(archive, {"pto-agent": b"agent"}, root)
            with tarfile.open(archive, "r:gz") as bootstrap:
                self.assertEqual(bootstrap.extractfile("deploy/install-agent.py").read(),
                                 (root / "deploy/install-agent.py").read_bytes())

    def test_verifies_signed_inputs_and_packages_only_public_agent_assets(self):
        with tempfile.TemporaryDirectory() as tmp:
            release = Path(tmp)
            def openssl(*args):
                subprocess.run(["openssl", *args], cwd=release, stdout=subprocess.DEVNULL,
                               stderr=subprocess.DEVNULL, check=True)
            openssl("genpkey", "-algorithm", "ed25519", "-out", "key")
            openssl("pkey", "-in", "key", "-pubout", "-out", "release.pem")
            openssl("req", "-new", "-x509", "-key", "key", "-subj", "/CN=test", "-out", "ca.pem")
            (release / "release.pub").write_bytes(b"test publisher")
            def signed_archives(executor_arches=(), proxy_arches=(), upgrade_units=None):
                files = [release / "release.pub"]
                for arch in ("amd64", "arm64"):
                    archive = release / f"pto-center-v1.0.0-linux-{arch}.tar.gz"
                    files.append(archive)
                    entries = {"bin/pto-agent": arch.encode(), "deploy/pto-agent.service": b"unit"}
                    if arch in executor_arches:
                        entries["bin/pto-executor"] = ("executor-" + arch).encode()
                        for name in ("pto-executor.socket", "pto-executor.service", "pto-managed@.service"):
                            entries["deploy/" + name] = name.encode()
                        if arch in proxy_arches:
                            entries["deploy/pto-maint-.service.d/80-pto-update-proxy.conf"] = b"proxy drop-in"
                        for name in (upgrade_units or {}).get(arch, ()):
                            entries["deploy/" + name] = name.encode()
                    with tarfile.open(archive, "w:gz") as tar:
                        for name, data in entries.items():
                            info = tarfile.TarInfo(name)
                            info.size = len(data)
                            tar.addfile(info, io.BytesIO(data))
                (release / "SHA256SUMS").write_text("".join(
                    f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n" for p in files))
                openssl("pkeyutl", "-sign", "-inkey", "key", "-rawin", "-in", "SHA256SUMS", "-out", "SHA256SUMS.sig")
                return files
            files = signed_archives()
            out = release / "installer.pyz"
            args = release, "https://node.example:18444", release / "ca.pem", out
            with self.assertRaisesRegex(ValueError, "公钥指纹"):
                packager.build(*args)
            trusted = hashlib.sha256((release / "release.pem").read_bytes()).hexdigest()
            packager.build(*args[:3], release / "private.pyz", publisher_sha256=trusted)
            with patch.object(packager, "PUBLISHER", hashlib.sha256((release / "release.pem").read_bytes()).hexdigest()):
                packager.build(*args)
                with zipfile.ZipFile(out) as z:
                    self.assertEqual(set(z.namelist()), {"__main__.py", "profile.json", "release.pub", "center-ca.pem",
                                                         "pto-agent-amd64", "pto-agent-arm64", "pto-agent.service"})
                    self.assertEqual(json.loads(z.read("profile.json"))["version"], "v1.0.0")
                    self.assertEqual(z.read("pto-agent-amd64"), b"amd64")
                    self.assertEqual(z.read("pto-agent-arm64"), b"arm64")
                mapping = release / "units.json"
                mapping.write_text('{"queue":"bad/target.service"}')
                signed_archives(["arm64"])
                with self.assertRaisesRegex(ValueError, "两个架构"):
                    packager.build(*args)
                signed_archives(["amd64", "arm64"])
                with self.assertRaisesRegex(ValueError, "原生服务映射"):
                    packager.build(*args, native_units=mapping)
                mapping.write_text('{"queue":"queue.service"}')
                signed_archives(["amd64", "arm64"], ["arm64"])
                with self.assertRaisesRegex(ValueError, "两个架构"):
                    packager.build(*args, native_units=mapping)
                arches = ["amd64", "arm64"]
                units = ("pto-executor-update.socket", "pto-executor-update.service", "pto-executor-update.path")
                signed_archives(arches, arches, {"arm64": units[:1]})
                with self.assertRaisesRegex(ValueError, "升级单元不完整"):
                    packager.build(*args)
                signed_archives(arches, arches, {"arm64": units})
                with self.assertRaisesRegex(ValueError, "两个架构"):
                    packager.build(*args)
                signed_archives(arches, arches, dict.fromkeys(arches, units))
                out = release / "with-executor.pyz"
                packager.build(*args[:3], out, native_units=mapping)
                with zipfile.ZipFile(out) as z:
                    profile = json.loads(z.read("profile.json"))
                    for name, digest in profile["sha256"].items():
                        self.assertEqual(hashlib.sha256(z.read(name)).hexdigest(), digest)
                    self.assertEqual(z.read("pto-executor-arm64"), b"executor-arm64")
                    self.assertEqual(z.read("pto-executor-amd64"), b"executor-amd64")
                    self.assertEqual(z.read("pto-managed@.service"), b"pto-managed@.service")
                    self.assertEqual(z.read("80-pto-update-proxy.conf"), b"proxy drop-in")
                    for name in units:
                        self.assertEqual(z.read(name), name.encode())
                    self.assertEqual(json.loads(z.read("executor-units.json")), {"queue":"queue.service"})
                files[1].write_bytes(b"altered")
                with self.assertRaisesRegex(ValueError, "签名校验清单"):
                    packager.build(*args)
                with (release / "ca.pem").open("ab") as ca:
                    ca.write((release / "key").read_bytes())
                with self.assertRaisesRegex(ValueError, "公开"):
                    packager.build(*args)


if __name__ == "__main__":
    unittest.main()

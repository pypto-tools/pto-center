#!/usr/bin/python3
"""Prepare system actions as the Agent user and read back the service's live evidence."""
import json
import subprocess
import sys
import time
from pathlib import Path

home = Path("/opt/pto-managed/demo-managed")
runtime = Path("/run/pto-work-demo-managed")
task = json.load(sys.stdin)
action = task["action"]
data = {}
if action == "probe":
    version = home / "current/version"
    data = {"presence": "absent"}
    if version.exists():
        installed = version.read_text().strip()
        data = {"presence": "present", "installedVersion": installed}
        # A simple systemd unit can become active before its startup report is published.
        for _ in range(20):
            unit = subprocess.run(["/usr/bin/systemctl", "show", "pto-managed@demo-managed.service",
                                   "-p", "ActiveState", "-p", "InvocationID"], capture_output=True, text=True)
            props = dict(line.split("=", 1) for line in unit.stdout.splitlines() if "=" in line)
            if props.get("ActiveState") != "active":
                break
            try:
                live = json.loads((runtime / "startup.json").read_text())
            except FileNotFoundError:
                live = {}
            if live.get("invocation") and live["invocation"] == props.get("InvocationID"):
                data["runningVersion"] = live["version"]
                if live["config"] == json.loads((home / "config.json").read_text()):
                    data["activation"] = "effective"
                break
            time.sleep(0.1)
elif action == "read-config":
    data = json.loads((home / "config.json").read_text())
elif action == "install":
    print(json.dumps({"status": "progress", "phases": {"preflight": {"state": "succeeded"}}}), flush=True)
print(json.dumps({"status": "succeeded", "data": data}))

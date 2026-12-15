#!/usr/bin/env python3
"""Check configured editor persistence and agent mount access in disposable containers."""
import json
from pathlib import Path
import subprocess
import tempfile
import uuid


ROOT = Path(__file__).resolve().parent.parent


def docker(*args):
    result = subprocess.run(["docker", *args], check=False, text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(f"docker {args[0]} failed: {result.stderr.strip()}")
    return result.stdout


def main():
    config = json.loads((ROOT / ".devcontainer/devcontainer.json").read_text())
    if "openai.chatgpt" not in config["customizations"]["vscode"].get("extensions", []):
        raise RuntimeError("Codex is missing from the devcontainer extension list")
    remote_env = config.get("remoteEnv", {})
    for variable in ("SSH_AUTH_SOCK", "GIT_CONFIG_GLOBAL"):
        if variable in remote_env:
            raise RuntimeError(f"{variable} must be left to VS Code and Git defaults")
    targets = {"/home/developer/.vscode-server", "/home/developer/.vscode-server-insiders"}
    test_id = uuid.uuid4().hex
    owned_volumes = []
    try:
        with tempfile.TemporaryDirectory(prefix="photo-copy-mount-test-") as temporary:
            home = Path(temporary)
            home.chmod(0o755)
            agents = home / ".agents"
            agents.mkdir(mode=0o777)
            agents.chmod(0o777)  # Allow the container user to write to this synthetic host fixture.
            marker = agents / "fixture.txt"
            marker.write_text("synthetic agent fixture")
            marker.chmod(0o666)
            mounts = []
            found = set()
            for spec in config["mounts"]:
                fields = dict(part.split("=", 1) if "=" in part else (part, "") for part in spec.split(","))
                if fields["target"] in targets:
                    if fields["type"] != "volume":
                        raise RuntimeError("Editor caches must use named volumes")
                    name = fields["source"] + "-test-" + test_id
                    if name not in owned_volumes:
                        docker("volume", "create", "--label", "photo-copy-mount-test=" + test_id, name)
                        owned_volumes.append(name)
                    mounts.extend(["--mount", spec.replace("source=" + fields["source"], "source=" + name, 1)])
                    found.add(fields["target"])
                elif fields["target"] == "/home/developer/.agents":
                    if fields["source"] != "${localEnv:HOME}/.agents" or fields["type"] != "bind":
                        raise RuntimeError("Unexpected host agents source")
                    mounts.extend(["--mount", spec.replace("${localEnv:HOME}", str(home))])
                    found.add(fields["target"])
            if found != targets | {"/home/developer/.agents"}:
                raise RuntimeError("Missing editor or agents mount")
            probe = '''import os
from pathlib import Path
import re
import subprocess
import tempfile
assert os.getuid() != 0, "Container must run as non-root"
agents = Path.home() / ".agents"
marker = agents / "fixture.txt"
created = agents / "created-by-container.txt"
if os.environ["PROBE_PHASE"] == "write":
    assert marker.read_text() == "synthetic agent fixture"
    marker.write_text("updated agent fixture")
    created.write_text("created in container")
else:
    assert marker.read_text() == "updated agent fixture"
    assert created.read_text() == "created in container"
# A temporary agent proves the installed SSH clients can use an injected socket.
# No host keys or host authentication socket enter this disposable container.
with tempfile.TemporaryDirectory(prefix="synthetic-ssh-") as temporary:
    key = str(Path(temporary) / "fixture-key")
    subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "synthetic-fixture", "-f", key], check=True, capture_output=True)
    agent = subprocess.run(["ssh-agent", "-s"], check=True, capture_output=True, text=True)
    env = dict(os.environ)
    for variable in ("SSH_AUTH_SOCK", "SSH_AGENT_PID"):
        match = re.search(variable + r"=([^;]+);", agent.stdout)
        assert match, "Missing agent environment"
        env[variable] = match.group(1)
    try:
        subprocess.run(["ssh-add", key], check=True, env=env, capture_output=True)
        subprocess.run(["ssh-add", "-l"], check=True, env=env, capture_output=True)
    finally:
        subprocess.run(["ssh-agent", "-k"], check=True, env=env, capture_output=True)
for directory in (".vscode-server", ".vscode-server-insiders"):
    marker = Path.home() / directory / "persistence-probe"
    if os.environ["PROBE_PHASE"] == "write":
        marker.write_text("retained " + directory + " cache")
    else:
        assert marker.read_text() == "retained " + directory + " cache"
'''
            remote_env_args = []
            for key, value in remote_env.items():
                remote_env_args.extend(["--env", key + "=" + value])
            for phase in ("write", "read"):
                docker("run", "--rm", *config["runArgs"], "--user", config["containerUser"],
                       *mounts, *remote_env_args, "--env", "PROBE_PHASE=" + phase,
                       "photo-copy-dev", "python3", "-c", probe)
            if marker.read_text() != "updated agent fixture":
                raise RuntimeError("Container changes did not reach the host agent fixture")
            if (agents / "created-by-container.txt").read_text() != "created in container":
                raise RuntimeError("Container-created agent file did not reach the host")
        print("Devcontainer checks passed: non-root cache writes, persistence across recreation, read/write agents mount, Codex extension declaration, synthetic SSH-agent access.")
    finally:
        for name in owned_volumes:
            docker("volume", "rm", name)


if __name__ == "__main__":
    main()

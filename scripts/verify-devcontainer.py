#!/usr/bin/env python3
"""Check configured editor persistence and agent mount access in disposable containers."""
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import uuid


ROOT = Path(__file__).resolve().parent.parent


def docker(*args):
    result = subprocess.run(["docker", *args], check=False, text=True, capture_output=True)
    if result.returncode:
        raise RuntimeError(f"docker {args[0]} failed: {result.stderr.strip()}")
    return result.stdout


def main():
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        (root / "scripts").mkdir()
        (root / ".devcontainer").mkdir()
        generator = Path("scripts/configure-devcontainer.py")
        shutil.copy(ROOT / generator, root / generator)
        shutil.copy(ROOT / ".devcontainer.json", root)
        subprocess.run([sys.executable, str(root / generator), "--share-codex", "--share-agents",
                        "--codex-extension", "--git-graph", "--ssh-only"], check=True)
        config = json.loads((root / ".devcontainer/devcontainer.json").read_text())
    remote_env = config.get("remoteEnv", {})
    for variable in ("SSH_AUTH_SOCK", "GIT_CONFIG_GLOBAL"):
        if variable in remote_env:
            raise RuntimeError(f"{variable} must be left to VS Code and Git defaults")
    targets = {"/home/developer/.vscode-server", "/home/developer/.vscode-server-insiders"}
    host_binds = {"/home/developer/.agents": ".agents", "/home/developer/.codex": ".codex"}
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
            codex = home / ".codex"
            codex.mkdir(mode=0o777)
            codex.chmod(0o777)
            codex_config = codex / "config.toml"
            codex_config.write_text('model_reasoning_effort = "medium"' + chr(10))
            codex_config.chmod(0o666)
            synthetic_auth = codex / "auth.json"
            synthetic_auth.write_text(json.dumps({"fixture": "synthetic host login state"}))
            synthetic_auth.chmod(0o666)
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
                elif fields["target"] in host_binds:
                    expected_source = "${localEnv:HOME}/" + host_binds[fields["target"]]
                    if fields["source"] != expected_source or fields["type"] != "bind":
                        raise RuntimeError("Unexpected host bind source for " + fields["target"])
                    mounts.extend(["--mount", spec.replace("${localEnv:HOME}", str(home))])
                    found.add(fields["target"])
            if found != targets | host_binds.keys():
                raise RuntimeError("Missing editor, Codex state, or agents mount")
            probe = '''import os
from pathlib import Path
import re
import subprocess
import tempfile
import tomllib
import json
assert os.getuid() != 0, "Container must run as non-root"
node_version = subprocess.check_output(["node", "--version"], text=True).strip()
assert node_version.startswith("v24."), "Expected Node.js 24: " + node_version
for tool in ("npm", "npx"):
    subprocess.run([tool, "--version"], check=True, capture_output=True)
subprocess.run(["node", "--eval", "if (1 + 1 !== 2) process.exit(1)"], check=True)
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
codex_home = Path(os.environ["CODEX_HOME"])
assert codex_home == Path.home() / ".codex"
codex_config = codex_home / "config.toml"
settings = tomllib.loads(codex_config.read_text())
assert settings["model_reasoning_effort"] == "medium"
auth_file = codex_home / "auth.json"
if os.environ["PROBE_PHASE"] == "write":
    assert json.loads(auth_file.read_text()) == {"fixture": "synthetic host login state"}
    auth_file.write_text(json.dumps({"fixture": "synthetic refreshed login state"}))
    with codex_config.open("a") as config_file:
        config_file.write('synthetic_persistence_probe = "retained"' + chr(10))
else:
    assert settings["synthetic_persistence_probe"] == "retained"
    assert json.loads(auth_file.read_text()) == {"fixture": "synthetic refreshed login state"}
for directory in (".vscode-server", ".vscode-server-insiders", ".codex"):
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
            if json.loads(synthetic_auth.read_text()) != {"fixture": "synthetic refreshed login state"}:
                raise RuntimeError("Container updates did not reach the synthetic host login file")
            if 'synthetic_persistence_probe = "retained"' not in codex_config.read_text():
                raise RuntimeError("Container configuration update did not reach the host fixture")
            if not (codex / "persistence-probe").is_file():
                raise RuntimeError("Container file creation did not reach the host Codex fixture")
            if marker.read_text() != "updated agent fixture":
                raise RuntimeError("Container changes did not reach the host agent fixture")
            if (agents / "created-by-container.txt").read_text() != "created in container":
                raise RuntimeError("Container-created agent file did not reach the host")
        print("Devcontainer checks passed: non-root cache writes, persistence across recreation, read/write agents mount, Codex extension declaration, synthetic SSH-agent access, read/write host Codex state using synthetic login/config fixtures.")
    finally:
        for name in owned_volumes:
            docker("volume", "rm", name)


if __name__ == "__main__":
    main()

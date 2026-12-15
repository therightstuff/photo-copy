#!/usr/bin/env python3
"""Check configured editor persistence and agent mount isolation in disposable containers."""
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
    targets = {"/home/developer/.vscode-server", "/home/developer/.vscode-server-insiders"}
    test_id = uuid.uuid4().hex
    owned_volumes = []
    try:
        with tempfile.TemporaryDirectory(prefix="photo-copy-mount-test-") as temporary:
            home = Path(temporary)
            home.chmod(0o755)
            agents = home / ".agents"
            agents.mkdir(mode=0o777)
            agents.chmod(0o777)  # Write denial must come from the mount, not directory mode.
            marker = agents / "fixture.txt"
            marker.write_text("synthetic agent fixture")
            marker.chmod(0o644)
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
assert os.getuid() != 0, "Container must run as non-root"
assert (Path.home() / ".agents/fixture.txt").read_text() == "synthetic agent fixture"
try:
    (Path.home() / ".agents/forbidden").write_text("must not reach host")
except OSError as error:
    import errno
    assert error.errno == errno.EROFS, error
else:
    raise AssertionError("Host agents mount is writable")
for directory in (".vscode-server", ".vscode-server-insiders"):
    marker = Path.home() / directory / "persistence-probe"
    if os.environ["PROBE_PHASE"] == "write":
        marker.write_text("retained " + directory + " cache")
    else:
        assert marker.read_text() == "retained " + directory + " cache"
'''
            for phase in ("write", "read"):
                docker("run", "--rm", *config["runArgs"], "--user", config["containerUser"],
                       *mounts, "--env", "PROBE_PHASE=" + phase,
                       "photo-copy-dev", "python3", "-c", probe)
            if (agents / "forbidden").exists():
                raise RuntimeError("Agent fixture was modified")
        print("Devcontainer checks passed: non-root cache writes, persistence across recreation, read-only agents mount, Codex extension declaration.")
    finally:
        for name in owned_volumes:
            docker("volume", "rm", name)


if __name__ == "__main__":
    main()

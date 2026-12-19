#!/usr/bin/env python3
"""Generate a private Dev Container configuration from the shared defaults."""
import argparse
import json
from pathlib import Path


ROOT = Path(__file__).resolve().parent.parent


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--share-codex", action="store_true",
                        help="mount host ~/.codex read/write, including history and file credentials")
    parser.add_argument("--share-agents", action="store_true",
                        help="mount host ~/.agents read/write, including personal skills")
    parser.add_argument("--codex-extension", action="store_true", help="install the Codex extension")
    parser.add_argument("--git-graph", action="store_true", help="install Git Graph")
    parser.add_argument("--ssh-only", action="store_true",
                        help="disable VS Code Git prompts for an SSH setup")
    parser.add_argument("--replace", action="store_true", help="replace the entire local configuration")
    args = parser.parse_args()
    config = json.loads((ROOT / ".devcontainer.json").read_text())
    target = ROOT / ".devcontainer/devcontainer.json"
    # Paths are relative to the configuration file, which moves down one level.
    for key in ("dockerfile", "context"):
        config["build"][key] = "../" + config["build"][key]
    for enabled, folder in ((args.share_codex, ".codex"), (args.share_agents, ".agents")):
        if enabled:
            config["mounts"].append(
                f"source=${{localEnv:HOME}}/{folder},target=/home/developer/{folder},type=bind")
    extensions = []
    if args.codex_extension:
        extensions.append("openai.chatgpt")
    if args.git_graph:
        extensions.append("mhutchie.git-graph")
    vscode = {}
    if extensions:
        vscode["extensions"] = extensions
    if args.ssh_only:
        config["remoteEnv"] = {"GIT_ASKPASS": "/bin/false"}
        vscode["settings"] = {"git.useIntegratedAskPass": False, "git.terminalAuthentication": False}
    if vscode:
        config["customizations"] = {"vscode": vscode}
    if target.is_symlink():
        parser.error(f"refusing to write through a symlink at {target}")
    try:
        with target.open("w" if args.replace else "x") as output:
            output.write(json.dumps(config, indent=2) + "\n")
    except FileExistsError:
        parser.error(f"{target} exists. Use --replace to regenerate it with all desired flags.")
    print(f"Wrote {target}. Rebuild the container to apply it.")


if __name__ == "__main__":
    main()

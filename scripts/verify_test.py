"""Check local devcontainer generation and verification runner arguments."""
from pathlib import Path
import json
import shutil
import subprocess
import sys
import tempfile
import unittest


class DevcontainerTests(unittest.TestCase):
    def test_local_options_are_independent(self):
        root = Path(__file__).resolve().parent.parent
        with tempfile.TemporaryDirectory() as directory:
            workspace = Path(directory)
            local = workspace / ".devcontainer/devcontainer.json"
            local.parent.mkdir()
            script = workspace / "scripts/configure-devcontainer.py"
            script.parent.mkdir()
            shutil.copy(root / "scripts" / script.name, script)
            shared = workspace / ".devcontainer.json"
            shutil.copy(root / shared.name, shared)
            base = json.loads(shared.read_text())
            self.assertTrue(all("type=volume" in mount for mount in base["mounts"]))
            self.assertNotIn("customizations", base)
            self.assertNotIn("remoteEnv", base)

            def generate(*flags):
                subprocess.run([sys.executable, str(script), *flags], check=True, capture_output=True)
                return json.loads(local.read_text())

            first = generate("--share-agents", "--git-graph")
            self.assertEqual(first["mounts"], base["mounts"] + [
                "source=${localEnv:HOME}/.agents,target=/home/developer/.agents,type=bind"])
            self.assertEqual(first["customizations"]["vscode"], {"extensions": ["mhutchie.git-graph"]})
            self.assertNotIn("remoteEnv", first)
            with self.assertRaises(subprocess.CalledProcessError):
                generate("--share-codex")
            self.assertEqual(json.loads(local.read_text()), first)
            second = generate("--replace", "--share-codex", "--codex-extension", "--ssh-only")
            self.assertEqual(second["mounts"], base["mounts"] + [
                "source=${localEnv:HOME}/.codex,target=/home/developer/.codex,type=bind"])
            self.assertEqual(second["customizations"]["vscode"]["extensions"], ["openai.chatgpt"])
            self.assertFalse(second["customizations"]["vscode"]["settings"]["git.useIntegratedAskPass"])
            self.assertEqual(second["remoteEnv"], {"GIT_ASKPASS": "/bin/false"})
            plain = generate("--replace")
            for key in ("dockerfile", "context"):
                self.assertEqual((local.parent / plain["build"][key]).resolve(),
                                 (workspace / base["build"][key]).resolve())
            plain["build"] = base["build"]
            self.assertEqual(plain, base)
            self.assertEqual(json.loads(shared.read_text()), base)


class VerifyArgumentsTests(unittest.TestCase):
    def test_help_and_invalid_arguments_do_not_start_checks(self):
        for name in ("verify.sh", "verify-container.sh"):
            script = Path(__file__).with_name(name)
            for args, expected in ((["--help"], 0), (["-h"], 0),
                                   (["unknown"], 2), (["all", "focused"], 2)):
                with self.subTest(script=name, args=args):
                    result = subprocess.run(["bash", str(script), *args],
                                            capture_output=True, text=True, check=False)
                    self.assertEqual(result.returncode, expected, result.stderr)
                    self.assertIn("Usage:", result.stdout if expected == 0 else result.stderr)
                    self.assertEqual(result.stderr if expected == 0 else result.stdout, "")


if __name__ == "__main__":
    unittest.main()

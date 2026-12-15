#!/usr/bin/env python3
"""Exercise public startup/setup through a PTY using only synthetic settings."""
import argparse
import errno
import fcntl
import struct
import json
import os
from pathlib import Path
import pty
import select
import signal
import subprocess
import sys
import tempfile
import time
import termios
import unittest

from mock_aws import MockAWS


BINARY = None
REPO = Path(__file__).resolve().parent.parent


class TerminalProcess:
    def __init__(self, args, env):
        self.master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
        self.process = subprocess.Popen(args, stdin=slave, stdout=slave, stderr=slave,
                                        env=env, start_new_session=True)
        os.close(slave)
        self.original_terminal = termios.tcgetattr(self.master)
        self.output = b""
        self.cursor = 0

    def until(self, marker):
        target = marker.encode()
        deadline = time.monotonic() + 15
        while target not in self.output[self.cursor:]:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise AssertionError(f"Missing prompt {marker!r}: {self.output!r}")
            ready, _, _ = select.select([self.master], [], [], remaining)
            if not ready:
                continue
            try:
                data = os.read(self.master, 65536)
            except OSError as error:
                if error.errno == errno.EIO:
                    raise AssertionError(f"Process exited before {marker!r}: {self.output!r}") from error
                raise
            if not data:
                raise AssertionError(f"Process ended before {marker!r}: {self.output!r}")
            self.output += data
        self.cursor = self.output.index(target, self.cursor) + len(target)

    def send(self, text):
        os.write(self.master, text.encode())

    def close(self):
        try:
            if self.process.poll() is None:
                self.process.send_signal(signal.SIGTERM)
                try:
                    self.process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self.process.kill()
                    self.process.wait(timeout=5)
        finally:
            os.close(self.master)



class SetupTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="photo-copy-setup-test-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.config = self.root / "config"
        self.env = dict(os.environ, PHOTO_COPY_CONFIG_DIR=str(self.config),
                        AWS_CONFIG_FILE=str(self.root / "aws-config"),
                        AWS_SHARED_CREDENTIALS_FILE=str(self.root / "aws-credentials"),
                        AWS_EC2_METADATA_DISABLED="true",
                        AWS_ACCESS_KEY_ID="synthetic", AWS_SECRET_ACCESS_KEY="synthetic", AWS_SESSION_TOKEN="")
        self.env.pop("AWS_PROFILE", None)
        self.env.pop("AWS_DEFAULT_PROFILE", None)

    def terminal(self, args):
        process = TerminalProcess(args, self.env)
        self.addCleanup(process.close)
        return process

    def settings(self):
        return json.loads((self.config / "library.json").read_text())

    def test_bare_startup_explains_workspace_edits_input_and_remembers_choices(self):
        self.assertIsNotNone(BINARY, "Pass the built executable to this test")
        workspace = str(self.root / "workspace")
        process = self.terminal([BINARY, "serve", "--port", "0"])
        process.until("Workspace directory")
        self.assertIn(b"extracted photos/videos", process.output)
        self.assertIn(b"separate from your Takeout ZIPs", process.output)
        # Left/Right, Home/End, Backspace and Delete must edit, not enter escapes.
        process.send(workspace + "!\x1b[D\x1b[3~\x1b[H\x1b[3~/\x1b[FZ\x7f\x1b[D\x1b[C\r")
        process.until("S3 bucket (blank for local-only)")
        process.send("\r")
        process.until("Open this private launch URL")
        self.assertEqual(self.settings()["workspace"], workspace)
        self.assertEqual(self.settings()["bucket"], "")
        process.process.send_signal(signal.SIGTERM)
        self.assertEqual(process.process.wait(timeout=15), 0)

        # The application's bare invocation reuses saved settings, without prompts.
        again = self.terminal([BINARY])
        again.until("Open this private launch URL")
        self.assertNotIn(b"Workspace directory", again.output)
        self.assertNotIn(b"S3 bucket (blank", again.output)
        again.process.send_signal(signal.SIGTERM)
        self.assertEqual(again.process.wait(timeout=15), 0)

        changed_workspace = str(self.root / "different-workspace")
        configure = self.terminal([BINARY, "serve", "--configure", "--port", "0"])
        configure.until("Workspace directory")
        configure.send(changed_workspace + "\r")
        configure.until("S3 bucket (blank for local-only)")
        configure.send("\r")
        configure.until("Library name")
        configure.send("renamed\r")
        configure.until("S3 prefix")
        configure.send("\r")
        configure.until("Open this private launch URL")
        self.assertEqual(self.settings()["workspace"], changed_workspace)
        self.assertEqual(self.settings()["library"], "renamed")

    def test_cancel_reconfiguration_preserves_saved_choices(self):
        workspace = self.root / "workspace"
        process = self.terminal([BINARY, "serve", "--workspace", str(workspace), "--port", "0"])
        process.until("Open this private launch URL")
        before = (self.config / "library.json").read_bytes()
        process.process.send_signal(signal.SIGTERM)
        self.assertEqual(process.process.wait(timeout=15), 0)
        configure = self.terminal([BINARY, "serve", "--configure"])
        configure.until("Workspace directory")
        configure.send(str(self.root / "not-created") + "\r")
        configure.until("S3 bucket (blank for local-only)")
        configure.send("\x03")
        self.assertNotEqual(configure.process.wait(timeout=5), 0)
        self.assertEqual((self.config / "library.json").read_bytes(), before)
        self.assertFalse((self.root / "not-created").exists())

    def test_bucket_creation_is_reviewed_uses_default_profile_and_is_remembered(self):
        with MockAWS(self.root / "mock-aws") as mock:
            self.env.update(mock.env)
            process = self.terminal([BINARY, "serve", "--workspace", str(self.root / "workspace"),
                                     "--create-bucket", "--bucket", "photo-copy-test", "--region", "us-east-1",
                                     "--table", "synthetic-catalog", "--port", "0"])
            process.until("Type create to confirm")
            self.assertEqual(mock.state['creates'], [])
            self.assertIn(b'123456789012', process.output)
            self.assertIn(b'Block Public Access', process.output)
            process.send("create\r")
            process.until("Open this private launch URL")
            settings = self.settings()
            self.assertTrue(settings['bucket'].startswith('photo-copy-test-'))
            self.assertEqual(settings['profile'], 'default')
            self.assertEqual(mock.state['creates'], [settings['bucket']])
            self.assertEqual(len(mock.state['writes']), 6)
            self.assertFalse(mock.state['wrong_profile'])
            self.assertNotIn('NewBucket', settings)
            process.process.send_signal(signal.SIGTERM)
            self.assertEqual(process.process.wait(timeout=15), 0)

    def test_partial_cloud_flags_are_preserved_and_missing_values_are_prompted(self):
        process = self.terminal([BINARY, "serve", "--workspace", str(self.root / "workspace"),
                                 "--bucket", "synthetic-bucket", "--port", "0"])
        process.until("AWS region")
        process.send("us-east-1\r")
        process.until("DynamoDB table")
        process.send("synthetic-catalog\r")
        process.until("Open this private launch URL")
        settings = self.settings()
        self.assertEqual(settings["bucket"], "synthetic-bucket")
        self.assertEqual(settings["region"], "us-east-1")
        self.assertEqual(settings["table"], "synthetic-catalog")
        self.assertNotIn(b"Workspace directory", process.output)
        self.assertNotIn(b"S3 bucket (blank", process.output)

    def test_reconfiguration_can_replace_malformed_settings(self):
        self.config.mkdir()
        (self.config / "library.json").write_text('{"workspace":')
        process = self.terminal([BINARY, "serve", "--configure", "--port", "0"])
        process.until("Workspace directory")
        workspace = str(self.root / "recovered-workspace")
        process.send(workspace + "\r")
        process.until("S3 bucket (blank for local-only)")
        process.send("\r")
        process.until("Library name")
        process.send("\r")
        process.until("S3 prefix")
        process.send("\r")
        process.until("Open this private launch URL")
        self.assertEqual(self.settings()["workspace"], workspace)
        self.assertEqual(self.settings()["library"], "personal")

    def test_reconfiguration_corrects_invalid_port_without_valid_old_settings(self):
        self.config.mkdir()
        workspace = str(self.root / "workspace")
        (self.config / "library.json").write_text(json.dumps({
            "workspace": workspace, "library": "personal", "prefix": "photo-copy", "port": 99999}))
        process = self.terminal([BINARY, "serve", "--configure", "--workspace", workspace,
                                 "--bucket=", "--library", "personal", "--prefix", "photo-copy"])
        process.until("Local port")
        process.send("invalid\r")
        process.until("Enter an integer between 0 and 65535")
        process.until("Local port")
        process.send("0\r")
        process.until("Open this private launch URL")
        self.assertEqual(self.settings()["port"], 0)

    def test_local_only_selection_does_not_silently_discard_explicit_cloud_flags(self):
        process = self.terminal([BINARY, "serve", "--configure", "--workspace",
                                 str(self.root / "workspace"), "--region", "us-east-1"])
        process.until("S3 bucket (blank for local-only)")
        process.send("-\r")
        self.assertNotEqual(process.process.wait(timeout=5), 0)
        self.assertFalse((self.config / "library.json").exists())

    def test_cancel_does_not_save_or_create_default_workspace(self):
        process = self.terminal([BINARY, "serve"])
        process.until("Workspace directory")
        process.send("\x03")
        self.assertNotEqual(process.process.wait(timeout=15), 0)
        self.assertFalse((self.config / "library.json").exists())

    def test_sigterm_cancels_prompt_and_restores_terminal(self):
        process = self.terminal([BINARY, "serve"])
        process.until("Workspace directory")
        process.process.send_signal(signal.SIGTERM)
        self.assertNotEqual(process.process.wait(timeout=5), 0)
        self.assertFalse((self.config / "library.json").exists())
        self.assertEqual(termios.tcgetattr(process.master), process.original_terminal)

    def test_unattended_missing_configuration_has_actionable_error(self):
        result = subprocess.run([BINARY], env=self.env, stdin=subprocess.DEVNULL,
                                capture_output=True, text=True, timeout=15, check=False)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("--configure", result.stderr)
        self.assertIn("--workspace", result.stderr)
        self.assertFalse((self.config / "library.json").exists())

    def test_build_prompts_remembers_reconfigures_and_honors_explicit_arguments(self):
        commands = self.root / "commands"
        commands.mkdir()
        fake_go = commands / "go"
        fake_go.write_text('#!/bin/sh\nif [ "${BUILD_FAIL:-}" = yes ]; then exit 7; fi\nprintf "%s/%s" "$GOOS" "$GOARCH" > "$BUILD_MARKER"\n')
        fake_go.chmod(0o755)
        self.env["PATH"] = str(commands) + os.pathsep + self.env["PATH"]
        self.env["BUILD_MARKER"] = str(self.root / "built-target")
        script = str(REPO / "scripts/build-host.sh")
        process = self.terminal([script])
        process.until("Use Up/Down, then Enter")
        process.send("\x1b[B\r")  # darwin -> linux
        process.until("Host processor architecture")
        process.until("Use Up/Down, then Enter")
        process.send("\x1b[B\r")  # arm64 -> amd64
        self.assertEqual(process.process.wait(timeout=15), 0)
        settings_path = self.config / "build.json"
        self.assertEqual(json.loads(settings_path.read_text()), {"os": "linux", "arch": "amd64"})
        self.assertEqual((self.root / "built-target").read_text(), "linux/amd64")

        result = subprocess.run([script], env=self.env, stdin=subprocess.DEVNULL,
                                capture_output=True, text=True, timeout=15, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Remembered target: linux/amd64", result.stdout)

        configure = self.terminal([script, "--configure"])
        configure.until("Use Up/Down, then Enter")
        configure.send("\x1b[B\r")  # saved linux -> windows
        configure.until("Host processor architecture")
        configure.until("Use Up/Down, then Enter")
        configure.send("\x1b[A\r")  # saved amd64 -> arm64
        self.assertEqual(configure.process.wait(timeout=15), 0)
        self.assertEqual(json.loads(settings_path.read_text()), {"os": "windows", "arch": "arm64"})

        result = subprocess.run([script, "darwin", "amd64"], env=self.env,
                                stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                timeout=15, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(settings_path.read_text()), {"os": "darwin", "arch": "amd64"})
        self.env["BUILD_FAIL"] = "yes"
        result = subprocess.run([script, "windows", "arm64"], env=self.env,
                                stdin=subprocess.DEVNULL, capture_output=True, text=True,
                                timeout=15, check=False)
        self.assertEqual(result.returncode, 7)
        self.assertEqual(json.loads(settings_path.read_text()), {"os": "windows", "arch": "arm64"})
        self.env.pop("BUILD_FAIL")

        settings_path.write_text('{"os":')
        recover = self.terminal([script, "--configure"])
        recover.until("Use Up/Down, then Enter")
        recover.send("\r")
        recover.until("Host processor architecture")
        recover.until("Use Up/Down, then Enter")
        recover.send("\r")
        self.assertEqual(recover.process.wait(timeout=15), 0)
        self.assertEqual(json.loads(settings_path.read_text()), {"os": "darwin", "arch": "arm64"})



if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", metavar="BINARY", help="host-compatible executable built inside the devcontainer")
    arguments, unittest_arguments = parser.parse_known_args()
    BINARY = str(Path(arguments.binary).resolve())
    if not Path(BINARY).is_file():
        parser.error("BINARY must be an existing executable; build with go build -o /tmp/photo-copy ./cmd/photo-copy")
    unittest.main(argv=[sys.argv[0], *unittest_arguments])

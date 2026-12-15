"""Exercise updater trust boundaries with synthetic downloads and executables."""
import hashlib
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
import zipfile


TOOLS = Path(__file__).resolve().parent


class UpdateTests(unittest.TestCase):
    def fixture(self, tool):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        root = Path(temporary.name)
        tools = root / "tools-bin"
        (tools / tool).mkdir(parents=True)
        shutil.copy(TOOLS / tool / "update.sh", tools / tool / "update.sh")
        shutil.copy(TOOLS / "verify-download.sh", tools / "verify-download.sh")
        commands = root / "commands"
        commands.mkdir()
        downloads = root / "downloads"
        downloads.mkdir()
        marker = root / "executed-existing-binary"
        old = tools / tool / f"{tool}-darwin-arm64"
        old.write_text(f'#!/bin/sh\ntouch "{marker}"\necho 0.75.6\n')
        old.chmod(0o755)
        if tool != "osxphotos":
            old = tools / tool / f"{tool}-linux-amd64"
            old.write_text(f'#!/bin/sh\ntouch "{marker}"\n')
            old.chmod(0o755)
        (commands / "uname").write_text("#!/bin/sh\necho Darwin\n")
        (commands / "uname").chmod(0o755)
        curl = commands / "curl"
        curl.write_text(f'''#!{sys.executable}
import os, pathlib, shutil, sys
args = sys.argv[1:]
with open(os.environ["CURL_LOG"], "a") as log:
    log.write("download\\n")
url = next(arg for arg in args if arg.startswith("https://"))
shutil.copyfile(pathlib.Path(os.environ["DOWNLOADS"]) / url.rsplit("/", 1)[1], args[args.index("-o") + 1])
''')
        curl.chmod(0o755)
        env = dict(os.environ, PATH=str(commands) + os.pathsep + os.environ["PATH"],
                   DOWNLOADS=str(downloads), CURL_LOG=str(root / "curl.log"))
        env.pop("PHOTO_COPY_TOOL_CHECKSUMS", None)
        return root, tools, downloads, marker, env

    def artifacts(self, tool):
        if tool == "rclone":
            for platform in ("linux-amd64", "linux-arm64", "osx-amd64", "osx-arm64", "windows-amd64", "windows-arm64"):
                archive = io.BytesIO()
                with zipfile.ZipFile(archive, "w") as output:
                    name = "rclone.exe" if platform.startswith("windows") else "rclone"
                    output.writestr(f"rclone-v1.73.2-{platform}/{name}", b"verified executable")
                yield f"rclone-v1.73.2-{platform}.zip", archive.getvalue()
        elif tool == "icloudpd":
            for platform in ("linux-amd64", "linux-arm64", "macos-amd64", "windows-amd64.exe"):
                yield f"icloudpd-1.32.2-{platform}", b"verified executable"
        else:
            archive = io.BytesIO()
            with zipfile.ZipFile(archive, "w") as output:
                output.writestr("osxphotos/osxphotos", b"verified executable")
            yield "osxphotos_MacOS_exe_darwin_arm64_v0.75.6.zip", archive.getvalue()

    def test_updaters_require_manifest_without_executing_existing_tools(self):
        for tool in ("rclone", "icloudpd", "osxphotos"):
            with self.subTest(tool=tool):
                root, tools, _, marker, env = self.fixture(tool)
                result = subprocess.run(["bash", str(tools / tool / "update.sh")], env=env, capture_output=True, text=True, check=False)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("PHOTO_COPY_TOOL_CHECKSUMS", result.stderr)
                self.assertFalse(marker.exists())
                self.assertFalse((root / "curl.log").exists())

    def test_updaters_verify_before_installing(self):
        for tool in ("rclone", "icloudpd", "osxphotos"):
            for valid in (False, True):
                with self.subTest(tool=tool, valid=valid):
                    root, tools, downloads, marker, env = self.fixture(tool)
                    manifest = root / "SHA256SUMS"
                    lines = []
                    for name, data in self.artifacts(tool):
                        (downloads / name).write_bytes(data)
                        digest = hashlib.sha256(data).hexdigest() if valid else "0" * 64
                        lines.append(f"{digest}  {name}\n")
                    manifest.write_text("".join(lines))
                    env["PHOTO_COPY_TOOL_CHECKSUMS"] = str(manifest)
                    before = {p: p.read_bytes() for p in (tools / tool).glob(f"{tool}-*")}
                    result = subprocess.run(["bash", str(tools / tool / "update.sh")], env=env, capture_output=True, text=True, check=False)
                    self.assertFalse(marker.exists())
                    if valid:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        installed = list((tools / tool).glob(f"{tool}-*"))
                        expected_count = {"rclone": 6, "icloudpd": 5, "osxphotos": 1}[tool]
                        self.assertEqual(len(installed), expected_count)
                        for path in installed:
                            # The synthetic darwin-arm64 icloudpd file is not an upstream target.
                            if path.name == "icloudpd-darwin-arm64":
                                continue
                            self.assertEqual(path.read_bytes(), b"verified executable")
                            if path.suffix != ".exe":
                                self.assertTrue(os.access(path, os.X_OK))
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("checksum mismatch", result.stderr)
                        self.assertEqual({p: p.read_bytes() for p in before}, before)

    def test_updaters_replace_symlinks_without_touching_targets(self):
        for target_is_directory in (False, True):
            self.check_symlink_install(target_is_directory)

    def check_symlink_install(self, target_is_directory):
        for tool, destination in (("rclone", "rclone-linux-amd64"),
                                  ("icloudpd", "icloudpd-linux-amd64"),
                                  ("osxphotos", "osxphotos-darwin-arm64")):
            with self.subTest(tool=tool, directory=target_is_directory):
                root, tools, downloads, marker, env = self.fixture(tool)
                outside = root / "outside"
                if target_is_directory:
                    outside.mkdir()
                    (outside / "sentinel").write_bytes(b"sentinel")
                else:
                    outside.write_bytes(b"sentinel")
                installed = tools / tool / destination
                installed.unlink()
                installed.symlink_to(outside)
                manifest = root / "SHA256SUMS"
                lines = []
                for name, data in self.artifacts(tool):
                    (downloads / name).write_bytes(data)
                    lines.append(f"{hashlib.sha256(data).hexdigest()}  {name}\n")
                manifest.write_text("".join(lines))
                env["PHOTO_COPY_TOOL_CHECKSUMS"] = str(manifest)
                result = subprocess.run(["bash", str(tools / tool / "update.sh")], env=env, capture_output=True, text=True, check=False)
                self.assertEqual(result.returncode, 0, result.stderr)
                if target_is_directory:
                    self.assertEqual([p.name for p in outside.iterdir()], ["sentinel"])
                    self.assertEqual((outside / "sentinel").read_bytes(), b"sentinel")
                else:
                    self.assertEqual(outside.read_bytes(), b"sentinel")
                self.assertFalse(installed.is_symlink())
                self.assertEqual(installed.read_bytes(), b"verified executable")
                self.assertFalse(marker.exists())

    def test_checksum_manifest_rejects_missing_and_duplicate_entries(self):
        for manifest_text in ("", "0" * 64 + "  payload\n" + "0" * 64 + "  payload\n"):
            with self.subTest(manifest=manifest_text):
                root, tools, _, _, env = self.fixture("rclone")
                manifest = root / "SHA256SUMS"
                manifest.write_text(manifest_text)
                payload = root / "payload"
                payload.write_bytes(b"data")
                env["PHOTO_COPY_TOOL_CHECKSUMS"] = str(manifest)
                result = subprocess.run(["bash", "-c", 'source "$1"; require_checksums; verify_download "$2" payload', "bash", str(tools / "verify-download.sh"), str(payload)], env=env, capture_output=True, text=True, check=False)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Missing or ambiguous", result.stderr)


if __name__ == "__main__":
    unittest.main()

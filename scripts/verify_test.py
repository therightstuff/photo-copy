"""Verify runner arguments cannot silently widen the selected check set."""
from pathlib import Path
import subprocess
import unittest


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

import importlib.util
import subprocess
import unittest
from pathlib import Path
import tempfile
from unittest.mock import patch

import yaml

spec = importlib.util.spec_from_file_location("image_selftest", Path(__file__).with_name("selftest.py"))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


class SelftestTests(unittest.TestCase):
    def manifest(self):
        return {"image": "tool/fixture", "source": {"type": "platform-built"}, "selftest": {"commands": [
            {"name": "first", "command": ["python", "-c", 'print("$literal; arg")']},
            {"name": "second", "command": ["node", "--version"]},
        ]}}

    def test_all_checks_preserve_argv_and_cleanup(self):
        manifest = self.manifest()
        with patch.object(runner.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, stdout="0\n")) as run:
            runner.run_checks(manifest, "registry/image:candidate")
        calls = run.call_args_list
        self.assertEqual(len(calls), 8)
        for offset in (0, 4):
            create, start, wait, remove = [c.args[0] for c in calls[offset:offset + 4]]
            self.assertIn("--read-only", create)
            self.assertEqual(create[create.index("--network") + 1], "none")
            self.assertEqual(create[-len(manifest["selftest"]["commands"][offset // 4]["command"]) - 1:],
                             [manifest["selftest"]["commands"][offset // 4]["command"][0], "registry/image:candidate",
                              *manifest["selftest"]["commands"][offset // 4]["command"][1:]])
            self.assertEqual(start[-1], remove[-1])
            self.assertEqual(wait[-1], remove[-1])
        self.assertNotEqual(calls[1].args[0][-1], calls[5].args[0][-1])

    def test_container_exit_code_is_required_even_if_attach_succeeds(self):
        with patch.object(runner.subprocess, "run", side_effect=[None, None, subprocess.CompletedProcess([], 0, stdout="7\n"), None]) as run:
            with self.assertRaises(subprocess.CalledProcessError) as failure:
                runner.run_checks(self.manifest(), "registry/image:candidate")
            self.assertEqual(failure.exception.returncode, 7)
            self.assertEqual(run.call_args.args[0][:2], ["docker", "rm"])

    def test_failure_and_timeout_stop_publication_and_cleanup(self):
        for error in (subprocess.CalledProcessError(9, "docker"), subprocess.TimeoutExpired("docker", 180)):
            with self.subTest(error=type(error).__name__), patch.object(runner.subprocess, "run", side_effect=[None, error, None]) as run:
                with self.assertRaises(type(error)):
                    runner.run_checks(self.manifest(), "registry/image:candidate")
                self.assertEqual(run.call_count, 3)
                self.assertEqual(run.call_args.args[0][:2], ["docker", "rm"])

    def test_invalid_second_command_stops_before_docker(self):
        for value in (" ", "a\nb", "a\rb", "a\x00b"):
            manifest = self.manifest()
            manifest["selftest"]["commands"][1]["command"][1] = value
            with self.subTest(value=value), patch.object(runner.subprocess, "run") as run:
                with self.assertRaises(ValueError):
                    runner.run_checks(manifest, "registry/image:candidate")
                run.assert_not_called()

    def test_catalog_has_valid_independent_checks_or_explicit_exemption(self):
        root = Path(__file__).resolve().parents[3]
        for path in sorted((root / "images").glob("*/*/manifest.yaml")):
            with self.subTest(image=str(path.parent)):
                manifest = yaml.safe_load(path.read_text(encoding="utf-8-sig"))
                runner.selftest_commands(manifest)
                runner.behavioral_acceptance_specs(manifest)

    def test_behavioral_acceptance_runs_against_candidate_image_and_stays_in_repo(self):
        root = Path(__file__).resolve().parents[3]
        with tempfile.TemporaryDirectory() as evidence_parent, \
                patch.object(runner.tempfile, "mkdtemp", return_value=str(Path(evidence_parent) / "runtime-contract")) as mkdtemp, \
                patch.object(runner.subprocess, "run") as run:
            runner.run_behavioral_acceptances({"image": "judger/fixture", "selftest": {"behavioral": [
                {"name": "runtime-contract", "script": "deploy/tests/static-scan-runtime.py", "timeout_seconds": 300},
            ]}}, "registry.example/image@sha256:" + "a" * 64)
            run.assert_called_once()
            argv = run.call_args.args[0]
            self.assertEqual(argv[0], runner.sys.executable)
            self.assertEqual(Path(argv[1]), root / "deploy/tests/static-scan-runtime.py")
            self.assertEqual(argv[2:5], ["--image", "registry.example/image@sha256:" + "a" * 64,
                                        "--evidence-dir"])
            self.assertEqual(run.call_args.kwargs["cwd"], root)
            self.assertEqual(run.call_args.kwargs["timeout"], 300)
            self.assertTrue(Path(argv[5]).is_relative_to(Path(evidence_parent)))
            self.assertEqual(mkdtemp.call_args.kwargs["dir"], root / ".tmp/image-acceptance")

    def test_behavioral_acceptance_rejects_repository_escape_before_execution(self):
        with patch.object(runner.subprocess, "run") as run:
            with self.assertRaises(ValueError):
                runner.run_behavioral_acceptances({"image": "judger/fixture", "selftest": {"behavioral": [
                    {"name": "escape", "script": "../../outside.py", "timeout_seconds": 10},
                ]}}, "registry.example/image@sha256:" + "a" * 64)
            run.assert_not_called()

    def test_invalid_argv_rejected_before_docker(self):
        manifest = self.manifest()
        manifest["selftest"]["commands"][1]["command"] = "sh -c true"
        with patch.object(runner.subprocess, "run") as run:
            with self.assertRaises(ValueError):
                runner.run_checks(manifest, "registry/image:candidate")
            run.assert_not_called()


if __name__ == "__main__":
    unittest.main()

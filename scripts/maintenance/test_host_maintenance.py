"""Real flock contention and reboot handoff tests; never invoke APT or reboot."""

import errno
import fcntl
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import Mock, patch


SCRIPT = Path(__file__).with_name("host-maintenance.py")
SPEC = importlib.util.spec_from_file_location("host_maintenance", SCRIPT)
maintenance = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(maintenance)
BOOT = "12345678-1234-1234-1234-123456789abc\n"
OLD_BOOT = "12345678-1234-1234-1234-000000000000\n"


class HostMaintenanceTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="stacklab-host-maintenance-test-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name).resolve()
        self.lock = self.root / maintenance.LOCK_NAME
        self.lock.touch(mode=0o600)
        self.boot = self.root / "boot_id"
        self.boot.write_text(BOOT)
        self.required = self.root / "reboot-required"
        self.marker = self.root / maintenance.REBOOT_NAME
        self.reboot = Mock(return_value=subprocess.CompletedProcess([], 0))
        self.audit = Mock(return_value=subprocess.CompletedProcess([], 0, stdout="", stderr=""))

    def run_guard(self, command=None, **options):
        return maintenance.run_maintenance(
            self.root, options.pop("wait_seconds", 0), command or [sys.executable, "-c", "pass"],
            boot_id_path=self.boot, reboot_required_path=self.required,
            reboot_runner=self.reboot, audit_runner=self.audit, **options)

    def start_process(self, program, *args):
        child = subprocess.Popen([sys.executable, "-u", "-c", program, *map(str, args)],
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

        def cleanup():
            if child.poll() is None:
                child.kill()
            child.communicate(timeout=5)
        self.addCleanup(cleanup)
        return child

    def test_timeout_does_not_run_command_or_reboot(self):
        locker = self.start_process(
            "import fcntl,sys,time; f=open(sys.argv[1],'r+'); "
            "fcntl.flock(f,fcntl.LOCK_SH); print('ready',flush=True); time.sleep(20)", self.lock)
        self.assertEqual(locker.stdout.readline().strip(), "ready")
        runner = Mock()
        started = time.monotonic()
        with self.assertRaises(maintenance.MaintenanceBusy):
            self.run_guard(wait_seconds=0.15, command_runner=runner, reboot_if_required=True)
        self.assertGreaterEqual(time.monotonic() - started, 0.13)
        self.assertLess(time.monotonic() - started, 2)
        runner.assert_not_called()
        self.reboot.assert_not_called()

    def test_waits_until_real_shared_lock_is_released(self):
        locker = self.start_process(
            "import fcntl,sys,time; f=open(sys.argv[1],'r+'); "
            "fcntl.flock(f,fcntl.LOCK_SH); print('ready',flush=True); time.sleep(.2)", self.lock)
        self.assertEqual(locker.stdout.readline().strip(), "ready")
        self.assertEqual(self.run_guard(wait_seconds=2), 0)
        self.assertEqual(locker.wait(timeout=2), 0)

    def start_guarded_waiter(self):
        ready = self.root / "ready"
        release = self.root / "release"
        child_program = (
            "from pathlib import Path; import sys,time,os,json; "
            "fds=[]\nfor fd in range(64,256):\n"
            " try:\n  info=os.fstat(fd); fds.append([fd,info.st_dev,info.st_ino])\n"
            " except OSError: pass\n"
            "Path(sys.argv[1]).write_text(json.dumps(fds)); "
            "\nwhile not Path(sys.argv[2]).exists(): time.sleep(.02)"
        )
        wrapper_program = (
            "import importlib.util,sys; from pathlib import Path; "
            "s=importlib.util.spec_from_file_location('guard',sys.argv[1]); "
            "m=importlib.util.module_from_spec(s); s.loader.exec_module(m); "
            "sys.exit(m.run_maintenance(sys.argv[2],0,[sys.executable,'-c',sys.argv[4],"
            "sys.argv[5],sys.argv[6]],boot_id_path=Path(sys.argv[3])))"
        )
        wrapper = self.start_process(wrapper_program, SCRIPT, self.root, self.boot,
                                     child_program, ready, release)
        deadline = time.monotonic() + 5
        while not ready.exists() and wrapper.poll() is None and time.monotonic() < deadline:
            time.sleep(.02)
        self.assertTrue(ready.exists(), "fixture child did not start")
        self.addCleanup(release.touch)
        return wrapper, ready, release

    def test_exclusive_lock_remains_held_for_entire_child_process(self):
        wrapper, ready, release = self.start_guarded_waiter()
        info = self.lock.stat()
        self.assertTrue(any(fd >= 64 and dev == info.st_dev and inode == info.st_ino
                            for fd, dev, inode in json.loads(ready.read_text())),
                        "child did not inherit the host lock at a high FD")
        with self.lock.open("r+") as other:
            for operation in (fcntl.LOCK_SH, fcntl.LOCK_EX):
                with self.assertRaises(OSError) as caught:
                    fcntl.flock(other, operation | fcntl.LOCK_NB)
                self.assertIn(caught.exception.errno, (errno.EAGAIN, errno.EACCES))
            release.touch()
            self.assertEqual(wrapper.wait(timeout=5), 0)
            fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_sigterm_parent_waits_for_child_without_releasing_lock(self):
        wrapper, _ready, release = self.start_guarded_waiter()
        wrapper.send_signal(signal.SIGTERM)
        time.sleep(.1)
        self.assertIsNone(wrapper.poll(), "wrapper exited while its child was still running")
        with self.lock.open("r+") as other:
            with self.assertRaises(OSError):
                fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)
            release.touch()
            self.assertEqual(wrapper.wait(timeout=5), 143)
            fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_command_receives_literal_argv_without_shell(self):
        output = self.root / "argv.json"
        injected = self.root / "must-not-exist"
        arguments = ["two words", "$(touch " + str(injected) + ")", "; exit 91", "$HOME", "--literal"]
        command = [sys.executable, "-c", "import json,sys; open(sys.argv[1],'w').write(json.dumps(sys.argv[2:]))",
                   str(output), *arguments]
        self.assertEqual(self.run_guard(command), 0)
        self.assertEqual(json.loads(output.read_text()), arguments)
        self.assertFalse(injected.exists())

    def test_failed_or_signalled_command_does_not_reboot(self):
        self.required.touch()
        for returncode, expected in [(37, 37), (-15, 143)]:
            with self.subTest(returncode=returncode):
                runner = Mock(return_value=subprocess.CompletedProcess([], returncode))
                self.assertEqual(self.run_guard(command_runner=runner, reboot_if_required=True), expected)
                self.assertFalse(self.marker.exists())
        self.reboot.assert_not_called()
        self.audit.assert_not_called()

    def test_success_without_reboot_flag_or_required_file_does_not_reboot(self):
        self.assertEqual(self.run_guard(reboot_if_required=True), 0)
        self.required.touch()
        self.assertEqual(self.run_guard(), 0)
        self.assertFalse(self.marker.exists())
        self.reboot.assert_not_called()
        self.audit.assert_not_called()

    def test_success_persists_readable_current_marker_before_request_under_lock(self):
        self.required.touch()

        def reboot(command, **kwargs):
            self.assertEqual(command, maintenance.REBOOT_COMMAND)
            self.assertEqual(self.marker.read_text(), BOOT)
            self.assertEqual(self.marker.stat().st_mode & 0o777, 0o644)
            self.assertTrue(kwargs["close_fds"])
            with self.lock.open("r+") as other:
                with self.assertRaises(OSError):
                    fcntl.flock(other, fcntl.LOCK_SH | fcntl.LOCK_NB)
            return subprocess.CompletedProcess(command, 0)
        self.reboot.side_effect = reboot
        self.assertEqual(self.run_guard(reboot_if_required=True), 0)
        self.audit.assert_called_once()
        self.assertEqual(self.marker.read_text(), BOOT)
        self.assertEqual(list(self.root.glob("*.tmp-*")), [])
        runner = Mock()
        with self.assertRaises(maintenance.MaintenanceBusy):
            self.run_guard(command_runner=runner)
        runner.assert_not_called()

    def test_package_audit_failure_or_diagnostics_prevent_reboot_marker(self):
        self.required.touch()
        for result in [subprocess.CompletedProcess([], 1, stdout="", stderr="failed"),
                       subprocess.CompletedProcess([], 0, stdout="unconfigured package", stderr=""),
                       FileNotFoundError(errno.ENOENT, "missing"),
                       subprocess.TimeoutExpired(maintenance.AUDIT_COMMAND, 60)]:
            with self.subTest(result=result):
                self.audit.side_effect = result if isinstance(result, Exception) else None
                self.audit.return_value = result
                with self.assertRaises(maintenance.MaintenanceError):
                    self.run_guard(reboot_if_required=True)
                self.assertFalse(self.marker.exists())
                self.reboot.assert_not_called()

    def test_current_marker_refuses_command_even_without_reboot_option(self):
        self.marker.write_text(BOOT.upper())
        runner = Mock()
        with self.assertRaises(maintenance.MaintenanceBusy):
            self.run_guard(command_runner=runner)
        runner.assert_not_called()
        self.assertEqual(self.marker.read_text(), BOOT.upper())

    def test_old_boot_marker_is_ignored_and_replaced_only_when_reboot_needed(self):
        self.marker.write_text(OLD_BOOT)
        self.assertEqual(self.run_guard(), 0)
        self.assertEqual(self.marker.read_text(), OLD_BOOT)
        self.required.touch()
        self.assertEqual(self.run_guard(reboot_if_required=True), 0)
        self.assertEqual(self.marker.read_text(), BOOT)

    def test_rejected_or_unavailable_reboot_removes_own_marker_and_releases_lock(self):
        self.required.touch()
        for outcome in [subprocess.CompletedProcess([], 1), FileNotFoundError(errno.ENOENT, "missing")]:
            with self.subTest(outcome=outcome):
                self.reboot.side_effect = outcome if isinstance(outcome, Exception) else None
                self.reboot.return_value = outcome
                with self.assertRaises(maintenance.MaintenanceError):
                    self.run_guard(reboot_if_required=True)
                self.assertFalse(self.marker.exists())
                with self.lock.open("r+") as other:
                    fcntl.flock(other, fcntl.LOCK_EX | fcntl.LOCK_NB)

    def test_failed_reboot_does_not_delete_replaced_marker(self):
        self.required.touch()

        def replacement(*args, **kwargs):
            other = self.root / "replacement"
            other.write_text(BOOT)
            os.replace(other, self.marker)
            return subprocess.CompletedProcess([], 1)
        self.reboot.side_effect = replacement
        with self.assertRaisesRegex(maintenance.MaintenanceError, "marker changed"):
            self.run_guard(reboot_if_required=True)
        self.assertEqual(self.marker.read_text(), BOOT)

    def test_interrupted_reboot_handoff_preserves_marker(self):
        self.required.touch()
        self.reboot.side_effect = KeyboardInterrupt
        with self.assertRaises(KeyboardInterrupt):
            self.run_guard(reboot_if_required=True)
        self.assertEqual(self.marker.read_text(), BOOT)

    def test_missing_symlink_and_nonregular_lock_are_rejected_without_command(self):
        runner = Mock()
        self.lock.unlink()
        with self.assertRaises(FileNotFoundError):
            self.run_guard(command_runner=runner)
        self.assertFalse(self.lock.exists())
        self.lock.symlink_to(self.boot)
        with self.assertRaises(OSError):
            self.run_guard(command_runner=runner)
        self.lock.unlink()
        os.mkfifo(self.lock)
        with self.assertRaises(maintenance.MaintenanceError):
            self.run_guard(command_runner=runner)
        runner.assert_not_called()

    def test_symlink_malformed_and_nonregular_marker_fail_closed(self):
        runner = Mock()
        self.marker.symlink_to(self.boot)
        with self.assertRaises(OSError):
            self.run_guard(command_runner=runner)
        self.marker.unlink()
        for content in ["", BOOT.rstrip(), "corrupt\n", BOOT + "extra"]:
            self.marker.write_text(content)
            with self.assertRaises(maintenance.MaintenanceError):
                self.run_guard(command_runner=runner)
        self.marker.unlink()
        os.mkfifo(self.marker)
        with self.assertRaises(maintenance.MaintenanceError):
            self.run_guard(command_runner=runner)
        runner.assert_not_called()

    def test_lock_replacement_while_waiting_is_rejected(self):
        locker = self.start_process(
            "import fcntl,sys,time,os; from pathlib import Path; f=open(sys.argv[1],'r+'); "
            "fcntl.flock(f,fcntl.LOCK_SH); print('ready',flush=True); time.sleep(.15); "
            "os.unlink(sys.argv[1]); Path(sys.argv[1]).touch()", self.lock)
        self.assertEqual(locker.stdout.readline().strip(), "ready")
        runner = Mock()
        with self.assertRaisesRegex(maintenance.MaintenanceError, "lock file changed"):
            self.run_guard(wait_seconds=2, command_runner=runner)
        runner.assert_not_called()

    def test_marker_created_by_preceding_lock_owner_is_rechecked(self):
        locker = self.start_process(
            "import fcntl,sys,time; from pathlib import Path; f=open(sys.argv[1],'r+'); "
            "fcntl.flock(f,fcntl.LOCK_EX); print('ready',flush=True); time.sleep(.15); "
            "Path(sys.argv[2]).write_text(sys.argv[3])", self.lock, self.marker, BOOT)
        self.assertEqual(locker.stdout.readline().strip(), "ready")
        runner = Mock()
        with self.assertRaises(maintenance.MaintenanceBusy):
            self.run_guard(wait_seconds=2, command_runner=runner)
        runner.assert_not_called()

    def test_cli_root_requirement_validation_and_exit_codes(self):
        with patch.object(os, "geteuid", return_value=1000), patch("sys.stderr", new_callable=io.StringIO):
            with patch.object(maintenance, "run_maintenance") as run:
                self.assertEqual(maintenance.main(["--", "never-run"]), 77)
                run.assert_not_called()
        with patch.object(os, "geteuid", return_value=0), patch("sys.stderr", new_callable=io.StringIO):
            for failure, expected in [(maintenance.MaintenanceBusy("busy"), 75), (OSError("failed"), 1)]:
                with patch.object(maintenance, "run_maintenance", side_effect=failure):
                    self.assertEqual(maintenance.main(["--", "never-run"]), expected)
            for value in ["-1", "nan", "inf"]:
                with self.assertRaises(SystemExit) as caught:
                    maintenance.main(["--wait-seconds", value, "--", "never-run"])
                self.assertEqual(caught.exception.code, 2)
            with patch.object(maintenance, "run_maintenance", return_value=0) as run:
                self.assertEqual(maintenance.main(["--reboot-if-required", "--", "literal", "$HOME"]), 0)
                run.assert_called_once_with(Path("/var/lib/stacklab"), 3600, ["literal", "$HOME"],
                                            reboot_if_required=True)


if __name__ == "__main__":
    unittest.main()

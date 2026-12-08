#!/usr/bin/env python3
"""Run host maintenance exclusively with Stacklab jobs, then coordinate reboot.

The lock file is provisioned for Stacklab separately and must never be replaced.
This wrapper, outside Stacklab's service, holds the exclusive flock while the
command runs. Its child receives argv directly and inherits a high lock FD as a
fallback if the wrapper dies. Normal termination waits for the command to finish.
"""

import argparse
import errno
import fcntl
import math
import os
from pathlib import Path
import re
import secrets
import signal
import stat
import subprocess
import sys
import time


LOCK_NAME = "host-maintenance.lock"
REBOOT_NAME = LOCK_NAME + ".reboot"
BOOT_ID_PATH = Path("/proc/sys/kernel/random/boot_id")
REBOOT_REQUIRED_PATH = Path("/run/reboot-required")
REBOOT_COMMAND = ("/usr/bin/systemctl", "--no-block", "reboot")
AUDIT_COMMAND = ("/usr/bin/dpkg", "--audit")
UUID_LINE = re.compile(rb"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\n\Z")
EXIT_TEMPFAIL = 75
EXIT_NOPERM = 77


class MaintenanceError(Exception):
    pass


class MaintenanceBusy(MaintenanceError):
    pass


def read_boot_id(path):
    with open(path, "rb") as source:
        value = source.read(128)
    if not UUID_LINE.fullmatch(value):
        raise MaintenanceError("Cannot read a valid current boot ID")
    return value.lower()


def open_regular_at(directory_fd, name, flags):
    # O_NONBLOCK also prevents a substituted FIFO from hanging before fstat.
    fd = os.open(name, flags | os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK,
                 dir_fd=directory_fd)
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise MaintenanceError("Maintenance lock and marker must be regular files")
        return fd
    except BaseException:
        os.close(fd)
        raise


def reject_pending_reboot(directory_fd, boot_id):
    try:
        fd = open_regular_at(directory_fd, REBOOT_NAME, os.O_RDONLY)
    except FileNotFoundError:
        return
    try:
        marker = os.read(fd, 128)
    finally:
        os.close(fd)
    if not UUID_LINE.fullmatch(marker):
        raise MaintenanceError("Invalid pending reboot marker; operator review required")
    if marker.lower() == boot_id:
        raise MaintenanceBusy("A reboot is already pending for this boot")


def acquire_exclusive(directory_fd, lock_fd, boot_id, wait_seconds):
    deadline = time.monotonic() + wait_seconds
    while True:
        reject_pending_reboot(directory_fd, boot_id)
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            break
        except OSError as exc:
            if exc.errno not in (errno.EAGAIN, errno.EACCES):
                raise
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise MaintenanceBusy("Timed out waiting for active Stacklab jobs")
        time.sleep(min(0.1, remaining))
    held = os.fstat(lock_fd)
    current = os.stat(LOCK_NAME, dir_fd=directory_fd, follow_symlinks=False)
    if not stat.S_ISREG(current.st_mode) or (held.st_dev, held.st_ino) != (current.st_dev, current.st_ino):
        raise MaintenanceError("Maintenance lock file changed while waiting")
    # The preceding owner may have requested reboot before releasing its lock.
    reject_pending_reboot(directory_fd, boot_id)


def write_reboot_marker(directory_fd, boot_id):
    temporary = REBOOT_NAME + ".tmp-" + secrets.token_hex(12)
    fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC,
                 0o600, dir_fd=directory_fd)
    try:
        with os.fdopen(fd, "wb") as target:
            target.write(boot_id)
            target.flush()
            # Stacklab must be able to read a marker created by root. The state
            # directory remains private; a boot ID is not a credential.
            os.fchmod(target.fileno(), 0o644)
            os.fsync(target.fileno())
            identity = os.fstat(target.fileno())
        os.replace(temporary, REBOOT_NAME, src_dir_fd=directory_fd, dst_dir_fd=directory_fd)
        os.fsync(directory_fd)
        return identity.st_dev, identity.st_ino
    finally:
        try:
            os.unlink(temporary, dir_fd=directory_fd)
        except FileNotFoundError:
            pass


def remove_owned_marker(directory_fd, identity):
    try:
        current = os.stat(REBOOT_NAME, dir_fd=directory_fd, follow_symlinks=False)
    except FileNotFoundError:
        return
    if (current.st_dev, current.st_ino) != identity:
        raise MaintenanceError("Pending reboot marker changed; operator review required")
    os.unlink(REBOOT_NAME, dir_fd=directory_fd)
    os.fsync(directory_fd)


def request_reboot(directory_fd, boot_id, reboot_runner):
    identity = write_reboot_marker(directory_fd, boot_id)
    try:
        result = reboot_runner(REBOOT_COMMAND, check=False, close_fds=True)
    except OSError as exc:
        remove_owned_marker(directory_fd, identity)
        raise MaintenanceError("Could not execute the reboot request") from exc
    if result.returncode != 0:
        remove_owned_marker(directory_fd, identity)
        raise MaintenanceError("The reboot request was rejected")
    # Never remove the marker after accepted reboot, including on interruption.
    # Jobs ignore it on the next boot, closing the lock-release/shutdown gap.


def require_clean_package_state(audit_runner):
    # apt.systemd.daily may return success after an unattended-upgrade failure.
    # A clean package database is an additional reboot prerequisite, not proof
    # that every available update was installed.
    try:
        result = audit_runner(AUDIT_COMMAND, check=False, close_fds=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, timeout=60)
    except (OSError, subprocess.SubprocessError) as exc:
        raise MaintenanceError("Could not verify package state before reboot") from exc
    if result.returncode != 0 or result.stdout:
        raise MaintenanceError("Package state needs review; run dpkg --audit before reboot")


def run_guarded_command(command, *, check=False, close_fds=True, pass_fds=()):
    interrupted = []

    def defer_termination(signum, _frame):
        # apt-daily-upgrade uses KillMode=process: terminating this parent must
        # not abandon an installing child. Let APT finish its normal transaction.
        if not interrupted:
            interrupted.append(signum)
            print("host-maintenance: termination requested; waiting for the maintenance command",
                  file=sys.stderr, flush=True)

    previous = {}
    try:
        for signum in (signal.SIGTERM, signal.SIGINT):
            previous[signum] = signal.signal(signum, defer_termination)
        result = subprocess.run(command, check=check, close_fds=close_fds, pass_fds=pass_fds)
        if interrupted:
            return subprocess.CompletedProcess(command, 128 + interrupted[0])
        return result
    finally:
        for signum, handler in previous.items():
            signal.signal(signum, handler)


def run_maintenance(state_dir, wait_seconds, command, *, reboot_if_required=False,
                    boot_id_path=BOOT_ID_PATH, reboot_required_path=REBOOT_REQUIRED_PATH,
                    command_runner=run_guarded_command, reboot_runner=subprocess.run,
                    audit_runner=subprocess.run):
    if not command or not math.isfinite(wait_seconds) or wait_seconds < 0:
        raise MaintenanceError("A command and a finite nonnegative wait are required")
    boot_id = read_boot_id(boot_id_path)
    directory_fd = os.open(state_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        # No O_CREAT: a missing lock is a provisioning error, not permission to
        # create a root-owned inode that Stacklab cannot open.
        original_fd = open_regular_at(directory_fd, LOCK_NAME, os.O_RDWR)
        try:
            # apt.systemd.daily repurposes FD 3 for its own daily_lock. Keep our
            # inherited descriptor well clear of such low numbered shell FDs.
            lock_fd = fcntl.fcntl(original_fd, fcntl.F_DUPFD_CLOEXEC, 64)
        finally:
            os.close(original_fd)
        try:
            acquire_exclusive(directory_fd, lock_fd, boot_id, wait_seconds)
            result = command_runner(list(command), check=False, close_fds=True, pass_fds=(lock_fd,))
            if result.returncode != 0:
                return result.returncode if result.returncode > 0 else 128 - result.returncode
            if reboot_if_required and Path(reboot_required_path).exists():
                require_clean_package_state(audit_runner)
                request_reboot(directory_fd, boot_id, reboot_runner)
            return 0
        finally:
            os.close(lock_fd)
    finally:
        os.close(directory_fd)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--state-dir", type=Path, default=Path("/var/lib/stacklab"))
    parser.add_argument("--wait-seconds", type=float, default=3600,
                        help="Maximum wait for Stacklab jobs (default: 3600 seconds)")
    parser.add_argument("--reboot-if-required", action="store_true",
                        help="After success, coordinate reboot if /run/reboot-required exists")
    parser.add_argument("command", nargs=argparse.REMAINDER, help="-- COMMAND ARG...")
    args = parser.parse_args(argv)
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        parser.error("a command is required after --")
    if not math.isfinite(args.wait_seconds) or args.wait_seconds < 0:
        parser.error("--wait-seconds must be finite and nonnegative")
    if os.geteuid() != 0:
        print("host-maintenance: root privileges are required", file=sys.stderr)
        return EXIT_NOPERM
    try:
        return run_maintenance(args.state_dir, args.wait_seconds, command,
                               reboot_if_required=args.reboot_if_required)
    except MaintenanceBusy as exc:
        print(f"host-maintenance: {exc}", file=sys.stderr)
        return EXIT_TEMPFAIL
    except (MaintenanceError, OSError) as exc:
        # Do not log command arguments: maintenance argv may contain credentials.
        print(f"host-maintenance: {exc.__class__.__name__}: {exc.strerror if isinstance(exc, OSError) else exc}",
              file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())

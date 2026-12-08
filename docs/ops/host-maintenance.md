# Host Maintenance Coordination

Stacklab jobs and automatic host package upgrades must not run concurrently.
Updating the Stacklab package restarts its service; updating the kernel can also
require a host reboot. Both can interrupt a container update or backup.

## Shared Exclusion

On supported Unix hosts, Stacklab holds a shared file lock for each admitted job
until the job releases its resources. The persistent file is
`<STACKLAB_DATA_DIR>/host-maintenance.lock`; do not delete, replace or rotate it.
Child backup jobs retain their own lock without releasing the parent update's
protection. Admission fails with a resource conflict while host maintenance owns
the exclusive lock. Stacklab's external self-update helper holds its own shared
lease through package installation, restart verification and job finalization,
so restarting the application does not release that operation's protection.

The opt-in [host-maintenance.py](../../scripts/maintenance/host-maintenance.py)
wrapper waits for an exclusive lock before invoking the host upgrade command. It
keeps that lock across the entire command, including package-triggered Stacklab
restarts. The wrapper runs outside `stacklab.service`. It requires Python 3 and
root, and only opens an existing lock file created by the upgraded application.
An unavailable or invalid lock fails closed. A busy host is deferred after the
configured wait limit without starting package installation. The wrapper defers
a normal termination request until its command finishes, retains the lock, and
skips reboot in that case. Its child inherits a separate lock descriptor. The
example unit uses `KillMode=mixed` so a stop timeout cleans up remaining children
rather than leaving an installer running after the wrapper dies.

Automatic reboots are owned by the wrapper when `--reboot-if-required` is set.
After the upgrade command completes, it checks `/run/reboot-required` and requires
`dpkg --audit` to finish without errors or diagnostics before writing a reboot
marker containing the current boot ID and requesting a reboot. The marker keeps
new jobs blocked after the wrapper releases its lock and before shutdown begins.
After boot, the old marker no longer matches and does not block admission. A
failed reboot request removes its marker and reports an error. The stock APT
daily script can return success even when an upgrade was deferred or failed;
inspect unattended-upgrades logs for individual package outcomes. If an operator
cancels an accepted reboot, they must confirm that no shutdown remains scheduled
before removing `<STACKLAB_DATA_DIR>/host-maintenance.lock.reboot`.

This coordinates automatic host upgrades. Manual `apt`, `dpkg`, service restarts,
and forced shutdowns do not acquire the lock automatically. Run planned manual
upgrades through the same wrapper. Do not put this wrapper in a global dpkg hook:
Stacklab's existing self-update job already drains application jobs and invokes
its own package helper, so trying to acquire an exclusive lock from that child
would deadlock against its parent job's shared lock.

## Debian Installation

Install a Stacklab version with host-maintenance admission support first. Check
that the service is ready and its lock file exists. Adapt every `--state-dir` to
the effective `STACKLAB_DATA_DIR` if it differs from `/var/lib/stacklab`.

The package ships the wrapper and examples under `/usr/lib/stacklab/maintenance`.
The examples are opt-in and do not replace operator policy during package
upgrades. Review the current units with `systemctl cat apt-daily.service
apt-daily-upgrade.service apt-daily.timer apt-daily-upgrade.timer` before applying:

```bash
sudo install -d /etc/systemd/system/apt-daily-upgrade.service.d
sudo install -d /etc/systemd/system/apt-daily.timer.d /etc/systemd/system/apt-daily-upgrade.timer.d
sudo install -m 0644 /usr/lib/stacklab/maintenance/examples/apt-daily-upgrade.service.conf /etc/systemd/system/apt-daily-upgrade.service.d/stacklab.conf
sudo install -m 0644 /usr/lib/stacklab/maintenance/examples/apt-daily.timer.conf /etc/systemd/system/apt-daily.timer.d/stacklab.conf
sudo install -m 0644 /usr/lib/stacklab/maintenance/examples/apt-daily-upgrade.timer.conf /etc/systemd/system/apt-daily-upgrade.timer.d/stacklab.conf
sudo install -m 0644 /usr/lib/stacklab/maintenance/examples/99stacklab-host-maintenance.conf /etc/apt/apt.conf.d/99stacklab-host-maintenance
sudo systemctl daemon-reload
sudo systemctl restart apt-daily.timer apt-daily-upgrade.timer
```

The APT override disables unattended-upgrades' independent reboot request. The
guarded service still reboots automatically when required, under the same
exclusion as installation. Install the service override and APT override together.
Security package selection and automatic upgrade eligibility remain unchanged.

The example schedule uses host-local time: package metadata at 07:00, installation
at 07:30, with no randomized delay. This separates installation from container
updates at 06:17. Backup windows at 03:10–04:50 and the Sunday repository check at
05:00 remain unchanged. The lock also protects unusually long or manual jobs;
the time separation alone is not the safety mechanism. Existing persistent-timer
catch-up behavior is retained and uses the same lock.

## Verification

Inspect the effective service command and timers with `systemctl cat` and
`systemctl list-timers`; use `apt-config dump` to confirm that the independent
unattended reboot is disabled. A guard timeout is recorded in the system journal
and exits with status 75; the example unit treats it as a deferred run. After an
upgrade, verify Stacklab readiness, container health, and monitoring targets.

Run the wrapper tests without touching host packages or rebooting:

```bash
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/maintenance -p 'test_*.py' -v
```

Do not invoke the installed upgrade service or its reboot option merely to test
configuration. Use isolated temporary state and a harmless command for lock
checks; the regression tests cover reboot handoff with mocked commands.

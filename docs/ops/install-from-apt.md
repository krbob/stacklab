# Install From APT

This document describes the supported Debian-family install path using the
published Stacklab APT repository.

This is the primary recommended production path for Debian-family hosts.

Supported scope:

- Debian-family hosts running `systemd`
- fresh package-managed installs
- package-managed upgrades
- `amd64` primary, `arm64` also supported

Unsupported transitions:

- migration from an existing tarball-based `/opt/stacklab` install
- switching an existing package-managed install to the tarball layout

## Repository Key

Install the published Stacklab APT signing key:

```bash
sudo mkdir -p /usr/share/keyrings
curl -fsSL https://krbob.github.io/stacklab/apt/stacklab-archive-keyring.gpg \
  | sudo tee /usr/share/keyrings/stacklab-archive-keyring.gpg >/dev/null
```

## Stable Channel

Add the stable channel:

```bash
arch="$(dpkg --print-architecture)"
echo "deb [arch=${arch} signed-by=/usr/share/keyrings/stacklab-archive-keyring.gpg] https://krbob.github.io/stacklab/apt stable main" \
  | sudo tee /etc/apt/sources.list.d/stacklab.list
```

Then install:

```bash
sudo apt-get update
sudo apt-get install stacklab
```

## Nightly Channel

If you want the nightly prerelease channel instead:

```bash
arch="$(dpkg --print-architecture)"
echo "deb [arch=${arch} signed-by=/usr/share/keyrings/stacklab-archive-keyring.gpg] https://krbob.github.io/stacklab/apt nightly main" \
  | sudo tee /etc/apt/sources.list.d/stacklab.list
```

Then install:

```bash
sudo apt-get update
sudo apt-get install stacklab
```

## First Run

The package intentionally does not ship a default password. Before exposing the
service, initialize the local operator password, choose HTTPS or a local-only
plain-HTTP access path, verify readiness, and remove the temporary bootstrap
secret from the service environment:

- [First Run After an APT Install](first-run.md)

Until that initialization succeeds, login returns `503 auth_not_configured`.

## Upgrades

For backup-enabled installations, also review [Backup Helper Upgrades](#backup-helper-upgrades).

For normal repository-backed upgrades:

```bash
sudo apt-get update
sudo apt-get install stacklab
```

For a local package artifact:

```bash
sudo apt-get install ./stacklab_<version>_<arch>.deb
```

Install and upgrade automatically ensure that `stacklab` can write to
`/srv/stacklab` and its `stacks`, `config`, and `data` directories, including
existing directories owned by another user. The package installs the required
ACL tools and grants access without changing those owners or recursively
altering container data permissions. These workspace parents must be real
directories on a filesystem supporting POSIX ACLs.

For other Linux distributions or manual host-native installs, use the tarball
flow instead:

- [install-from-tarball.md](install-from-tarball.md)

## Notes

- The package layout is Debian-native:
  - `/usr/lib/stacklab`
  - `/etc/stacklab/stacklab.env`
  - `/srv/stacklab`
  - `/var/lib/stacklab`
- The package also installs the Docker admin helper binary:
  - `/usr/lib/stacklab/bin/stacklab-docker-admin-helper`
- The package also installs the workspace repair helper binary:
  - `/usr/lib/stacklab/bin/stacklab-workspace-admin-helper`
- The package also installs the Stacklab self-update helper binary:
  - `/usr/lib/stacklab/bin/stacklab-self-update-helper`
- The package also installs the backup helper:
  - `/usr/lib/stacklab/bin/stacklab-backup-helper`
  - root-owned preparation storage at `/var/lib/stacklab-backup-helper`
- A sample `sudoers` allowlist is installed at:
  - `/usr/share/stacklab/examples/stacklab-docker-admin.sudoers.example`
  - `/usr/share/stacklab/examples/stacklab-workspace-admin.sudoers.example`
  - `/usr/share/stacklab/examples/stacklab-self-update.sudoers.example`
  - `/usr/share/stacklab/examples/stacklab-backup.sudoers.example`
- Project and third-party licensing information is installed at:
  - `/usr/share/doc/stacklab/copyright`
  - `/usr/share/doc/stacklab/NOTICE`
- The package depends on:
  - `acl`
  - `adduser`
  - `systemd`
  - Docker Engine and Docker CLI
  - Compose
  - `git`
  - `restic`, `rclone`, GNU `tar`, and `openssh-client`
  - `ca-certificates` is recommended for repository HTTPS trust
- After install, adjust `/etc/stacklab/stacklab.env` as needed and start or
  restart the service with `systemctl`.
- Docker daemon apply remains opt-in:
  - set `STACKLAB_DOCKER_ADMIN_HELPER_PATH`
  - set `STACKLAB_DOCKER_ADMIN_USE_SUDO=true`
  - set `STACKLAB_DOCKER_ADMIN_BACKUP_DIR`
  - install a narrow `sudoers` rule for the helper
  - keep `NoNewPrivileges=false` in `stacklab.service`
  - include `/etc/docker` in the unit `ReadWritePaths`
- Repairing permissions inside existing stack/config payloads remains opt-in;
  the package handles the four workspace parents automatically:
  - set `STACKLAB_WORKSPACE_ADMIN_HELPER_PATH`
  - set `STACKLAB_WORKSPACE_ADMIN_USE_SUDO=true`
  - optionally set `STACKLAB_WORKSPACE_ADMIN_REPAIR_STRATEGY=acl` when
    container-owned files should keep their owner and receive an ACL grant
    for the Stacklab service user instead of being chowned
  - the ACL strategy grants `rw` to regular files, retains `x` only for files
    whose current mode is executable, and grants access plus inheritable `rwx`
    permissions to directories
  - after a stack removal fails on directory permissions, open the failed job
    in **Audit log**. **Repair access and retry removal** shows the remaining
    targets and uses the same helper and repair strategy. This operation grants
    access to directories inside the selected stack's config or data tree.
    Upgrade the helper together with the service and frontend.
  - when invoked through `sudo`, the helper grants access to the authenticated
    caller recorded by sudo in `SUDO_UID`/`SUDO_GID`; it does not infer the
    Stacklab identity from a stack or config directory owner
  - keep the helper sudoers allowlist restricted to the Stacklab service
    account; every authorized caller becomes the target identity for repairs
  - direct execution without `sudo` uses the helper process's effective UID/GID
  - install the system `acl` package when using the ACL strategy, so
    `setfacl` is available to the helper
  - install a narrow `sudoers` rule for the helper
  - keep `/etc/stacklab/stacklab.env` root-owned; the helper reads
    `STACKLAB_ROOT` from that file, falls back to the root-owned
    `stacklab.service` environment for older installs, and deliberately
    ignores sudo environment overrides
  - keep `NoNewPrivileges=false` in `stacklab.service`
- Stacklab self-update also remains opt-in:
  - set `STACKLAB_SELF_UPDATE_HELPER_PATH`
  - set `STACKLAB_SELF_UPDATE_USE_SUDO=true`
  - optionally override `STACKLAB_SELF_UPDATE_PACKAGE_NAME`
  - optionally override `STACKLAB_SELF_UPDATE_HEALTH_URL`
  - install a narrow `sudoers` rule for the helper
  - keep `NoNewPrivileges=false` in `stacklab.service`
  - keep `ProtectSystem=full`; the self-update helper is launched through a transient `systemd-run` unit so `dpkg` can update `/etc` and `/usr` without relaxing the main Stacklab service sandbox

## Managed hosts entries

Open **Host → Manage /etc/hosts** to inspect the server file and preview changes.
Writing is opt-in. Anyone with administrative access to Stacklab can redirect
host name resolution once this is enabled. Keep the helper and its parent
directories under root control. Review the packaged rule, then install it.

```bash
rule=/usr/share/stacklab/examples/stacklab-hosts.sudoers.example
sudo visudo -cf "$rule"
sudo install -o root -g root -m 0440 "$rule" /etc/sudoers.d/stacklab-hosts
```

Set the following in `/etc/stacklab/stacklab.env` and restart the service with
`sudo systemctl restart stacklab`.

```dotenv
STACKLAB_HOSTS_HELPER_PATH=/usr/lib/stacklab/bin/stacklab-hosts-helper
```

For a tarball installation use the matching `systemd/stacklab-hosts.sudoers.example`
from the release and the helper under `/opt/stacklab/app/current/bin/`.
Keep `ProtectSystem=full` on the main service. The fixed sudo commands start
short-lived systemd services for status and apply. The host file must be a
regular file that allows atomic replacement.

### Moving an existing entry

1. Under **Current /etc/hosts**, select the existing line, for example the
   address and aliases used by an S3 endpoint. Check whether another tool
   such as cloud-init owns that line before moving it.
2. Select **Preview changes**. Verify that the line moves into the block
   between `# BEGIN STACKLAB` and `# END STACKLAB` and retains its aliases
   and inline comment. Unselected lines outside the block stay in place.
3. Choose **Save and apply**. The source is `$STACKLAB_ROOT/config/host/hosts`.
   It contains the managed lines without markers. Use the Config page to
   review and commit this file if appropriate. Git changes require explicit
   review and activation on the Hosts page.

Both files must be UTF-8 text up to 256 KiB. Each managed name or alias must
be unique, even across address families. Localhost names are reserved.
Only valid unicast mappings outside the block are offered for import.
An empty draft removes the block. The source is saved first. If activation
fails, reload both files, resolve the reported problem and preview again.
For a failed import, reselect the same line to finish moving it.

Use **Preview previous version** to restore the previous server file and
synchronize the source with its managed section. The helper keeps one private
backup in `/var/lib/stacklab-hosts/previous.json`. Restore is available only
while the active file matches the last applied version. A restore also
backs up the version it replaces. If the file changed externally, reconcile
it manually before applying any more changes.

## Repository Retention

The APT repository is an install and update channel, not the long-term release
archive.

Current publication policy:

- `stable` keeps the newest 6 package versions in the APT pool
- `nightly` keeps the newest 7 package versions in the APT pool
- older GitHub Releases remain the release archive for manual rollback and
  investigation
- nightly GitHub prereleases are pruned separately by the nightly workflow,
  keeping the newest 14 nightly prereleases

The retention count can be overridden when republishing a channel with
`scripts/release/publish-apt-repo.sh --keep-versions N`; use `0` to keep all
package versions in that channel.

## Backup Helper Upgrades

The package updates the helper and its example, but does not overwrite an
operator-managed `/etc/sudoers.d/stacklab-backup`. Compare it with
`/usr/share/stacklab/examples/stacklab-backup.sudoers.example` after upgrading,
review the narrow action list, install root:root 0440 and validate with `visudo -cf`.
Old rules can allow backups while denying recovery preparation. The Backups
helper readiness indicator probes every required action and identifies this
condition before services are stopped. See [backup setup](backup-and-recovery.md).

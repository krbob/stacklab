# systemd Deployment

## Purpose

This document defines the supported host-native service model for Stacklab
using `systemd`.

Path note:

- the examples in this document use the manual tarball layout under `/opt/stacklab`
- package-managed Debian-family installs use `/usr/lib/stacklab`, `/etc/stacklab`, `/srv/stacklab`, and `/var/lib/stacklab` instead
- see [install-from-apt.md](install-from-apt.md) and [install-from-tarball.md](install-from-tarball.md) for install-mode-specific paths

It is the operational consequence of:

- ADR 0001: host-native backend deployment
- Compose-first filesystem model
- single-host Linux model with `amd64` primary and `arm64` supported

The runtime model in this document has been validated in staging on:

- Ubuntu `arm64`
- Ubuntu `amd64`
- Debian `amd64`

## Deployment Model

Stacklab runs as:

- one backend service managed by `systemd`
- one static frontend bundle served by that backend
- one SQLite database under `/var/lib/stacklab`

Stacklab itself is **not** deployed as a Docker management container.

## Deployment Paths

| Profile | Application | Managed workspace | Runtime state | Environment |
| --- | --- | --- | --- | --- |
| Debian/APT | `/usr/lib/stacklab` | `/srv/stacklab` | `/var/lib/stacklab` | `/etc/stacklab/stacklab.env` |
| Manual tarball | `/opt/stacklab/app` | `/opt/stacklab` | `/var/lib/stacklab` | `/etc/stacklab/stacklab.env` |

The portable workspace contract uses `<STACKLAB_ROOT>` for its `stacks`,
`config`, `data`, and optional `templates` directories. See
[Filesystem Layout](../architecture/filesystem-layout.md) for the complete
boundary between package files, operator content, and private runtime state.
Logs go to the systemd journal by default.

## Service Account

Recommended dedicated service account:

- user: `stacklab`
- group: `stacklab`

Responsibilities:

- run the backend process
- read and write required paths under the configured `<STACKLAB_ROOT>`
- access Docker via `/var/run/docker.sock`
- read Stacklab service logs from `journald` when `/host` log viewing is enabled

## Permissions Model

Minimum practical permissions for the service account:

- read/write on `<STACKLAB_ROOT>/stacks`
- read/write on `<STACKLAB_ROOT>/config`
- read/write on `<STACKLAB_ROOT>/data` only when destructive actions explicitly require it
- read/write on `/var/lib/stacklab`
- read/write access to `/var/run/docker.sock` via group membership or equivalent host configuration
- read access to `journald`, typically via `systemd-journal` group membership when that group exists

Recommended operational posture:

- avoid running the service as `root`
- prefer membership in the Docker socket-owning group if acceptable on the host
- prefer membership in `systemd-journal` when service log viewing in `/host` should work on the host
- keep permissions explicit rather than broad `0777` directory access
- treat container-created ownership drift as an operator problem to surface and repair explicitly, not as a reason to run the whole web app as `root`
- prefer aligning container `uid:gid` or `PUID/PGID` with the managed workspace where practical

## Runtime Configuration

Recommended environment variables:

| Variable | Example | Purpose |
|---|---|---|
| `STACKLAB_ROOT` | `/opt/stacklab` | Canonical managed root |
| `STACKLAB_DATA_DIR` | `/var/lib/stacklab` | SQLite and runtime files |
| `STACKLAB_HTTP_ADDR` | `127.0.0.1:8080` | Bind address |
| `STACKLAB_WEB_PUSH_SUBJECT` | `mailto:operator@example.com` | Optional Web Push sender contact; use an actual operator email or HTTPS URL |
| `STACKLAB_PUBLIC_URL` | `https://stacklab.example.com` | Optional HTTPS identity used as the Web Push subject when no explicit subject is configured; this does not change the bind address |
| `STACKLAB_LOG_LEVEL` | `info` | Log level |
| `STACKLAB_HOST_PUBLIC_IP_LOOKUP_ENABLED` | `false` | Optional default for Host public IP lookup before the setting is saved in Stacklab |
| `STACKLAB_COOKIE_SECURE` | `true` | Set the session cookie `Secure` flag for HTTPS deployments; Debian package installs enable this by default |
| `STACKLAB_TRUSTED_PROXIES` | `127.0.0.1/32` | Comma-separated direct proxy IP/CIDR allowlist |
| `STACKLAB_TRUSTED_PROXY_SECRET` | `long random value` | Shared hop secret required before forwarded client/protocol headers are accepted |
| `HOME` | `/var/lib/stacklab/home` | Stable writable home for Compose and service runtime |
| `DOCKER_CONFIG` | `/var/lib/stacklab/docker` | Writable Docker config path when `ProtectHome=true` |

Recommended default binding:

- `127.0.0.1:8080` when fronted by a local reverse proxy

Alternative:

- host private interface address when Traefik or another reverse proxy in Docker must reach the service from bridge networking

## Phone Notifications

For Web Push, set `STACKLAB_WEB_PUSH_SUBJECT` in
`/etc/stacklab/stacklab.env` to your operator contact, for example
`mailto:operator@example.com`, or set `STACKLAB_PUBLIC_URL` to your canonical
HTTPS application URL. An explicit subject takes precedence. Restart the
service after changing these values. If neither supplies a sender identity,
the Notifications screen reports Web Push as unavailable until configured.
This setting identifies the sender to the push provider; it does not expose
the panel or change its listening address. Configure the **Application URL**
in Notifications settings separately for links sent through ntfy or Telegram.

Serve the panel over trusted HTTPS. On iOS/iPadOS 16.4 or newer, add it to the
Home Screen, open that installed app, then enable notifications explicitly in
Settings. The backend needs outbound HTTPS access to the browser's push
provider. The panel can remain accessible only through LAN/VPN: a received
notification carries its own safe text, while opening its details requires
access to the panel and normal login. System Focus and offline delivery limits
still apply. Validate delivery using a physical phone outside the LAN before
depending on it for alerts.

The VAPID key pair is generated once at
`<STACKLAB_DATA_DIR>/notifications/push/vapid.json`. Preserve it across restarts
and upgrades; the directory is private (`0700`) and the file is `0600`.
Notification credentials and the SQLite device records also belong to private
runtime state. Natural browser-session expiry leaves the enrolled device
receiving alerts; explicit logout, password changes and device revocation stop
future sends. Notification delivery history records provider acceptance, which
does not prove that the phone displayed the message.

Upgrading migrates notification tokens into private credential files and
removes the older database settings that contained plaintext tokens. Before an
upgrade, retain a protected backup of the complete private state. Rolling back
to a version that predates this migration requires restoring that prior private
state backup; copying back only the old executable does not restore its
notification credentials. Credentials, VAPID private keys and browser
subscriptions must never be included in exported configuration or support
bundles.

If the private VAPID key is unreadable or damaged, Stacklab keeps the panel and
other notification channels running and reports `vapid_key_unavailable`.
It does not replace an invalid key automatically. Stop Stacklab, restore
`notifications/push/vapid.json` from a protected backup of this instance, or
repair its ownership and permissions (`0700` directories, `0600` file, readable
by the Stacklab service user), then restart. Restoring the original key preserves
existing device subscriptions. If no valid backup exists, move the damaged file
to protected storage while the service is stopped, then restart to generate a
new key. Revoke the old devices and enable notifications again on every browser
or Home Screen app; subscriptions created with the previous key cannot be used
with the replacement.

ntfy is an alternative configured in Notifications settings with a server URL,
topic and optional token. For a self-hosted ntfy server and its native iOS app,
configure the upstream relay and ensure the phone can reach that ntfy server
to retrieve message content. See the [notification delivery
plan](../product/notifications-and-mobile-delivery.md#phone-delivery-choices)
for the native-app/PWA distinction and current provider documentation.

## Manual Tarball systemd Unit

The Debian package installs the maintained unit from
`packaging/debian/stacklab.service`. A manual tarball installation uses the
same service model with tarball-specific paths, for example:

```ini
[Unit]
Description=Stacklab
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
Type=simple
User=stacklab
Group=stacklab
SupplementaryGroups=docker systemd-journal
WorkingDirectory=/opt/stacklab/app/current
Environment=STACKLAB_ROOT=/opt/stacklab
Environment=STACKLAB_DATA_DIR=/var/lib/stacklab
Environment=STACKLAB_HTTP_ADDR=127.0.0.1:8080
Environment=STACKLAB_LOG_LEVEL=info
Environment=HOME=/var/lib/stacklab/home
Environment=DOCKER_CONFIG=/var/lib/stacklab/docker
ExecStart=/opt/stacklab/app/current/bin/stacklab
Restart=on-failure
RestartSec=5
TimeoutStartSec=30
TimeoutStopSec=30
# Keep SSH alive while Stacklab asks restic to clean up its locks.
KillMode=mixed
# Must remain false if any opt-in sudo helper is enabled.
NoNewPrivileges=false
PrivateTmp=true
ProtectSystem=full
ProtectHome=true
ReadWritePaths=/opt/stacklab /var/lib/stacklab /etc/docker

[Install]
WantedBy=multi-user.target
```

## Hardening Notes

The example unit is intentionally conservative and may need adjustment depending on:

- how Docker socket permissions are granted
- whether PTY operations require additional allowances on the host
- which optional privileged helpers are enabled

Recommended hardening goals:

- `NoNewPrivileges=false` when any opt-in privileged helper is enabled through `sudo`
- `PrivateTmp=true`
- read-only system paths where feasible
- explicit `ReadWritePaths`

Potential adjustments:

- relax `ProtectSystem` only for a proven runtime need; Stacklab self-update must not require this because it runs the updater through a transient `systemd-run` unit
- keep `NoNewPrivileges=false` if the Docker admin helper, workspace repair helper, or self-update helper is enabled through `sudo`
- include `/etc/docker` in `ReadWritePaths` if the Docker admin helper is enabled
- when the workspace repair helper runs through `sudo`, keep the canonical
  `STACKLAB_ROOT` in `/etc/stacklab/stacklab.env` or in the root-owned
  `stacklab.service` environment; the helper ignores caller-controlled sudo
  environment overrides
- prefer `Wants=docker.service` over `Requires=docker.service` so Stacklab survives a Docker daemon restart
- do not enable sandboxing blindly before terminal and Docker access are verified end-to-end

## Git Authentication

Git commit and push run as the service account, normally `stacklab`. The
packaged and tarball installs give this account a home at
`/var/lib/stacklab/home`. An operator's working SSH agent or HTTPS login does
not automatically configure Git authentication for this account.

For SSH, configure a key with repository write access and a verified
`known_hosts` entry for the service account. Keep `.ssh` at mode `0700` and
private keys at `0600`, owned by that account. `ProtectHome=true` makes keys
under `/home`, `/root`, or `/run/user` unavailable inside the service; use the
service's own home or another explicitly accessible location. Check existing
accounts with `getent passwd stacklab`, since installers preserve them.

For HTTPS, configure a credential helper available to the service account with
credentials authorized to write the repository. Keep credentials outside the
managed Git workspace and remote URL. Git terminal credential prompts are
disabled in Stacklab, so authentication must work without interactive input.

To check the service account's Git access without pushing changes, run the
following on the host (replace `/srv/stacklab` with the configured workspace
root for a tarball install):

```bash
sudo -u stacklab -H env GIT_TERMINAL_PROMPT=0 \
  git -C /srv/stacklab push --dry-run --no-verify
```

This checks the connection and proposed push, but does not exercise server-side
hooks or prove that every branch protection rule will accept a real push. It
also runs outside the systemd sandbox. If it succeeds while Stacklab fails,
compare the unit's `HOME`, Git/SSH environment, and path restrictions with the
shell environment.

`git_auth_failed` means authentication or repository access was rejected;
`git_host_key_failed` means the SSH server identity could not be verified;
`permission_denied` points to file/key access or ownership. Workspace **Repair
access** only covers managed config and stack files; it does not configure Git
credentials or repair the repository's `.git` directory.

## Service Dependencies

Stacklab depends on:

- Docker Engine
- Compose v2 availability in the host environment, through either:
  - `docker compose`
  - standalone `docker-compose`

Practical packaging note:

- stock Debian may provide Compose through the standalone `docker-compose` package instead of the `docker compose` plugin path
- Stacklab supports both command shapes

Startup behavior recommendation:

- start after Docker when available
- tolerate Docker being temporarily unavailable or restarted
- expose degraded Docker state clearly in logs and UI instead of binding Stacklab lifecycle to `docker.service`
- recover Docker-backed views and actions when Docker becomes available without
  restarting the Stacklab process

## Frontend Asset Serving

The Go backend serves the built frontend bundle configured by
`STACKLAB_FRONTEND_DIST`. Package installs point it at
`/usr/lib/stacklab/frontend/dist`; tarball releases point it at the active
release bundle. A reverse proxy forwards the application, API, and WebSocket
paths to that one backend. Serving a separately deployed frontend is not a
supported production profile.

## Reverse Proxy Integration

Typical deployment:

- Stacklab binds to `127.0.0.1:8080`
- reverse proxy terminates TLS
- reverse proxy forwards to Stacklab

Forwarded headers affect login rate limiting and secure-cookie diagnostics, so
Stacklab accepts them only when two checks pass: the direct peer matches
`STACKLAB_TRUSTED_PROXIES`, and the proxy supplies the exact
`X-Stacklab-Proxy-Secret` configured as `STACKLAB_TRUSTED_PROXY_SECRET`. This
second check is required even for a loopback proxy; otherwise any local process
could forge `X-Forwarded-For` and rotate limiter identities.

Generate a separate value for this hop, for example with
`openssl rand -hex 32`, store it in the private Stacklab environment file and
the reverse proxy's protected configuration, and make the proxy **overwrite**
any client-supplied secret header. A minimal nginx location includes:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Stacklab-Proxy-Secret "replace-with-the-same-random-value";
}
```

If either Stacklab setting or the injected header is absent/wrong, forwarded
headers are ignored and the direct peer is the limiter identity. A correctly
configured proxy therefore separates real client IPs, while an untrusted local
request cannot evade lockout by supplying arbitrary forwarding headers.

Special case:

- if Traefik runs in Docker bridge mode and must reach Stacklab, bind Stacklab to a host address reachable from the container network

Operational caution:

- keep an emergency direct path to Stacklab during setup and upgrades
- do not depend exclusively on a proxy stack that is itself managed by Stacklab without a fallback path

## Manual Tarball First-Time Setup Checklist

1. create directories under `/opt/stacklab`
2. create `/var/lib/stacklab`
3. create `stacklab` service account
4. ensure Docker and Compose are installed on the host
5. grant the service account required access to Docker socket
6. install binary and frontend assets under `/opt/stacklab/app`
7. install and enable the systemd unit
8. initialize password on first launch

Practical shortcut:

- for tarball-based installs and upgrades, prefer the packaged `host-tools/upgrade.sh`
- see [install-from-tarball.md](install-from-tarball.md)

## Upgrade Strategy

Recommended upgrade flow:

1. stop the service
2. unpack the new build into a versioned directory under `/opt/stacklab/app/releases/`
3. repoint `/opt/stacklab/app/current`
4. let Stacklab run its versioned SQLite migrations on first start of the new
   binary; a failed or newer-than-supported schema keeps the service down
5. start the service
6. verify `GET /api/ready` (use `/api/live` only to distinguish a live but
   unready process)

Observed staging note:

- if `ProtectHome=true` is enabled, set explicit writable `HOME` and `DOCKER_CONFIG` paths for the service
- ensure the service account is in the Docker socket-owning group, typically `docker`
- ensure the service account can read `journald`, typically via `systemd-journal`, if `/host` should display Stacklab service logs

Rules:

- stack definitions under `/opt/stacklab/stacks` are not part of the application artifact
- upgrades must not mutate managed stack definitions unless triggered through explicit user actions

## Logging And Diagnostics

Default logging target:

- `journald`

Recommended commands:

```bash
systemctl status stacklab
journalctl -u stacklab -n 200
journalctl -u stacklab -f
```

Logs should include:

- startup configuration summary without secrets
- Docker/Compose availability failures
- job lifecycle milestones
- authentication failures without sensitive details
- `request_id` on HTTP request records for UI-to-journal correlation

## Backup Considerations

For application-level recovery, back up:

- `/var/lib/stacklab`
- `/opt/stacklab/app` for a tarball install when release assets are not
  reproducible from the published artifact

For operator data recovery, back up separately:

- `<STACKLAB_ROOT>/stacks`
- `<STACKLAB_ROOT>/config`
- `<STACKLAB_ROOT>/data`

Stop the service or use a SQLite-aware online backup before copying
`stacklab.db`; treat the database, WAL, and SHM as one recovery set. Workspace
payload data and named Docker volumes require their own consistency plan.

## Failure Modes

### Docker unavailable

Expected behavior:

- Stacklab starts and its core liveness/readiness endpoints remain available
  when DB, lifecycle, and frontend assets are healthy
- System Health reports Docker as degraded and Docker-dependent actions fail
  explicitly
- starting Docker restores runtime views without restarting Stacklab

### SQLite unavailable

Expected behavior:

- if the database cannot be opened or migrated, Stacklab fails fast during
  startup and systemd records the explicit startup error

### Reverse proxy unavailable

Expected behavior:

- Stacklab should still be reachable through its direct bind address if that path is intentionally preserved

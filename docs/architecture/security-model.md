# Security Model

## Purpose

This document defines the v1 security model for Stacklab.

It focuses on realistic controls for a single-host, LAN-only, single-operator system without pretending the risk is low just because the system is not internet-exposed.

## Threat Model

Stacklab must assume the following risks are real:

- an authenticated browser session may be left open on a trusted LAN machine
- `docker.sock` access is effectively privileged host access
- web terminals can amplify XSS and output-injection risks
- filesystem writes can damage or delete stack definitions and data
- reverse proxy exposure on LAN may still allow lateral movement from another device

Stacklab v1 does **not** try to solve:

- hostile multi-tenant access
- public internet exposure as a primary model
- fine-grained RBAC

## Security Principles

- default to host-local trust boundaries, but do not skip authentication
- keep the backend host-native and avoid a privileged management container
- treat terminal access as privileged even in MVP
- prefer explicit allowlists over generic shell execution
- keep filesystem definitions as the source of truth
- avoid logging secrets or raw sensitive file contents

## Authentication

## User Model

v1 supports a single local operator account.

The UI may display a friendly label such as `Local Operator`, but there is no multi-user identity model in v1.

## Password Storage

The application password must be stored as a password hash, not plaintext.

Recommended algorithm:

- `argon2id`

Stored parameters should be explicit so they can be migrated later.

New passwords are validated both during first-run bootstrap and password
changes. They must contain between `12` and `256` Unicode characters. Login
does not reapply that policy, so an installation with an older short password
can still authenticate and migrate it through Settings.

Stacklab generates Argon2id hashes with `64 MiB` memory, `3` iterations,
parallelism `2`, a `16`-byte salt, and a `32`-byte result. Verification parses
the stored hash before invoking Argon2 and fails closed outside these hard
limits:

- memory: `8-128 MiB`
- iterations: `1-10`
- parallelism: `1-8`
- decoded salt and hash: `16-64` bytes each
- complete encoded hash: at most `256` bytes

The version and parameter order are strict, Base64 is decoded canonically, and
invalid or oversized stored values are treated as invalid credentials. These
bounds prevent a corrupted or malicious database value from selecting an
unbounded Argon2 allocation or a panic-inducing zero parameter.

## Login Attempt Control

Repeated failed login attempts from the same client IP are rate-limited with an in-memory lockout.

Default thresholds:

- `STACKLAB_LOGIN_MAX_FAILURES=5`
- `STACKLAB_LOGIN_FAILURE_WINDOW=5m`
- `STACKLAB_LOGIN_LOCKOUT_DURATION=5m`

This protects the single local operator password against simple LAN brute-force attempts. It is intentionally process-local in v1; restarting Stacklab clears the attempt counters.

When Stacklab runs behind a reverse proxy, set both
`STACKLAB_TRUSTED_PROXIES` and `STACKLAB_TRUSTED_PROXY_SECRET`. Stacklab uses
`X-Forwarded-For` for login rate limiting only when the direct peer is on the
allowlist and `X-Stacklab-Proxy-Secret` matches in constant time. Otherwise it
rate-limits by the direct `RemoteAddr`. The same authenticated trust boundary
applies to `X-Forwarded-Proto`. The proxy must overwrite the secret header,
never pass through a value supplied by the client. This allows real clients
behind a correctly configured proxy to receive independent lockout identities
without letting another local process forge arbitrary identities on a trusted
loopback port.

## Session Model

Authenticated browser access uses a signed server-side session represented by a cookie.

Session cookie properties:

- `HttpOnly`
- `SameSite=Strict`
- `Path=/`
- `Secure` when served over HTTPS

`STACKLAB_COOKIE_SECURE=true` is recommended for every HTTPS deployment. The Debian package enables it by default. Manual plain-HTTP lab deployments may leave it disabled, but Stacklab logs a warning when a login request appears to arrive over HTTPS while the cookie `Secure` flag is disabled.

Recommended v1 session limits:

- app session idle timeout: `12h`
- app session absolute lifetime: `7d`

SQLite is authoritative for the sliding idle lease. Authenticated activity
computes a new idle deadline capped by the immutable absolute deadline, but
persists `last_seen_at` and `expires_at` at a bounded interval: half the idle
timeout, capped at one minute. The update atomically checks the previous
`last_seen_at`, the current password generation, and non-revoked state. A
concurrent touch is re-read rather than misclassified as revocation.

The browser cookie expires at the absolute deadline, not at the last persisted
idle deadline. Successful REST authentication and the WebSocket upgrade both
refresh `Set-Cookie`. This prevents a still-active session or long-lived socket
from losing its browser credential because of an older cookie expiry; an idle
cookie that remains present is harmless because every request is still checked
against SQLite.

Storage failures are not authentication failures. A missing, revoked, expired,
or old-password-generation session produces `401` and clears the cookie. A
SQLite read or touch failure produces `500`, preserves the cookie, and allows a
later request to retry. A failed throttled WebSocket persistence does not move
the in-memory `lastPersistedAt` marker.

Each session records the password generation that authenticated it. A password
change increments that generation and revokes all existing sessions in the same
SQLite transaction. The browser's current cookie is cleared and the operator is
sent through a fresh login, so a password change is also an explicit account
recovery boundary.

Rules:

- session expiry should force re-login
- terminal session lifetime is separate from app session lifetime

## Authorization

Authorization is coarse-grained in v1:

- authenticated user may use all supported features
- feature flags may disable selected capabilities globally

Current feature flags:

- `host_shell`

## Transport And Origin Rules

## REST

Rules:

- CORS should be disabled by default
- mutating requests must require authentication
- backend should reject suspicious cross-origin requests using `Origin` and `Host` checks where available
- requests must use JSON for mutating endpoints unless explicitly documented otherwise

## WebSocket

Rules:

- WebSocket upgrade requires an authenticated session
- backend must validate `Origin`
- backend must reject unauthorized upgrades before establishing the connection
- server heartbeat must close dead connections rather than leaving them half-open indefinitely
- established sockets subscribe to the authenticated session lifecycle; logout,
  password change, revocation, idle expiry, and absolute expiry close the socket
  immediately and terminate PTYs owned by that session
- WebSocket activity extends the in-memory idle lease; SQLite writes are
  throttled, so frame handling does not query or update the database per frame
- a successful WebSocket upgrade refreshes the same absolute-deadline cookie as
  REST; an authentication storage failure before upgrade returns `500`, while a
  persistence failure after upgrade closes the socket with `1011`

## TLS And Reverse Proxying

v1 may operate over plain HTTP on a trusted LAN, but HTTPS is strongly recommended when accessed through a reverse proxy and hostname such as `stacklab.example.lan`.

Recommended deployment posture:

- Stacklab backend listens on a local or private host port
- reverse proxy terminates TLS
- reverse proxy forwards only to Stacklab's internal address

## Terminal Security

## Scope

Container shell is in MVP.

Host shell is **not** in MVP.

## Container Shell Authorization

In v1, container shell does **not** require a separate re-auth prompt beyond the authenticated app session.

Rationale:

- single-user LAN system
- avoids unnecessary friction in MVP
- keeps the terminal model aligned with the rest of the app

Follow-up for post-MVP host shell:

- require fresh re-auth
- require an explicit elevated mode
- require stronger warnings and stricter limits

## Container Shell Limits

Recommended v1 defaults:

- max concurrent container terminal sessions per authenticated user session: `5`
- terminal idle timeout: `30m`
- terminal attach grace period after socket loss: implementation-defined, but should be short and bounded

Rules:

- when the terminal idle timeout is reached, backend terminates the PTY and emits `terminal.exited` with `reason = idle_timeout`
- when the concurrent session limit is reached, backend rejects new terminal opens
- terminal sessions are tied to stack-owned containers only

## Shell Allowlist

The terminal open request may not execute arbitrary commands.

Allowed shell binaries in v1:

- `/bin/sh`
- `/bin/bash` only if present in the container

Rules:

- backend selects only from an allowlist
- frontend may offer a shell selector, but backend remains authoritative

## Terminal Output Handling

Rules:

- terminal output is rendered only through XTerm.js or equivalent terminal emulator
- terminal output must never be injected into the DOM as raw HTML
- ANSI sequences are treated as terminal data, not markup
- scrollback is a client feature, not an audit feature

## Terminal Auditing

Audit the existence of the session, not every command.

Record at least:

- session opened
- session attached
- session closed
- close reason
- target stack and container

Do **not** log:

- every keystroke
- full command history
- raw terminal output by default

## Web Terminal Failure Semantics

Rules:

- failure before session establishment returns a WebSocket `error`
- failure after session establishment returns `terminal.exited`
- reconnect does not guarantee PTY resume

## Command Execution Safety

## Compose Operations

Mutating stack operations must be executed through explicit backend code paths, not through generic shell command construction from user input.

Rules:

- use absolute stack paths
- validate `stack_id` against the canonical regex
- never interpolate untrusted user strings into a shell command line
- prefer direct process execution APIs over shell invocation

## File Operations

Rules:

- all file paths must be resolved under the configured Stacklab root
- reject path traversal and symlink escape attempts
- a stack root must be a real directory entry, never a symlink, and its resolved
  path must remain below the canonical `stacks` root
- destructive operations must be explicit and separately flagged
- deleting `/opt/stacklab/data/<stack>` is never the default path

Linux `openat2(2)` with `RESOLVE_BENEATH` was evaluated for this boundary. It is
not the primary mechanism because Stacklab also supports non-Linux development
and passes stack paths to Docker Compose and narrowly scoped repair helpers,
which cannot share an `openat2` directory descriptor. Stacklab therefore
revalidates the stack root with `Lstat` and canonical containment at service
entry points; a future Linux-only descriptor layer may further reduce TOCTOU
windows for operations implemented entirely in-process.

## Privileged Helper Flows

Some host actions cannot be performed safely by the main Stacklab service user alone.

Rules:

- the main Stacklab service must remain non-root
- privileged host actions must go through a narrow allowlisted helper
- helper entrypoints must be explicit and task-specific rather than general shell execution
- preferred model:
  - main service invokes a dedicated helper binary
  - helper is executed through a narrow `sudoers` allowlist or equivalent privileged boundary

Current intended helper scope:

- [Hosts file](../ops/install-from-apt.md#managed-hosts-entries) workflow:
  - keep the main service sandbox intact and allow only the fixed
    `systemd-run` invocations for `stacklab-hosts-helper status` and `apply`
  - revalidate the requested block, explicit imports and reviewed file hashes
    against the helper's own copy of `/etc/hosts` under a lock
  - allow restore only from the helper's private backup when the active
    file still matches the recorded result
  - record the operation and outcome without storing file contents in audit
- Docker daemon apply workflow:
  - backup `/etc/docker/daemon.json`
  - write the new file
  - restart `docker.service`
  - roll back the config if restart verification fails
- Stacklab self-update workflow:
  - run the self-update helper through `sudo systemd-run`
  - upgrade only the configured Stacklab APT package
  - verify the Stacklab service after restart
  - record the result back into the Stacklab database
- workspace permission repair workflow:
  - resolve every target below the trusted managed workspace root
  - when invoked through `sudo`, apply ownership or ACL grants to sudo's
    authenticated caller identity rather than trusting workspace ownership or
    caller-supplied Stacklab configuration
  - restrict the sudoers entry to the Stacklab service account, because every
    authorized caller becomes the target identity for its repairs
  - use the helper process's effective UID/GID only for direct execution

Operational note:

- when the Docker daemon helper is enabled through `sudo`, `stacklab.service` cannot run with `NoNewPrivileges=true`
- when the Docker daemon helper is enabled through `sudo`, the service sandbox must allow writes to `/etc/docker`
- this is an intentional tradeoff for the opt-in apply workflow and should be documented in deployment instructions
- Stacklab self-update should not require relaxing `ProtectSystem` on the main service, because its helper runs in a separate transient systemd unit outside the Stacklab service namespace

Non-goals:

- arbitrary root command execution
- generic `sudo sh -c ...` style escape hatches

## Docker Access

Because Docker access is privileged in practice:

- Stacklab should run under a service account with only the host permissions it actually needs
- Docker socket access must be treated as privileged access
- backend must never expose arbitrary Docker API pass-through to the browser

The packaged backend runs as a native systemd service with supplementary group
`docker`. Its non-root UID and service sandbox do not contain a compromised
process that can direct a rootful Docker daemon. The authenticated operator can
edit and deploy Compose without a host-mount restriction policy; compromise of
that session must therefore also be treated as possible host compromise, without
requiring a host shell or container escape. An ordinary application container
does not automatically inherit that administrative access.

Workspace path validation confines Stacklab's file editing and definition
placement. It does not confine Docker bind sources, named-volume driver options
or other privileges requested by Compose. Containers may intentionally use data
outside the workspace, including `/mnt` disks and shares.

The 2026-10-30 discussion defers path restrictions and stronger execution
separation. The proposed [stack access visibility](../product/stack-access-visibility.md)
feature would explain these permissions and draft changes without blocking
existing workflows. It is advisory future work, not an implemented isolation
boundary. LAN/VPN access remains the intended deployment posture; it does not
change the privileges of an authenticated operator or a compromised backend.

## Secret Handling

Secrets may appear in:

- `.env`
- `compose.yaml`
- mounted config files

Rules:

- audit entries must not store full file contents
- job logs should avoid persisting sensitive output beyond what is needed for diagnosis
- resolved config views may reveal interpolated values; access is therefore restricted to authenticated sessions
- future encrypted-secret support remains a separate feature, not part of v1

## UI-Facing Security Rules

Frontend must assume:

- session expiry can happen at any time
- REST and WebSocket auth failures should force a login redirect or re-auth flow
- mutating actions may be rejected due to lock state or invalid state
- terminal session resume is opportunistic, not guaranteed

Required UI behavior:

- disable mutating controls while `activity_state = locked`
- show distinct messages for `idle_timeout`, `client_close`, `server_cleanup`, `process_exit`, and `connection_replaced`
- do not render terminal or logs via raw HTML insertion

## Recommended Security Headers

Recommended defaults when Stacklab serves HTTP directly or behind a proxy:

- `Content-Security-Policy`
- `X-Content-Type-Options: nosniff`
- `Referrer-Policy: same-origin`
- `X-Frame-Options: DENY` or equivalent CSP `frame-ancestors 'none'`

Suggested CSP posture:

- default-src 'self'
- connect-src 'self'
- img-src 'self' data:
- style-src 'self' 'unsafe-inline' only if needed by the chosen UI stack
- script-src 'self'

## Audit Requirements

Mutating actions must produce audit entries containing:

- action
- stack_id
- requested_by
- requested_at
- result
- duration_ms

Terminal audit should include metadata events:

- opened
- attached
- closed
- reason

## Future Hardening

Post-MVP hardening candidates:

- fresh-auth requirement for host shell
- stronger distributed or persistent rate limiting for login attempts
- optional TOTP or client-certificate access on LAN
- encrypted secret references
- stricter per-feature policy toggles

## Native backup helper

The optional `stacklab-backup-helper` archives/restores approved managed data
paths and inspected plain local Docker volumes. Its root-owned
`/etc/stacklab/stacklab.env` defines roots; browser input cannot select a generic
root command. Archive extraction validates traversal, link and special-file
metadata and seals privileged input before use. Repository credentials never
reach the helper. Full-source replacement pins the authorized target directory,
preserves its mountpoint, and retains the previous children on the same
filesystem while extracting. Extraction failure attempts rollback; process
interruption or incomplete rollback retains recovery evidence and leaves
affected services stopped for operator inspection. This is not an atomic
transaction across sources. Single-file sources merge only their captured file.
Root-owned sealed inputs and rollback records are separate from the service's
writable state. Faithful capture may preserve metadata that automated extraction
refuses; those archives remain available for offline recovery. See
[backup architecture](backup-and-recovery.md).

The helper is defense in depth for narrowly reviewed application operations.
Membership in Docker's administrative group already grants host-equivalent power;
the helper does not make a compromised Docker-authorized service account unprivileged.
Sudo use requires `NoNewPrivileges=false`. Sealed inputs live beneath root-owned
`/var/lib/stacklab-backup-helper`, whose ancestors cannot be writable by other users;
custom systemd units must allow that path. Protocol 2 binds capture scope and
rejects filtered exact replacement and managed/configured root targets. Current
helper and sudoers permissions are checked for each required recovery action.

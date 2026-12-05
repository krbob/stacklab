# Product Roadmap

This roadmap tracks product direction after the production and release baseline
became operational. Stacklab remains a single-host, Linux, Compose-first tool:
stack definitions stay operator-owned on disk, high-impact actions stay explicit
and auditable, and new features must not turn the product into a fleet control
plane or a generic root-equivalent host console. The roadmap is intentionally
limited to work that is not already implemented.

Status reviewed: 2026-07-12.

Backup and recovery direction updated: 2026-10-21. Native backup orchestration
and the [protection/recovery experience](product/backup-experience.md)
have been implemented; the remaining baseline and goals retain their previous
review date.

Stack access discussion recorded: 2026-10-30. The
[visibility proposal](product/stack-access-visibility.md) is candidate advisory
work, with no assigned delivery priority. Host-path restrictions are deferred;
intentional `/mnt` mounts remain supported.

Second-round backup review repairs are implemented and exercised under the
[reliability acceptance contract](product/backup-reliability-completion.md).
Its retained limits and regression requirements apply to further backup work.
Third-round [evidence and recovery corrections](product/backup-evidence-and-recovery.md)
are also implemented and exercised, including installed API recovery with inherited
ACLs. The [validation record](quality/backup-validation.md) identifies source
revisions, successful checks and retained limits.

Fifth-round [repository safety corrections](product/backup-repository-safety.md)
are implemented: unresolved check holds, current retention policy, guarded unlock
and prune acknowledgement bound to current evidence. Native transport/corruption
fixtures and installed API/browser validation are recorded in the
[fifth-round validation record](quality/backup-validation.md#round-five-repository-safety-validation--2026-10-15).

Sixth-round [diagnostic and unlock corrections](product/backup-diagnostics-and-unlock.md)
preserve restic record context, guard fresh namespace locks, refresh destructive
reviews and clarify historical maintenance outcomes. Native inventory interruption,
manual index repair and installed recovery/UI evidence are recorded in the
[sixth-round validation record](quality/backup-validation.md#round-six-diagnostics-and-unlock-validation--2026-10-21).

Fourth-round [operational recovery corrections](product/backup-operational-recovery.md)
cover transient transport failures, stale locks, deliberate prune, independent
maintenance retry and persistent recovery provenance.

## Current Baseline

Implemented and exercised on Linux staging hosts:

- [native backup and recovery](product/backup-and-recovery.md): native restic/rclone
  destinations, explicit service data coverage, shared-volume stop/capture,
  independent copies and retry, schedules/retention, repository verification,
  isolated restore and reviewed online recovery, plus offline Stacklab state recovery;
- [backup protection and recovery experience](product/backup-experience.md):
  durable freshness evidence, source coverage, filtered execution history,
  indexed file browsing/comparison/download, a registered restore library,
  guided setup, interval schedules and independent repository maintenance;
- [backup reliability hardening](product/backup-reliability.md): complete-copy
  verification, optional bounded indexes, interruption recovery diagnostics,
  repository-scoped transfers, reviewed replacement, overdue alerts and
  recovered-host scheduling review; measured limits are in
  [backup validation](quality/backup-validation.md);
- single-user authentication, session revocation, and bounded retention;
- filesystem and Docker runtime stack discovery, detail views, lifecycle jobs,
  audit history, live logs, stats, and container terminals;
- Compose and `.env` editing, resolved-config preview, auxiliary file editing,
  stack create/delete, and local Git status, diff, commit, and push;
- [reviewed incoming Git changes](product/git-incoming-changes.md), fast-forward
  downloads, proactive Config fetch/status, isolated merge/conflict resolution,
  and explicit configuration reload/deployment for affected stacks;
- managed workspace permission diagnostics and helper-backed repair;
- stack metadata from the Compose `x-stacklab` extension, including validated
  icon identifiers and external links exposed on stack cards;
- safe bulk stack updates, image updates, cleanup, and scheduled maintenance;
- operation-review summaries for destructive or high-impact actions, showing
  scope, target, effect, and recovery guidance before confirmation;
- WebSocket-pushed global activity with REST snapshot/reconnect fallback and
  retained job detail;
- a System Health center exposing backend, Docker, and realtime transport state,
  last-success context, retry actions, and diagnostic links;
- host overview, Stacklab service logs, selected Docker daemon settings, and
  private registry login/logout;
- durable webhook, Telegram, ntfy and PWA Web Push notifications for job outcomes,
  backup protection, runtime incidents, host reboot and authenticated monitoring
  alerts, with category routing, quiet hours and delivery history;
- a built-in, server-rendered Compose template catalog;
- generated frontend types from `docs/api/openapi.yaml` plus CI drift checks
  against the committed contract;
- ordered graceful shutdown that stops new work, closes realtime connections,
  waits for background workers, and closes storage last;
- browser E2E, Docker-backed integration tests, package/systemd smoke, and Linux
  validation on `amd64` and `arm64` where applicable;
- Debian packages and tarballs, signed APT `stable` and `nightly` channels,
  APT-backed self-update, and bounded release/package retention;
- a manual GitHub workflow that rebuilds the README screenshot gallery from the
  Docker-backed E2E harness and opens a reviewable docs PR;
- bounded SQLite retention for sessions, audit, job summaries, and detailed job
  events, with frontend-only stats history explicitly kept out of the backend.

The automated monthly stable line has been active since `2026.04.0`; the
GitHub Releases page is the canonical current version list. Nightly prereleases
of changed `main` revisions provide the soak channel between stable releases.

## Near-Term Product Goals

### 1. Template Library And Starter Catalog

- collect operator feedback on the built-in starter catalog;
- improve the existing templates without hiding their generated Compose;
- keep variables small, explicit, and server-rendered;
- avoid a remote catalog until the local workflow has stable usage data.

### 2. Operator Polish

- make progress, completion, partial-failure, and recovery language consistent
  across all remaining long-running workflows;
- refine small-screen and keyboard operation for dense maintenance and Docker
  administration views;
- add targeted diagnostics where an operator can act on the result rather than
  adding more passive dashboard metrics.

### 3. Runtime Reliability

- Backup configuration reservations: separate background inventory from unrelated
  configuration edits using destination-scoped leases and immutable read snapshots.
  Retain credential lifetime and deletion protection; expose which operation holds
  a reservation and a bounded retry path. Current global reservations intentionally
  remain in place until those races and restart behavior have regression coverage.
  Prioritize correcting credentials/settings or replacing an unavailable destination
  while its inventory retries, without weakening credential lifetime guarantees.
  Repository type/address remain immutable; this does not propose in-place address edits.

- expand Compose and Docker diagnostics for restart policies, healthchecks,
  startup ordering, resource limits, log growth, and daemon configuration;
- add notifications for the existing digest-based image update checks without
  immediately changing a running stack;
- smoke-test terminal and job WebSocket streams under the production CSP in
  Safari and explicitly extend `connect-src` only if the test proves necessary.

### 4. Git Authentication In Stacklab

- manage Git remote credentials from Settings, following the existing Docker
  registry login/logout workflow; start with HTTPS username and access token;
- show the configured remote and authentication status, with actions to test
  access, replace credentials, and remove them for the Stacklab service account;
- scope credentials to the intended repository and keep secrets outside the
  managed Git workspace, out of API responses, logs, and audit details;
- keep saving credentials separate from pushing changes; evaluate SSH key and
  known-host management as a follow-up.

## Mid-Term Product Goals

- [Notifications and mobile delivery](product/notifications-and-mobile-delivery.md):
  core delivery and phone channels are implemented; validate physical-device
  delivery and extend scoped policies, grouped summaries and incident reminders
  as operator use establishes priorities;
- add light internationalization groundwork, then selected translations after
  UI copy stabilizes;
- refine runtime health alerts with expected replica counts, measured restarts,
  configurable thresholds/cooldowns and direct remediation links;
- evaluate Gotify or email only when operator demand justifies additional
  channel delivery and configuration cost;
- add optional scheduled-update config snapshot commits only when a job starts
  from a clean workspace, changes controlled files, and succeeds;
- extend native backups with database-specific dump/restore profiles
  and scheduled isolated restore tests after the first
  end-to-end recovery release;
- add optional Docker credential-helper integration after portability and
  package-upgrade behavior are validated;
- evaluate additional narrowly managed Docker settings, especially log
  retention and stable `host-gateway` IPs, while keeping high-risk settings
  advisory-only;
- consider repository bootstrap only where it complements the existing local
  Git workspace rather than introducing remote reconciliation.

## Later / Conditional

- [stack access visibility](product/stack-access-visibility.md): per-stack host
  access evidence, service/resource details and Compose change previews; preserve
  existing deployments and external data mounts without introducing enforcement;
- vulnerability scanning as an optional image-maintenance module;
- read-only Docker object inventory where it materially improves diagnosis;
- a CLI or API-key automation surface with a deliberately smaller permission
  boundary than the browser session;
- limited file/template tooling that directly supports Compose-first operation;
- evaluate GoReleaser, nfpm, or tag-triggered build decomposition only if it
  reduces the current release surface without weakening APT validation.

## Explicitly De-Prioritized

- multi-host control plane;
- remote agents;
- full Portainer-style management of every Docker object;
- generic root-equivalent host administration through the browser;
- deep GitOps reconciliation from remote repositories;
- enterprise authentication, MFA, and RBAC as a near-term priority;
- replacing a registry management platform.

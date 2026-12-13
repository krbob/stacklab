# Notifications And Mobile Delivery

## Status And Recommendation

Plan recorded on 2026-12-05 after reviewing the notification contract, backup
protection, bundled monitoring and local Fusznik implementation. The core is
now implemented in this repository; [Notifications API](../api/notifications.md)
describes the actual contract. The design below retains broader follow-ups and
does not mean every candidate event, screen or proposed route is implemented.

Implemented: durable SQLite source markers and per-target delivery/attempts,
restart-safe retries, compatible webhook/Telegram, ntfy, Web Push device
authorization and service-worker handling, category/severity routing, stack
exclusions, a timed global mute, quiet hours, safe history and explicit tests.
Sources include terminal/startup/self-update outcomes, backup protection and
rollback-aware summaries, scheduler admission failure, persisted runtime
incidents/recovery, boot identity and authenticated Alertmanager ingestion.

The runtime detector currently covers sustained unhealthy/restarting state per
stack with a two-minute grace and two positive recovery observations. It does
not claim measured restart counts, desired-replica failures or exhaustive
one-shot/profile intent. Quiet hours defer eligible deliveries; grouped digests
and configurable incident reminders are follow-ups. Alertmanager setup remains
an explicit operator configuration, not an automatic `setup.py` deployment.

Remaining release validation: physical iPhone/Android enrollment, closed-PWA
display outside LAN, Focus/offline behaviour, and live-host external outage
delivery. These need a real device/provider/host and are not established by
automated fake-provider tests. Installation-specific channels stay disabled
until the operator configures/enrolls them.

Optional product follow-ups: acknowledgement/inbox UI, per-service and
per-plan/destination policies, scoped mutes, grouped summaries/digests, measured
restart counters and expected replicas, additional same-provider targets,
automated Alertmanager provisioning, SATA/USB SMART and additional channels.

Build on the existing notification service with one durable event and delivery
pipeline. Keep webhook and Telegram, add **ntfy as the quickest additional phone
channel**, and **Stacklab Web Push as the integrated PWA experience**. Both use
the same rules, incidents, history and retry machinery. Neither requires turning
Stacklab into a public internet service.

Use the existing Prometheus rules for hardware and resource conditions, with an
optional Alertmanager bridge. Keep a separate external availability check for
the host and Stacklab itself. A process cannot reliably report its own outage
while it is stopped, and a queue on a failed disk cannot repair that disk.

Default phone profile: actionable failures, degraded protection and recovery.
Routine successes and update announcements belong in optional summaries. Keep
regex-based log alerts opt-in. Preserve existing operator choices on migration.

## Baseline Before This Implementation

This section records the pre-implementation findings that motivated the plan;
it is not the current capability list. The status above and canonical API
reference take precedence for what is implemented.

The current [notification contract](../api/notifications.md) already specifies
outgoing webhook and Telegram, event switches, per-channel tests, SQLite
settings and best-effort job delivery. The [roadmap](../roadmap.md) already calls
for image-update announcements, per-stack exclusions, thresholds/cooldowns and
ntfy or Gotify. Native PWA push is an extension of that direction.

| Area | Implemented evidence | Required change |
| --- | --- | --- |
| Notification service | [service.go](../../internal/notifications/service.go): seven event switches, webhook and Telegram, 30-second polling, 15-minute cooldown | Separate detection, policy and delivery; durable per-target attempts |
| Terminal jobs | [jobs service](../../internal/jobs/service.go): `commitTerminalTransition` persists terminal state and job events; [application composition](../../cmd/stacklab/application.go) dispatches through a lifecycle worker | Persist an outbox record with the source transition; cover non-backup timeouts and startup reconciliation |
| Startup and self-update | Startup reconciles jobs before wiring their notification hook; [self-update](../../internal/selfupdate/service.go) clears finalization state even when dispatch fails | Reconciliation must durably hand off notifications before marking that handoff complete |
| Backup protection | [protection adapter](../../internal/notifications/backup_protection.go), [operational policy](../../internal/backup/operational_policy.go): overdue/resolved and paused/resumed, persisted transitions, bounded retries and external heartbeat | Preserve those guarantees; give protection its own controls and move delivery bookkeeping to the shared queue |
| Runtime health | Current detector sees unhealthy containers and `restarting`; deduplication uses a combined fingerprint | Stable per-resource incidents, recovery and an explicit expected-state model |
| Monitoring | [Prometheus rules](../../deploy/monitoring/stacklab.rules.yaml), [hardware collector](../../scripts/monitoring/hardware-metrics.py) | Connect alert delivery; setup currently adds neither Alertmanager nor receivers |
| Phone UI | [manifest](../../frontend/public/manifest.webmanifest), [service worker](../../frontend/public/sw.js), production registration already exist | Add push/click handlers, device enrollment and VAPID; a WebSocket is not background push |
| Settings | [settings section](../../frontend/src/pages/settings/notification-settings-section.tsx), `notifications_v2` in `app_settings` | Channels, category routing, scoped exceptions, devices and delivery history |

General notifications currently have no durable queue. Backup protection is an
important exception: its observer retries unacknowledged transitions across
restart. However, aggregate dispatch success can repeat delivery to one working
channel when another fails. Channels also share a sequential dispatch context;
a slow webhook can exhaust the time available to Telegram.

The notification API reference has lagged behind backup protection and still
contained a non-goal excluding multiple channels despite supporting two. Correct
that baseline without describing the features in this proposal as implemented.

## Event Catalogue And Default Policy

The following severities are product classifications: `info`, `warning`,
`error`, `critical`. They do not promise a particular sound or override iOS
Focus. “Phone” means external delivery after a channel is configured and the
profile is enabled, not automatic enrollment.

| Family / candidate event | Source and meaning | Proposed default |
| --- | --- | --- |
| `job.failed`, `job.timed_out`, `job.interrupted` | Final outcome of a lifecycle/configuration/Git/maintenance job; include action, scope and a safe reason | Error; phone, one notification per operation |
| `update.failed` | Pull/build/deploy/verification failed; include rollback result and affected services | Error if previous service restored; critical if recovery failed |
| `update.protection_failed` | Required pre-update backup failed and prevented deployment | Error; state explicitly that deployment did not proceed |
| `backup.run_failed` / `backup.copy_failed` | Capture/upload/verification failure, including partial destination success | Error; aggregate by run, show remaining usable copies |
| `backup.integrity_failed` | Positive evidence of damaged/missing required repository data | Critical; phone immediately after authoritative diagnosis |
| `backup.copy_overdue` / `.resolved` | Existing deadline and usable-copy evidence | Error, escalate when required protection is absent; recovery to previously notified targets |
| `backup.protection_paused` / `.resumed` | Existing system pause requiring review; distinguish a deliberate operator pause | Error for intervention; no alarming push for a deliberate pause by default |
| `backup.recovery_required` | Writers not resumed, interrupted restore/rollback or unresolved recovery evidence | Critical if services remain stopped or data needs intervention |
| `backup.maintenance_failed` | Check/retention/prune/unlock failures with operation and evidence classification | Warning for retention with verified copies; critical only for established integrity/recovery risk |
| `schedule.failed_to_start` / `.missed` | Maintenance scheduler or backup check/prune scheduler failed before creating a job, or repeated conflicts prevent expected work | Error after deadline/grace; one ordinary skipped attempt stays in history |
| `runtime.unhealthy` / `.unavailable` / `.restart_burst` | Managed service violates its expected running/health/replica state | Error after stabilization window; paired recovery |
| `docker.unavailable` / `.recovered` | Docker cannot be reached reliably | Critical after 2 minutes; suppress derived per-stack unknown/down noise |
| `stacklab.service_error` | Existing structured journal observation | Warning/error by known reason; grouped, not one push per line |
| `runtime.log_error_burst` | Existing heuristic text matching | Off for new profiles; optional warning with bounded samples |
| `host.rebooted` | Persisted Linux boot ID changed | Optional info after boot grace, once per boot |
| `stacklab.restarted` / `self_update.completed` | Process restart or confirmed upgrade, version before/after | History by default; optional info, correlate expected update restarts |
| `host.unavailable` / `stacklab.unavailable` | Independent monitor or missing heartbeat, outside this host | Critical; independent receiver, then recovery |
| `hardware.*` | Existing NVMe health/spare/media/wear, PCIe, Btrfs, ECC and OOM rules | Preserve rule severity; critical to phone, warnings grouped |
| `host.capacity` / `host.pressure` / `host.temperature` | Existing disk/inode/read-only, CPU/RAM/PSI and temperature rules | Preserve thresholds and durations; no alarm for a brief usage spike |
| `monitoring.source_unavailable` | Exporter down, missing/stale collector output or read failure | Warning/error; explicitly unknown evidence, never “disk healthy” |
| `notification.channel_failed` | Sustained provider/configuration failure or old delivery backlog | Local health/history plus a different working channel, bounded and non-recursive |
| `image.update_available` | A new remote image digest found by an existing check | Optional daily summary, dedup by image/platform/digest |
| `image.check_failed` | Repeated registry/auth/network failure after structured classification | Optional warning; unsupported/local images are not outages |
| `config.incoming_changes` / `.drift` | Known remote/local configuration differences | Later optional summary; background detection requires additional scheduling |
| Security or TLS expiry | Password/device changes or expiry from an explicitly configured probe | Later; use authoritative events/probes, not arbitrary log matching |

Generic job and specialized domain notifications represent the same operation:
emit one enriched external message, not both. Parent update jobs should absorb
their pre-update backup child outcome. Keep individual records available in
history. Successful manual cancellation is informational; failed cleanup or
unrestored writers remain actionable.

Examples of honest message text:

- “Update failed for media; previous images were restored and verified.”
- “Backup copied and verified to 2 destinations; retention failed on NAS.”
- “Offsite copy overdue since 02:00; local verified copy is still available.”
- “NVMe health alert on server / nvme0. Open hardware diagnostics.”
- “Server booted at 08:14; observed unavailable interval approximately 6 min.”

Do not call every failed backup job “no backup”: retention failure can currently
fail a run whose copies are verified. Preserve freshness **and usability** as
the condition for backup recovery. Changing a schedule or grace period alone
must not clear an already raised protection incident.

## Incident And Noise Semantics

Separate immutable occurrences (a failed job, a reboot) from incidents with
`pending`, `firing`, `resolved` and `unknown` observations. Delivery, read state,
acknowledgement and mute are independent of whether the problem still exists.

- Identify an incident by installation, source, condition and stable resource
  IDs: stack/service, plan/destination, repository, mount or hardware device.
  Counts, error text and current container IDs must not create new identities.
  A new recurrence gets a new generation; event IDs remain immutable.
- Initial native runtime defaults: persist for 2 minutes before firing and
  require 2 healthy observations before recovery. Measure a restart burst as
  at least 3 restarts in 5 minutes, accounting for recreation/counter reset.
  These are proposed tuning defaults, not current behaviour.
- Hardware thresholds, `for` durations and counter rules stay in Prometheus.
  Do not add a second 2-minute debounce after an already firing critical alert.
- Scope expected-state tracking to managed long-running services. Exclude
  one-shot jobs, explicitly stopped services, disabled profiles and intentionally
  preserved inactive stacks. Derive expected replicas and operational intent
  from saved/deployed state, then reconcile external changes conservatively.
- Update and backup writer-stop workflows create a bounded, resource-scoped
  maintenance suppression. Record observations during it. Evaluate at completion
  and expiry; failed recovery ends suppression and raises the problem. A stale
  maintenance marker must not silence an incident indefinitely.
- Use actual update verification/rollback evidence. The current post-update
  sweep of every target can mistake `preserve_inactive`/skipped stacks for failed
  recovery. Do not retain that assumption in the new detector.
- Missing inspection/metrics is unknown, not healthy. An unavailable Docker
  engine inhibits child runtime alerts. Exporter loss suppresses misleading
  hardware recovery; a resolved Prometheus rule means the rule stopped firing,
  not necessarily that a disk passed a new health check.
- Persist incident state before asynchronous delivery. Observation continues
  when channels are disabled or muted; it must not depend on provider success.
- On first enrollment, show current problems and optionally send one summary
  after grace. Do not replay old logs/jobs or quietly baseline away an ongoing
  critical fault. Restarts reuse persisted state and do not reset grace.
- Default grouping window: 30 seconds for related warnings, immediate dispatch
  for critical transitions. Default reminder: 6 hours for still-firing incidents;
  off for routine warnings, configurable per rule. Escalation can bypass that
  reminder interval without bypassing an explicit disable/mute.
- Send recovery to targets with provider-accepted or in-flight firing attempts.
  Atomically cancel pending/retry firing work when recording the resolution.
  An already in-flight request cannot be recalled or strictly ordered against
  recovery, so conservative selection can send recovery even if firing ultimately
  fails. Coalesced lifecycle summaries remain a follow-up. A newly added target
  does not receive historical events.
  Recovery inherits eligibility from that firing delivery, so “Critical only”
  does not hide an informational resolution of a critical incident. Explicit
  disable, revocation and mute still apply.

## Phone Delivery Choices

| Channel | Advantages | Requirements and limits | Role |
| --- | --- | --- | --- |
| Existing Telegram | Already implemented; easy phone onboarding | Bot/chat setup and third-party handling of message contents | Available immediately; retain |
| ntfy.sh + ntfy app | Small adapter, one inbox for many homelab services | Provider receives published content; use protected topics and appropriate account permissions | Fastest new channel |
| Self-hosted ntfy + native iOS app | Own message server and retention | Instant native iOS push uses upstream ntfy relay; phone must reach own server to fetch content | Good when ntfy is already operated |
| Self-hosted ntfy PWA | Own ntfy server using Web Push | Configure HTTPS/VAPID and install a separate PWA | Alternative to the native relay path |
| Stacklab PWA Web Push | Stacklab identity, direct incident links, no additional ntfy server/app | Implement device lifecycle and provider delivery; HTTPS and Home Screen installation on iOS | Preferred integrated experience |
| Generic webhook | Existing integrations and automation | Receiver must interpret Stacklab payload | Preserve compatibility |

For native iOS ntfy on a self-hosted server, the upstream receives a message ID
and topic-address hash; the phone retrieves the actual content from the local
server. Without LAN/VPN reachability the notification may only say “New message”.
The ntfy PWA uses a different Web Push path. See
[ntfy iOS configuration](https://docs.ntfy.sh/config/#ios-instant-notifications),
[known iOS issue](https://docs.ntfy.sh/known-issues/#ios-app-seeing-new-message-but-not-real-message-content),
[ntfy Web Push](https://docs.ntfy.sh/config/#web-push) and
[privacy policy](https://docs.ntfy.sh/privacy/).

Stacklab PWA can receive a bounded encrypted payload without fetching the panel
when a push arrives. Thus the panel can stay private: enrollment and opening
details need LAN/VPN access, while backend delivery needs internet egress to the
push provider and the phone needs internet. Validate this architecture on a real
iPhone outside LAN with VPN disabled; do not make background display depend on
an authenticated API fetch.

On iOS/iPadOS 16.4+, Web Push requires a Home Screen web app and permission
requested from a user gesture. It uses Apple's push infrastructure without an
Apple Developer Program membership. System Focus still applies. See
[WebKit's platform requirements](https://webkit.org/blog/13878/web-push-for-web-apps-on-ios-and-ipados/).
Push must produce a visible notification; it is not a general silent background
worker ([Meet Web Push](https://webkit.org/blog/12945/meet-web-push/)).

For this product, defer Gotify, email and native WhatsApp until there is demand;
they do not close a gap that ntfy plus Web Push leaves in the initial scope.
Do not require every installation to operate both new channels.

## Configuration And Operator Experience

Keep `/settings/notifications` as the entry point, with five sections:

1. **Channels:** named targets, enabled/configured state, safe endpoint display,
   last accepted attempt/error, pending count and “Send test”. Start with one
   webhook, Telegram and ntfy target; allow several Web Push devices. Model
   targets by ID so additional targets do not require a storage redesign.
2. **What to send:** categories (Updates, Backups, Runtime, Hardware/Host,
   Stacklab, Schedules, Informational), severities and destination checkboxes.
   Offer presets “Failures and recovery”, “Critical only” and “Detailed”.
3. **Exceptions and quiet hours:** per-stack/service/plan/destination exclusions,
   time-limited mutes with reason, delay/reminder controls and timezone.
4. **Devices:** this browser's capability/permission/enrollment, device name,
   last registration/provider result, test and revoke controls.
5. **History:** incidents and per-target attempts, filters, pending/accepted/
   failed/expired/suppressed state, reason and a link to the source job/resource.

The history can initially live inside Settings, with a small active-incident
indicator linked from System Health. A global notification inbox/bell is an
optional later presentation of the same records, not a second event store.

Channel fields:

| Channel | Operator input |
| --- | --- |
| ntfy | Server base URL, topic, optional access token, target name; preview severity-to-priority mapping and click destination |
| Web Push | “Enable on this device”, device name, message-detail preference; VAPID keys are managed by the backend |
| Telegram | Existing bot token/chat ID with keep/replace/remove semantics |
| Webhook | Existing URL, optional authentication/signing configuration in a later compatible extension |
| Monitoring input | Enable bridge, local source identity/host mapping, generated ingest token and a copyable Alertmanager configuration |

Use a stable configured application base URL for links, validated against the
deployment origin. Do not derive links from an arbitrary incoming `Host` header.
Each message includes installation name, resource, time, problem, recovery state
and one details link protected by normal authentication. Default phone content is a short safe summary;
offer a privacy mode with “Stacklab needs attention” and no resource names.

Policy precedence must be deterministic: global delivery disable → target
disable/revocation → explicit resource mute/exclusion → most-specific rule →
category/default route → severity filter → grouping/quiet hours. Equal-specificity
conflicts are validation errors. The incident record remains visible throughout.
An advanced preview should explain “this event would go to these targets because…”.

Example operator profile, after explicit enrollment:

| Selection | Delivery |
| --- | --- |
| Backup failures, overdue, recovery required | iPhone PWA and ntfy; recovery enabled |
| Failed image update | iPhone PWA; show rollback result |
| SMART critical, read-only filesystem, OOM | iPhone PWA and ntfy immediately |
| Resource warnings | ntfy; 30-second grouping and 6-hour reminders |
| Host reboot | iPhone PWA, optional information |
| New image versions | Optional daily digest at 09:00 |
| Routine successes, manual cancel, noisy logs | History only |

Quiet hours are opt-in, use an IANA timezone such as `Europe/Warsaw`, and persist
deferred work across restart and DST. The UI explicitly chooses whether critical
alerts bypass Stacklab quiet hours; it cannot bypass OS Focus. At the end, send
one summary of still-relevant problems rather than every queued transition.
Reading history or acknowledging an incident must not mark the underlying issue
healthy. Mutes have an expiry and remain visible.

“Send test” uses the selected target and draft configuration without enabling
unrelated events or saving secrets unexpectedly. Show “accepted by provider”,
not “delivered to phone”. Ask the operator to confirm visibility during setup;
provider HTTP success is not a display/read receipt.

## Durable Backend Design

```mermaid
flowchart LR
  J[Jobs and domain outcomes] --> E[Durable events and incidents]
  R[Runtime and boot observers] --> E
  P[Prometheus rules] --> A[Alertmanager]
  A --> I[Authenticated monitoring input]
  I --> E
  E --> Q[Policy and per-target outbox]
  Q --> W[Delivery workers]
  W --> C[Webhook / Telegram / ntfy / Web Push]
  E --> U[History and System Health]
  W --> U
  X[Independent availability monitor] --> Y[Receiver outside the monitored host]
```

Introduce a versioned domain envelope with `event_id`, `schema_version`,
`installation_id`, `type`, `category`, `severity`, `occurred_at`, `observed_at`,
stable resource references, source job/run, correlation/incident ID, transition,
safe reason code, bounded structured details and a relative deep link.
`occurred_at` describes the source event; attempt timestamps describe delivery.
Do not expose raw job errors or log samples automatically in this envelope.

Proposed persistence, via [store migrations](../../internal/store/migrations.go):

| Record | Purpose and constraints |
| --- | --- |
| `notification_events` | Immutable bounded envelope; unique source occurrence key prevents double processing |
| `notification_incidents` | Resource/condition/generation, observation state, first/last seen, recovery, mute/ack metadata |
| `notification_deliveries` | One row per event/target or subscription, policy revision, rendering version, state, deadline, next attempt and worker lease; unique event/target key |
| `notification_attempts` | Bounded attempt outcome, safe error class, provider status and timestamps; no credentials or arbitrary response bodies |
| `notification_devices` / subscriptions | Operator-owned revocable device, endpoint identity, keys, VAPID generation and security generation |
| `notifications_v3` settings | Versioned policy, target metadata and secret references; optimistic revision for concurrent edits |

For jobs, write a small source occurrence/outbox marker in the **same SQLite
transaction** as the terminal job and events. Project enriched notification
records from durable domain outcomes after commit. If enrichment requires a
backup state record written separately, retain a pending source marker and retry
until that outcome is finalized; do not snapshot incomplete state in a callback.
No network operation belongs in the transaction or resource lock.

For backup protection, preserve its independent observation state, deadlines,
pause reasons and healthy-evidence heartbeat. Replace delivery-coupled `Notified`
bookkeeping with an idempotent enqueue acknowledgement plus separate per-target
delivery state. Persist the transition and handoff atomically where possible;
otherwise replay the persisted transition until a stable event ID is accepted.
Do not run the old direct sender alongside the new sender.

Startup reconciliation and self-update helper results must produce the same
durable source markers, including when normal workers are not yet running.
Clear `PendingFinalize` only after durable handoff, not after an HTTP attempt.
An idempotent startup reconciler also repairs partially projected outcomes.

Run projector/dispatcher workers under the existing application lifecycle.
Use short database leases, bounded concurrency and independent per-target
timeouts. Commit a lease, perform network I/O outside the transaction, then
persist its outcome. Expired leases recover after a crash. A failing channel
must not consume the time budget or progress of healthy channels.
Serialize dispatch per incident generation and target with a monotonic revision
guard. A stale leased firing attempt must not start after a newer resolution is
committed; supersede unsent work explicitly. Provider acceptance already in
flight remains an external boundary, not a transaction that SQLite can undo.

Delivery policy:

- Retry transient network/timeouts, HTTP 408/429 and suitable 5xx with exponential
  backoff and jitter; initial schedule approximately 10s, 30s, 2m, 10m, then at
  most hourly. Respect bounded `Retry-After` and the event deadline. Provider
  adapters classify their own error bodies where required, with size limits.
- Authentication/configuration failures become actionable permanent failures;
  changing credentials allows an explicit retry. Web Push 404/410 revokes the
  affected subscription; invalid payload/oversize is a sender defect, not an
  invitation to retry forever. Do not delete every device on a shared VAPID error.
- Proposed useful lifetimes: 24h for operational failures, 1h for reboot/info,
  next scheduled summary for announcements. Before retrying an incident, cancel
  superseded work and create a distinct resolution/lifecycle-summary event with
  its own ID and references when needed. Never change an immutable firing event
  into a resolved event under the same ID. Keep expired history;
  a continuing fault can generate its configured reminder with a new deadline.
- Web Push TTL is bounded by the remaining event lifetime. A provider can retain
  an offline message; acceptance still does not guarantee display. Prefer a shorter
  transport TTL (initially 1 hour for changing incidents) than the local retry
  deadline. Include observation time/revision and use provider collapse/Topic
  where supported. Local cancellation cannot recall an accepted message, and a
  notification tag does not guarantee arrival order. Reject superseded payloads
  using locally known revisions where possible; offline display may still show
  an older observation until a newer message arrives. See
  [Apple delivery guidance](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers).
- Promise at-least-once attempts within policy/deadline, with possible duplicates
  if a process crashes after provider acceptance and before persistence. Exactly
  once external delivery is not achievable with ordinary webhook/ntfy APIs.
  Use stable event IDs and per-incident push tags where supported.
- Disabled/deleted targets and revoked devices cancel unsent work. Do not route
  historical events to newly added targets automatically. Record policy revision;
  re-check revocation, enablement, resource mutes/exclusions, routing, severity,
  quiet hours and expiry immediately before sending, including manual retries.
  Apply current stricter privacy/detail preferences to rendering; an older queued
  payload must not bypass a newly selected privacy mode. Preserve the recovery
  eligibility rule above rather than filtering it as an unrelated info event.
- Notification failure must not change the originating job's terminal outcome.
  On storage failure retain/reconstruct from durable source evidence, expose
  degraded health and rely on the external monitor for unrecoverable disk/process
  failure; never report “queued” when persistence failed.

Bound storage and load: initially retain events and closed incidents 90 days,
attempt details 30 days; retain unresolved incident state and pending work until
explicitly resolved/expired. Cap pending rows (proposed 10,000) and payload size,
reserve capacity for critical transitions, coalesce repeats before overflow, and
expose any dropped/suppressed count. Check available disk space and tune these
limits from load tests. Cleanup uses the existing retention worker and preserves
source summaries/links when detailed logs expire.

Add queue depth, oldest pending age, retries/permanent failures, provider latency,
disabled-device count and dropped-event metrics. Use bounded type/provider labels,
not endpoint, device, job or incident IDs. Queue failures appear in System Health;
forwarding one to another channel must carry a guard against alert recursion.

## Monitoring, SMART And Reboot Integration

The bundled hardware collector currently supports explicitly selected **NVMe**
controllers, PCIe and Btrfs. Do not advertise complete SATA/ATA/USB SMART coverage.
That expansion needs separate collector fixtures and disk wake-up policy.
Keep the collector read-only and its privileged boundary unchanged; the
notification service consumes alerts, not root `smartctl` commands.

Add an opt-in Alertmanager setup path preserving existing services, receivers,
volumes and routing. Validate generated configuration before applying it. Expose
a narrowly scoped, bearer-token-authenticated receiver, provisionally
`POST /api/integrations/alertmanager/events`; it must not require a browser cookie.
The token grants ingestion only, is separate from the metrics token, and can be
rotated/revoked. Keep normal browser Origin/CSRF checks unchanged.

Accept a bounded Alertmanager webhook schema with per-alert `firing`/`resolved`,
labels, annotations, fingerprint and timestamps. Bind the input to an allowed
host/source and event catalogue; reject unrelated host labels and unknown large
payloads. Use source + fingerprint + `startsAt`/generation for idempotency,
ordering guards for delayed resolutions and deduplication across grouped retries.
Persist accepted events before returning 2xx. Redact and bound annotation text;
never fetch `generatorURL` or blindly use it as a click destination.

Configure `send_resolved: true`, grouping by host/alert/resource and suitable
repeat intervals. Alertmanager owns hardware timing/inhibition; Stacklab owns
target preferences and delivery retries. Repeated incoming firing messages
refresh the incident instead of creating new pushes outside the configured
reminder policy. See the
[official webhook and routing configuration](https://prometheus.io/docs/alerting/latest/configuration/).

Maintain a source-ownership map: native job events win over generic
`StacklabJobFailures`; runtime health comes from Stacklab; OOM and hardware
conditions come from Prometheus. Correlate OOM with the affected service without
double paging for each derivative health failure. Surface unavailable/disabled
monitoring as a capability state, not as “no hardware problems”.

For host/Stacklab/Prometheus availability, document a direct receiver outside the
monitored host (for example an existing Telegram route or an independent ntfy
bridge) and an external uptime/dead-man check. Sending an Alertmanager webhook
back to the unavailable Stacklab cannot deliver that outage. Local Alertmanager
can detect some process failures, but not a total failure of its own host.
Keep the existing **backup-protection heartbeat** separate: it proves usable
copies, not mere process uptime.

Reboot detection persists `/proc/sys/kernel/random/boot_id`, last observation
and the previous boot's identity. First run seeds baseline without a reboot
notification. A changed boot ID produces one event after a proposed 120-second
boot grace; a process restart with the same boot ID does not. Correlate known
self-updates, and describe downtime as an estimate from observations. A changed
boot ID alone does not establish a power failure or an unplanned shutdown.
On restored/cloned state, pause dispatch and follow the restore policy below;
boot ID or the existing backup host review alone cannot identify every restore.

## ntfy And Web Push Implementation

The ntfy adapter publishes structured JSON with title, safe message, topic,
priority and a details click URL protected by normal authentication. Map info/warning/error/critical
to configurable ntfy priorities (initially 2/3/4/5). Use the access token in an
Authorization header; validate topic/base URL and escape/encode fields. A
random topic name alone is not authentication. Show the effective subscription
instructions and test only the selected destination.

Keep server caching compatible with offline delivery; do not automatically set
`Cache: no`. Do not include destructive HTTP actions such as “restart” or
“restore” in a lock-screen message. See
[ntfy publishing](https://docs.ntfy.sh/publish/).

For Stacklab Web Push:

1. Extend the existing manifest with stable `id`/`scope`. Extend the existing
   service worker rather than installing a competing worker. Audit its current
   caching so protected API responses, downloads and diagnostics never become
   an offline data store; changing notification code must not break app upgrades.
2. Provide an authenticated capability/public-VAPID-key endpoint. Enablement is
   an explicit button that requests permission and calls `pushManager.subscribe`
   with `userVisibleOnly: true`. Treat unsupported, not installed, denied,
   unsubscribed, expired and provider-error states separately.
3. Register `endpoint`, `p256dh`, `auth` and device metadata through the normal
   authenticated, same-origin API. Deduplicate endpoint identity, bound device
   count (initially 10), validate keys and endpoint, and support per-device test
   and revocation. Never expose endpoint/key material in lists or audit logs.
4. Persist VAPID key material once in private state and retain its generation.
   Choose a maintained Go Web Push library after dependency/license review;
   use standard payload encryption, not custom cryptography
   ([RFC 8291](https://datatracker.ietf.org/doc/html/rfc8291)). Handle deliberate
   key rotation with re-enrollment or a bounded old-key transition.
5. Send the small safe message in the push payload. `push` uses
   `event.waitUntil(showNotification(...))`; `notificationclick` focuses/opens
   an allowlisted same-origin relative incident/job URL. Tag by incident
   generation, not by device, so unrelated failures remain distinct.
6. Opening details follows normal login. Preserve only a validated relative
   return path through login; do not put a session/access token in the URL or
   grant privileges based on a notification click.
7. Reconcile browser/server enrollment whenever the PWA is opened and support
   permission revocation/reinstallation. Do not depend solely on background
   subscription-change callbacks for renewal. Badge counts are optional later
   polish, not a requirement for reliable notification handling.

Fusznik provides a useful local reference: `server/app/api.py` implements the
manifest/SW and enrollment; `server/app/services/web_push.py` handles VAPID,
endpoint validation and stale subscriptions; `server/tests/test_push_authorization.py`
exercises revocation. It uses `pywebpush` in Python; reuse the design and test
cases, not that implementation in the Go backend.

Deliberately differ from Fusznik in two places. Its in-memory background tasks
and fixed 300-second TTL do not satisfy this reliability requirement. Its
subscription lifetime follows a long-lived session; Stacklab's normal session
has a 12-hour idle and 7-day absolute limit. Model notification enrollment as a
separate durable device authorization: natural session expiry requires login
for details but does not silently stop alerts. Explicit logout from that PWA
revokes its device; password change and “revoke all devices” invalidate all
device authorizations via the security generation. Re-check that generation
before every send. Maintain a server-side browser/device binding across natural
session expiry and re-login. Successful authenticated logout must revoke the
bound device atomically with the session; do not rely on a separate best-effort
JavaScript unsubscribe request. The current logout endpoint requires an active
session: after expiry, require re-login before server-side device revocation and
explain that pending revocation is unconfirmed while offline. Browser permission
can still be disabled locally. Already accepted provider messages cannot be
recalled. Explain this behaviour during enrollment and test races.

## Security, Storage And Compatibility

Use existing single-operator authorization; no new user/RBAC subsystem is needed.
Channel edits/tests, device enrollment/revocation and policy/mute changes are
authenticated, same-origin and audited without secrets. Monitoring ingestion
has its own restricted credential and rate/size limits, not a generic public
webhook that can invoke operations.

There is no general encrypted secret store today. Follow the private-directory
pattern used by [backup credentials](../../internal/backup/repository.go):
service-owned directory `0700`, secret files `0600`, atomic replacement and
explicit references in settings. Store ntfy/Telegram credentials and VAPID
private keys there; protect the SQLite database and subscription keys as private
state. Do not claim encryption at rest merely because a value is masked in GET.
Write-only fields need distinct keep/replace/remove semantics.

Webhook URLs, ntfy tokens, push endpoints, payload keys and optional annotation
text are sensitive. Mask URLs where they embed secrets, redact safe error
classes, bound response bodies and strip log/config/credential values before
rendering. Do not persist provider response bodies or send raw `.env`, Compose,
command output, repository URLs or arbitrary filesystem paths in phone alerts.
In summary mode, disk space and inode alerts identify the filesystem using
only its validated `mountpoint` label. Minimal mode hides this detail.

Apply different URL policies to different trust boundaries:

- Operator-configured webhook/ntfy targets may intentionally use LAN/private
  addresses; support trusted HTTPS/private CAs and explicit local HTTP when
  needed. Do not break self-hosted operation with a blanket private-IP ban.
  Validate targets, restrict schemes, refuse redirects by default and never
  forward credentials to a changed origin. Bound timeouts and response sizes.
- Browser-supplied push endpoints must use HTTPS and supported provider hosts;
  validate DNS/public-address policy at registration and connection time,
  including IPv6, redirect refusal and DNS rebinding protection. Keep the
  provider allowlist versioned and review changes; do not accept arbitrary URLs.
- Notification click URLs are same-origin validated application routes. External
  monitoring annotations cannot choose arbitrary navigation or network fetches.

Extend private-state backup to include settings, queue and VAPID material in a
consistent snapshot. Same-installation restart/upgrade retains identity and
subscriptions. Disaster restore or clone must pause dispatch until host review,
expire obsolete pending messages, create a new security generation and require
device re-enrollment: an old snapshot can contain devices revoked after it was
taken. VAPID key retention is separate from recipient authorization. A clone gets
a new installation identity and origin; a same-installation recovery may keep
the installation identity after review.

Implement an explicit restore hook/marker independent of configured backup plans.
The existing backup host review compares `/etc/machine-id`, so it cannot detect
a same-machine restore or a complete clone carrying that same ID. Document a
manual dispatch-disable/reset/re-enrollment procedure for file copies made
outside supported recovery; do not claim automatic detection of every clone.
Do not intentionally run two recovered instances as the same origin.
Do not include credentials in a normal settings export or managed Git workspace.

Migration is additive and idempotent:

- Convert `notifications_v2` and legacy webhook settings, preserving disabled
  channels and every existing toggle. Do not silently enable new phone traffic.
- Map `job_failed` to the corresponding existing failure/protection routes,
  including existing backup resolved/resumed behaviour; expose the categories
  separately afterwards. Preserve old log/success preferences even when new
  installation presets differ.
- Keep existing REST fields and webhook event names/payloads through a compatibility
  adapter; new internal event names must not break webhook consumers. Add envelope
  fields compatibly or require explicit opt-in to a new webhook schema.
- A legacy settings PUT edits only the legacy subset and cannot reset new
  channels/rules. Migrate secrets without returning their values; record schema
  version and define a rollback export before removing obsolete secret copies.
- Set an activation cursor: do not replay all retained terminal jobs on upgrade.
  Recover post-activation interrupted/pending work and import current backup
  incident state without duplicate direct delivery.
- Stage cutover per producer with durable idempotency keys and exactly one
  active dispatch path. Rollback pauses new workers and restores the compatible
  configuration snapshot; it must not turn a backlog into a historical flood.

## Proposed API And Code Boundaries

Preserve `GET/PUT /api/settings/notifications` and its test endpoint. Add typed
catalogue/policy/channel/device/history contracts in
[OpenAPI](../api/openapi.yaml), then regenerate frontend types. Candidate routes:

| Surface | Purpose |
| --- | --- |
| `/api/notifications/catalog` | Supported events, severity, capability, allowed scopes and default policy |
| `/api/notifications/incidents` and `/{id}` | Filtered current/history view, safe source context, separate ack/mute operations |
| `/api/notifications/deliveries` and `/{id}/retry` | Attempt history, explicit bounded retry under current policy |
| `/api/notifications/push/capabilities` | Support status and public VAPID key |
| `/api/notifications/push/devices` and `/{id}` | Authenticated enrollment/list/revoke and device-specific test |
| `/api/integrations/alertmanager/events` | Dedicated authenticated monitoring input |

Keep the server authoritative for policies, incident transitions and message
rendering. WebSocket updates may invalidate/refresh UI snapshots; REST history
and SQLite remain the truth after disconnect. Do not use the ephemeral global
activity stream as the outbox or require an open browser to evaluate alerts.

Split `internal/notifications` into catalogue/model, policy/incidents, projection,
dispatcher and provider adapters as needed. Put SQL/migrations in `internal/store`;
domain services emit structured outcomes without depending on provider clients.
Wire all workers in `cmd/stacklab/application.go`. Integration points are
`internal/jobs`, `internal/backup`, `internal/maintenancejobs`, `internal/scheduler`,
`internal/selfupdate`, `internal/imageupdates` and the existing runtime observers.
Keep hardware rules in `deploy/monitoring` and setup in `scripts/monitoring`.

## Delivery Sequence And Gates

| Stage | Concrete work | Exit gate |
| --- | --- | --- |
| 0. Contract and mobile spike | Confirm catalogue/compatibility, baseline fixtures and a disposable Web Push proof using the existing PWA | Closed PWA receives safe test payload on a physical iPhone; existing behaviour and migration expectations recorded |
| 1. Durable core | Source markers, projections, incidents, per-target outbox/attempts, lifecycle workers, retention, metrics | Process kill/restart does not lose committed events; one provider failure cannot block or repeat an already accepted independent delivery |
| 2. Existing producers and migration | Terminal/timeout/startup/self-update, backup protection handoff, update/rollback summaries, maintenance and backup check/prune scheduler admission failure | Existing preferences and backup invariants preserved; no direct/queued double sends; old webhook clients remain valid |
| 3. Settings, history and ntfy | Category routes/presets, scoped exceptions, simple mutes, channel tests, safe summaries, ntfy adapter | Operator can configure and diagnose a phone alert end to end; secrets absent from responses/history |
| 4. Runtime, boot and monitoring | Expected-state runtime/recovery, boot identity, opt-in Alertmanager bridge/setup, external availability recipe | SMART fixture fires/resolves correctly; planned stops stay quiet; total-host outage reaches independent receiver |
| 5. Production Web Push | Device authorization, VAPID storage/rotation, SW/UI and provider lifecycle | Real iOS/Android matrix, denied permission/revocation/session expiry, offline TTL and upgrade validated |
| 6. Optional summaries | Image digest announcements, daily success summaries, advanced quiet-hour grouping | No repeated announcement for unchanged digest; timezone/DST and restart-safe summary scheduling validated |

Stage 0 should de-risk iOS early. After the core and contracts stabilize, ntfy,
Web Push and monitoring adapters can be implemented in parallel. Production
Web Push should not depend on completion of optional digests. Native rules for
installations without Prometheus, SATA/USB SMART, custom templates/regex DSL,
multiple targets of every type and broader channel support remain follow-ups.

## Acceptance And Validation

Automate stateful correctness with fake clocks/providers and SQLite restart
fixtures. Use integration tests for real HTTP/auth/worker boundaries, and manual
device validation for OS behaviour that browser tests cannot establish.

1. Kill after source commit, during projection, after provider acceptance and
   before attempt commit. Recover queued work, document the possible final
   duplicate and preserve unique source/event/target relationships.
2. Webhook hangs while Telegram/ntfy succeeds; retries affect only the failing
   target. Exercise 429/Retry-After, network failures, permanent auth error,
   cancellation, expired leases, full queue and disk write failure.
3. Cover failed/timed-out/interrupted jobs, failure before job creation and
   self-update handoff across restart. A source job's result remains unchanged
   by notification delivery failure. Include prolonged repository-lock conflicts
   in the backup check/prune scheduler and missing maintenance-job admission.
4. Test partial backup destinations, retention-only failure, bad integrity,
   missing-writer recovery, protection paused/resumed, missed deadline, clock
   rollback, disabled channels and a fresh but unusable copy. Preserve the
   existing [backup reliability gates](../quality/backup-validation.md).
5. Update failure with successful/failed rollback produces one accurate summary.
   A retry that later succeeds, deliberately inactive target, one-shot service,
   planned writer-stop or manual stop does not generate false critical recovery.
6. Runtime unknown data does not resolve an incident; sustained failure and
   positive recovery do. Test counter resets, container recreation, maintenance
   expiry, escalation, flapping, per-resource dedup and suppression ordering.
7. Alertmanager duplicates, mixed firing/resolved batches, late resolutions,
   wrong token/host, oversized annotations and source outages are handled
   safely. Existing rule fixtures still pass; SATA coverage is not implied.
8. Reboot differs from process restart; first start is quiet; recovered/cloned
   state cannot send stale incidents or masquerade as the previous installation.
   Power off the target host and verify the external receiver independently.
9. Migration twice produces the same result; legacy reads/writes/webhooks remain
   compatible; disabled channels stay disabled and historical jobs stay quiet.
   Rollback is exercised with a pending backlog and protected secret files.
10. Secrets and sensitive log values never appear in safe phone payloads, errors,
    audit/history, test responses or exports. Exercise URL validation, redirects,
    DNS rebinding, same-origin click paths and forged ingest/subscription requests.
11. Physical iPhone: install through HTTPS, opt in, lock screen, close PWA, use
    cellular outside LAN without VPN, enable Focus, lose connectivity and return
    before/after TTL. Receipt can display without fetching the private API;
    opening details requires access and login. Check a current Android browser too.
12. Revoke a device while a send is pending, expire a browser session naturally,
    log out, change password, rotate VAPID, receive 404/410, reinstall PWA and
    upgrade backend/SW. Authorizations and subscription state remain consistent;
    provider acceptance is never labelled confirmed display.
    Include re-login/logout after expiry, offline revocation, previously revoked
    devices present in a restored snapshot and provider-reordered firing/recovery.
13. Quiet hours/DST, mutes, acknowledgement, grouping and deferred recovery survive
    restart. Retention and overflow remain bounded without deleting live incident
    state or starving critical deliveries. Test failed delivery followed by mute
    or stricter privacy, “Critical only” with recovery, concurrent firing/resolved
    leases and a new recurrence while the previous generation still has retries.

Run the relevant Go unit/integration and race suites for jobs, notifications,
backup and application composition; API generation/type checks; focused
frontend tests; `make check-monitoring` for rule/setup changes; and the normal
documentation checks. Record actual phone/provider/version evidence and retained
limitations in the release validation record before calling mobile delivery ready.

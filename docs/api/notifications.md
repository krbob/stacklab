# Notifications API

Stacklab persists operational notifications and delivers them without an open
browser. One SQLite outbox tracks independent webhook, Telegram, ntfy and Web
Push deliveries. Exact schemas are in [OpenAPI](openapi.yaml).

## Settings And Channels

`GET/PUT /api/settings/notifications` and
`POST /api/settings/notifications/test` retain their existing routes. Legacy
`enabled`, `configured` and `webhook_url` fields describe the webhook; new
clients should use `channels`. Omitting new fields in a legacy update preserves
their existing values.

| Channel | Configuration |
| --- | --- |
| `webhook` | Enabled state and absolute HTTP(S) URL |
| `telegram` | Enabled state, bot token and chat ID |
| `ntfy` | Enabled state, server base URL, topic and optional access token |
| `web_push` | Enabled state; devices enroll separately |

There is one configured webhook, Telegram and ntfy target, and up to ten active
Web Push devices. Telegram/ntfy secrets have keep/replace/remove semantics;
GET returns configuration flags rather than secret values. Production settings
use `app_settings.notifications_v3` and private credential files under the data
directory (`0700` directories, `0600` files). Existing settings migrate without
enabling new channels or replaying historical terminal jobs.

The `policy` object controls delivery enablement, application origin, summary
or minimal lock-screen content, minimum severity, excluded stack IDs, a timed
global mute, quiet hours and category routes. Routes select channel names,
minimum severity and recovery for `jobs`, `updates`, `backups`, `runtime`,
`host`, `monitoring`, `stacklab` and `schedules`.

Quiet hours use an IANA timezone and can allow critical alerts through; they
cannot override iOS Focus. Deferred deliveries survive restart, retain their
deadline and recheck current policy. Recovery inherits the firing incident's
recipient qualification; severity filters alone do not reject its lower-severity
resolution. Explicit mutes, disabled channels and revoked devices still apply.

`test` sends only to the selected draft channel without saving credentials or
enabling other events. Success means provider acceptance, not phone display.

## Events

| Switch | Events / behaviour |
| --- | --- |
| `job_failed` | Failed/timed-out jobs, including startup-reconciled interruptions |
| `job_succeeded_with_warnings` | Successful jobs with recorded warnings |
| `maintenance_succeeded` | Successful supported maintenance jobs |
| `post_update_recovery_failed` | Post-update health failure; excludes intentionally skipped/inactive targets |
| `stacklab_service_error` | New structured Stacklab journal errors |
| `runtime_health_degraded` | Sustained unhealthy/restarting observation per stack |
| `runtime_health_recovered` | Two consecutive healthy observations for the same incident |
| `runtime_log_error_burst` | Optional heuristic matching of repeated error-like Docker log lines |
| `backup_protection` | `backup_copy_overdue`, `backup_copy_resolved`, `backup_protection_paused`, `backup_protection_resumed` |
| `host_rebooted` | Changed Linux boot ID after a 120-second observation grace |
| `schedule_failed` | Failure before job creation or persistent admission conflicts |
| `monitoring_alert` | Allowed firing/resolved alerts received from Alertmanager |

Explicit tests generate `test_notification`. Existing webhook event names remain
compatible; added envelope fields identify category, severity, resource, source
occurrence and incident generation.

Backup protection has its own switch, initially migrated from `job_failed`.
Copy incidents use plan/destination/deadline identity. Freshness **and usable
evidence** are required for recovery; editing a schedule or grace period does
not establish protection. An operator-only pause is recorded without alarming
external delivery; system recovery pauses remain actionable. The observer
acknowledges durable enqueue independently of provider delivery. Its protection
heartbeat remains independent.

Backup summaries distinguish verified copies from failed retentions. An update
that fails but restores and verifies previous images remains failed with an
explicit recovery result. Parent updates absorb their pre-update backup child
outcome instead of sending duplicate operation failures.

Runtime conditions must remain observable for two minutes before firing. Failed
inspection, stopped stacks and unknown health cannot resolve an incident.
Managed updates and identified backup capture stops suppress their affected
scope for a bounded lifetime. The detector is conservative: it does not infer
desired replicas, alert on every stopped container, or claim to measure a
three-restart burst from the current `restarting` status.

Journal/log observers retain 30-second polling and a 15-minute burst cooldown.
Their first poll establishes a cursor; old logs are not replayed. Matching
remains heuristic and opt-in. Runtime firing is followed by recovery rather
than repeating on every poll.

The maintenance scheduler persists pending handoff across restart. A single
resource-conflict skip stays quiet; repeated skipped slots can alert. Backup
check/prune admission keeps the first unsatisfied slot: resource conflicts get
one hour of grace, other admission failures five minutes. Once a job exists,
its outcome owns the failure notification.

## Durable Delivery And History

Terminal-job source markers are inserted in the same SQLite transaction as the
terminal state, including the self-update helper's direct database update. A
projector creates immutable events and one row per selected target.

- Provider calls run outside transactions with bounded concurrency, independent
  timeouts and durable worker leases.
- Transient network errors, 408/429 and appropriate 5xx retry with backoff/jitter
  and bounded `Retry-After`. Authentication/configuration failures are visible
  permanent failures. Web Push 404/410 retires that subscription.
- One failed channel does not resend another channel's accepted delivery. A
  crash between provider acceptance and database commit can still duplicate a
  message: external delivery is at least once within its deadline.
- Operational messages have a 24-hour useful lifetime; reboot information one
  hour. Web Push provider TTL is bounded by the remaining useful lifetime.
- Recovery atomically selects recipients with provider-accepted or in-flight
  firing attempts, suppresses pending firing work and queues its own occurrence.
  In-flight requests cannot be recalled or strictly ordered against recovery;
  conservative selection can send recovery when that firing attempt ultimately
  fails. New targets do not receive old events.
- The queue allows 10,000 pending deliveries, reserving 1,000 for critical
  traffic. Full-queue errors leave source projection pending. Event history is
  retained 90 days and attempts 30 days; unresolved incidents and pending work
  are protected from ordinary cleanup.

`GET /api/notifications/deliveries?limit=50&state=failed` returns safe history
and queue counts. States are `pending`, `sending`, `retry`, `accepted`, `failed`,
`expired` and `suppressed`. `POST /api/notifications/deliveries/{id}/retry` retries
a failed delivery within its original lifetime and current policy; it cannot
replay accepted, suppressed or expired messages.

Compatible webhooks retain `event`, `sent_at`, `source`, `summary` and optional
job/backup/runtime context. Headers remain `Content-Type: application/json`,
`User-Agent: Stacklab-Notifications/1` and `X-Stacklab-Event`. Durable payloads
remove raw job errors and log samples. Credentials and arbitrary provider
response bodies are absent from history.

## Web Push Devices

| Route | Purpose |
| --- | --- |
| `GET /api/notifications/push/capabilities` | Capability and public VAPID key |
| `GET /api/notifications/push/devices` | Safe device metadata |
| `POST /api/notifications/push/devices` | Explicit enrollment or authorized refresh |
| `DELETE /api/notifications/push/devices/{id}` | Revoke one device |
| `DELETE /api/notifications/push/devices` | Revoke all devices |
| `POST /api/notifications/push/devices/{id}/test` | Test one device |

Configure `STACKLAB_WEB_PUSH_SUBJECT` to an HTTPS identity or `mailto:` contact;
an HTTPS `STACKLAB_PUBLIC_URL` can provide the identity fallback. Enrollment
requires HTTPS and an explicit browser permission gesture. On iOS/iPadOS 16.4+,
install the PWA on the Home Screen first. The encrypted push includes the safe
visible message, so display does not fetch the private API; opening details
still requires access to Stacklab and normal login.

Device authorization is distinct from browser-session expiry. Natural expiry
does not stop notifications. Explicit PWA logout revokes its associated device;
password changes and revoke-all invalidate device grants. Lists never return
endpoints or subscription keys. VAPID keys persist privately; changing their
generation requires enrollment again. The existing service worker opens only
validated application links; lock-screen messages cannot invoke operations.
Real-iPhone/Android display, Focus and offline delivery remain release checks.

## Monitoring Input And Recovery

`POST /api/settings/notifications/monitoring-token` rotates a dedicated token
and returns it once. `POST /api/integrations/alertmanager/events` uses it as a
Bearer credential without browser cookies. Input is bounded to 256 KiB and
100 non-truncated alerts. The configured host and `stacklab_monitoring="true"`
label must match. Only bundled known rule names are forwarded; native job
notifications own generic job failures. Untrusted annotations/URLs cannot
become fetches or arbitrary click destinations.

Validated labels and start time deduplicate firing/resolved state; late firing
cannot reopen a resolved generation. A rule ceasing to fire is described as
that observation, not proof of healthy hardware. See [monitoring setup](../ops/monitoring.md)
for the optional receiver. The setup script does not install Alertmanager or
alter existing receivers.

On restore, the recovery marker included in supported private-state captures
disables outgoing notifications and monitoring ingestion,
suppresses obsolete pending work and revokes devices. Review channels, generate
a new ingest token and re-enroll devices before resuming. Use a monitor/receiver
outside the host for host or Stacklab outages: the stopped service cannot
report its own outage.

Older snapshots and manual database-only restores require creating the marker
before startup; see [offline recovery](../ops/backup-and-recovery.md). An
unmarked database copy cannot reliably be distinguished from an ordinary restart.

## Remaining Work

The [implementation plan](../product/notifications-and-mobile-delivery.md) also
describes optional acknowledgement/inbox UI, per-service or per-plan/destination
rules and mutes, digest/grouped quiet-hour summaries, configurable incident
reminders, measured restart counters/desired replicas, multiple targets per
provider type and further channels. These are not implemented API guarantees.
Hardware collection remains selected NVMe/PCIe/Btrfs; SATA/USB SMART is separate.

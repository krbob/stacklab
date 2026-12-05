# Product Documentation

These documents define who Stacklab is for, which problems it solves, and where
the product is heading.

## Current documents

- [Notifications and mobile delivery](notifications-and-mobile-delivery.md) —
  candidate implementation plan for reliable delivery, event policy, ntfy,
  PWA Web Push and integration with existing hardware monitoring.

- [Incoming configuration changes](git-incoming-changes.md) — reviewed Git
  downloads and explicit configuration reload for affected stacks.

- [Stack access visibility](stack-access-visibility.md) — discussion conclusions
  and candidate plan for advisory host-access summaries and Compose change
  previews; path restrictions are deferred and `/mnt` workflows remain supported.

- [Backup diagnostics and unlock corrections](backup-diagnostics-and-unlock.md) —
  implemented sixth-round diagnostic context, lock age, repair and focused UI contract.

- [Backup repository safety](backup-repository-safety.md) — implemented fifth-round
  classification, maintenance policy, guarded unlock and current-evidence review.

- [Backup operational recovery](backup-operational-recovery.md) — implemented
  fourth-round transport, stale-lock, maintenance retry and recovery UI contract.

- [Backup evidence and recovery corrections](backup-evidence-and-recovery.md) —
  implemented third-round integrity, ACL restore, overdue observation and UI corrections.

- [Backup reliability and recovery hardening](backup-reliability.md) — accepted
  repair plan and release gate following the backup review.
- [Backup reliability completion](backup-reliability-completion.md) — second-round
  replacement, retention, operational recovery and validation contract.

- [Scope](scope.md) — product statement, target environment, operator model,
  principles, source of truth, and success criteria.
- [Non-goals](non-goals.md) — deliberate boundaries that keep Stacklab focused.
- [MVP baseline](mvp.md) — implemented first-generation capability baseline
  and the work intentionally deferred beyond it.
- [Roadmap](../roadmap.md) — current priorities after the MVP baseline.
- [Native backup and recovery](backup-and-recovery.md) — implemented product direction
  for source selection, multiple destinations, consistency, and restore;
  native restic/rclone orchestration, reviewed restore and offline state recovery.
- [Backup protection and recovery experience](backup-experience.md) — accepted
  implementation plan for the protection dashboard, file browser, continuous
  recovery, execution history, guided setup and maintenance schedules.

For implementation boundaries, continue with the
[domain model](../domain/README.md),
[system architecture](../architecture/README.md), and
[information architecture](../ui/information-architecture.md).

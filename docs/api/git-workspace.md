# Git Workspace Contract

This document defines the current contract for Git visibility and selective write flows inside the local Stacklab workspace.

It is intentionally narrower than full GitOps or a generic Git client.

## Goals

- expose local Git state for the managed `stacks/` and `config/` subtrees
- make UI edits auditable in a Git-aware workflow
- support selective per-file commits and later push without leaving Stacklab
- review incoming changes, download a pinned upstream revision, and apply affected stacks
- preserve enough metadata for stack-scoped quick selection in UI later

## Non-Goals

- initial workspace clone, rebase, and unattended synchronization
- branch switching
- generic Git browser for arbitrary host repositories

## Workspace Boundary

Git visibility is limited to the Stacklab workspace root:

```text
<managed-stacklab-root>
```

Typical values:

- package-managed install: `/srv/stacklab`
- tarball install: `/opt/stacklab`

Only these managed subtrees are exposed:

- `stacks/`
- `config/`

Local file editing, status and selective commits remain limited to those roots.
The incoming-change review additionally lists and diffs all paths changed by a
whole-branch synchronization, including files outside managed roots. Those paths
do not gain managed file editing or deletion APIs. Reconciliation can choose an
existing version or deletion for those paths in its private merge draft; custom
text editing remains limited to ordinary managed files.

## Incoming changes and configuration reload

The [product contract](../product/git-incoming-changes.md) describes the
`/config/remote` flow, reached through **Remote updates** in Config. Config fetches
on entry and browser focus/visibility return, with a one-minute cooldown shared
by automatic checks. The editor remains available offline; fetch never replaces
editor contents. Remote updates and **Check remote** explicitly check again.
Commit/push also check again: incoming changes require an explicit local-commit
choice or reconciliation before push. There is no unattended polling/deployment.

- `POST /api/git/workspace/incoming` fetches only the configured upstream branch
  with the service account's Git credentials, then returns current/target commits,
  ahead/behind counts, checked time, changed files, `can_pull`, `blocked_reason`,
  `expected_state`, `local_changes` (whole-checkout uncommitted path count),
  `can_reconcile`, optional `reconcile_blocked_reason` and `last_pull`.
  Fetch does not update working files. Diverged histories retain a file comparison;
  this comparison alone is not the proposed merge result.
- `POST /api/git/workspace/incoming/diff` accepts `path` and `expected_state`.
  Only exact paths in that review are accepted; pathspec expansion, external diff
  commands and textconv are disabled. Diff output is capped at 256 KiB with
  `truncated: true` while the subprocess output continues draining.
- `POST /api/git/workspace/pull` accepts `expected_state`. It rechecks HEAD,
  branch/upstream and the fetched target; it applies the exact reviewed commit,
  not an implicitly refreshed newer remote tip. Success returns `updated` and
  `receipt` (branch, before/after commits, download time and changed files).

All three require an authenticated same-origin request. An unavailable Git
checkout or missing upstream is represented in the review. Stale reviews return
`409 edit_conflict`; local edits overlapping incoming paths, untracked or ignored
file collisions, divergence, unfinished operations or submodules block download.
Unrelated local edits and runtime files do not block a fast-forward and are
preserved. `can_pull` is based on collision checks and a native dry-run checkout,
not on `local_changes == 0`. A rejected checkout returns
`blocked_reason: "checkout_conflict"`. Approval repeats these checks and returns
`409 pull_blocked` if the checkout is no longer safe. Reconciliation continues to
require a clean checkout. Permission, authentication and SSH identity errors use existing
Git error codes; generic failures return sanitized `502 git_sync_failed`.

Download uses native fast-forward checkout, disables hooks/autostash/submodule
recursion, and refuses overwriting ignored files. It shares the Git mutation
lock, holds a global host-job reservation, and excludes synchronous workspace
edits. Other processes writing this checkout still require operator coordination.
Once admitted, checkout has a bounded context independent of browser disconnect;
its `git_pull` job and audit entry record completion or failure.

`<data-dir>/git-sync.json` stores the latest download receipt and a prepared
receipt before checkout. If interrupted after HEAD advances, the next review
recovers the prepared receipt by checking branch and commit ancestry. Receipt
errors block new downloads. This is download history, not deployment evidence.

The UI offers **Reload configuration** for affected existing stacks through the
existing `recreate` action (`compose up -d --force-recreate`) and **Deploy
configuration** (`up`) for new definitions. Both use existing jobs, validation,
locks, progress and audit. Confirmation explains interruption and possible
startup of stopped services. Missing/invalid definitions are not applied;
shared paths and Dockerfile changes require dependency/build review. Applications
that watch mounted configuration can react before the explicit Compose action.

## Isolated reconciliation

Local edits must first be explicitly committed in Changes. No implicit stash or
commit is created for untracked/dirty files. Only diverged commits with a clean
checkout, supported index flags and no submodules can start reconciliation.

Remote updates checks the upstream before loading the saved draft because
both operations take the workspace Git lock. A draft for earlier commits is
read-only and does not block a fast-forward. Use **Download reviewed changes**
directly if the current check allows it. If the check fails, you can still
inspect or explicitly discard the saved draft. Check the remote again before
downloading or applying a merge.

| Endpoint | Request | Result |
| --- | --- | --- |
| `GET /api/git/workspace/reconcile` | None | `draft`, or `null` when no draft exists. |
| `POST /api/git/workspace/reconcile/prepare` | Reviewed `expected_state` | A new durable draft; an existing draft must be explicitly discarded first. |
| `POST /api/git/workspace/reconcile/file` | `id`, `revision`, exact `path` | Base/local/remote versions for conflicts, saved resolution and the candidate diff against local HEAD. |
| `POST /api/git/workspace/reconcile/resolve` | `id`, `revision`, `path`, `choice`, optional `content` | Updated draft with incremented revision. Choices: `local`, `remote`, `delete`, `edit`. |
| `POST /api/git/workspace/reconcile/discard` | `id`, `revision` | `discarded: true`; only private draft data is removed. |
| `POST /api/git/workspace/reconcile/apply` | `id`, `revision` | `updated` and synchronization `receipt`; audited as `git_reconcile`. |

All endpoints require authentication; POSTs require same-origin. Draft responses
identify both commits, branch, creation time, changed files, conflicts and their
resolution state, `ready` and `applied`. Version responses distinguish absent
files from empty files and include mode/size. `text: null` means a binary, large
or non-regular version; it may still be selected without converting its contents.
Custom text is UTF-8 without NUL, limited to 256 KiB. Diff output has the same cap
and an explicit truncation flag. Preparation is capped at 100 conflicting paths
and 2000 changed paths; durable draft metadata is capped at 8 MiB.

`<data-dir>/git-reconcile` holds one private draft. A separate repository fetches
the pinned local/remote commits, performs native merge, and retains immutable
initial index stages. Resolutions rebuild a temporary candidate index; a failed
save cannot mutate a previously saved result. Host/global Git configuration,
external merge drivers/filters, hooks, signing and rerere are not inherited by
this repository. Files and contents are never interpolated into shell commands.

Apply creates a two-parent merge commit in the draft, imports it, and fast-forwards
the managed checkout. It rechecks the pinned state and the entire working tree;
hidden index flags, native locks, ignored-file collisions, concurrent editor and
host/stack operations remain protected. A prepared receipt precedes checkout.
No automatic force push, history rewrite or deployment occurs. The merge commit
uses the identity `Stacklab <stacklab@localhost>`; both original histories retain
their authors. Native checkout is not a transaction with external file writers.

Stale requests return `409 draft_stale`, existing drafts `409 draft_exists`,
unsupported checkout state `409 reconcile_blocked`, invalid resolutions
`400 invalid_resolution`, and exceeded limits `413 content_too_large`. Other Git
errors use the sanitized synchronization errors above. Unrelated histories and
unsupported native merge failures preserve the checkout and return an error.

## Repository Assumptions

The backend should treat Git as optional.

Meaning:

- if the Stacklab workspace is a Git repository, return read-only Git metadata
- if not, return a healthy `available: false` response, not a hard error

This allows Stacklab to run both:

- with Git-backed operator workflows
- without Git at all

## Core Model

## Managed Scopes

Each changed file belongs to one of:

- `stacks`
- `config`

## File Status

Suggested normalized statuses:

- `modified`
- `added`
- `deleted`
- `renamed`
- `untracked`
- `conflicted`

Notes:

- backend may derive these from Git porcelain status
- UI should not need to parse raw `XY` Git codes

## Stack Context

When the first path segment under the managed root matches a stack ID, backend should include:

- `stack_id`

Examples:

- `config/demo/app.conf` → `stack_id: "demo"`
- `stacks/demo/compose.yaml` → `stack_id: "demo"`
- `config/shared/traefik.yml` → `stack_id: null`

## REST Endpoints

## `GET /api/git/workspace/status`

Purpose:

- fetch current Git status for the managed Stacklab workspace

Response when Git workspace is available:

```json
{
  "available": true,
  "repo_root": "/srv/stacklab",
  "managed_roots": ["stacks", "config"],
  "branch": "main",
  "head_commit": "abc1234def5678",
  "has_upstream": true,
  "upstream_name": "origin/main",
  "ahead_count": 1,
  "behind_count": 0,
  "clean": false,
  "items": [
    {
      "path": "config/demo/app.conf",
      "scope": "config",
      "stack_id": "demo",
      "status": "modified",
      "old_path": null,
      "permissions": {
        "owner_uid": 1000,
        "owner_name": "bob",
        "group_gid": 1000,
        "group_name": "bob",
        "mode": "0644",
        "readable": true,
        "writable": true
      },
      "diff_available": true,
      "commit_allowed": true,
      "blocked_reason": null
    },
    {
      "path": "config/demo/new.env",
      "scope": "config",
      "stack_id": "demo",
      "status": "untracked",
      "old_path": null,
      "permissions": {
        "owner_uid": 1000,
        "owner_name": "bob",
        "group_gid": 1000,
        "group_name": "bob",
        "mode": "0644",
        "readable": true,
        "writable": true
      },
      "diff_available": true,
      "commit_allowed": true,
      "blocked_reason": null
    },
    {
      "path": "stacks/demo/compose.yaml",
      "scope": "stacks",
      "stack_id": "demo",
      "status": "modified",
      "old_path": null,
      "permissions": {
        "owner_uid": 1000,
        "owner_name": "bob",
        "group_gid": 1000,
        "group_name": "bob",
        "mode": "0644",
        "readable": true,
        "writable": true
      },
      "diff_available": true,
      "commit_allowed": true,
      "blocked_reason": null
    }
  ]
}
```

Response when Git is not available for the workspace:

```json
{
  "available": false,
  "repo_root": "/srv/stacklab",
  "managed_roots": ["stacks", "config"],
  "reason": "not_a_git_repository"
}
```

Notes:

- `items` should include only changed files under managed roots
- unchanged files are excluded
- missing Git repositories must return a degraded `available: false` response, not `500`
- each item should expose:
  - `permissions`
  - `diff_available`
  - `commit_allowed`
  - `blocked_reason`
- sort should be deterministic:
  - by `scope`
  - then by `stack_id` / `path`

## `GET /api/git/workspace/diff`

Purpose:

- fetch unified diff for one changed file

Query parameters:

- `path` required managed path such as `config/demo/app.conf`

Response:

```json
{
  "available": true,
  "path": "config/demo/app.conf",
  "scope": "config",
  "stack_id": "demo",
  "status": "modified",
  "old_path": null,
  "permissions": {
    "owner_uid": 1000,
    "owner_name": "bob",
    "group_gid": 1000,
    "group_name": "bob",
    "mode": "0644",
    "readable": true,
    "writable": true
  },
  "diff_available": true,
  "blocked_reason": null,
  "is_binary": false,
  "diff": "@@ -1,2 +1,2 @@\n-server_name old.local;\n+server_name demo.local;\n",
  "truncated": false
}
```

For unreadable files:

```json
{
  "available": true,
  "path": "config/demo/certificate.p12",
  "scope": "config",
  "stack_id": "demo",
  "status": "modified",
  "old_path": null,
  "permissions": {
    "owner_uid": 0,
    "owner_name": "root",
    "group_gid": 0,
    "group_name": "root",
    "mode": "0600",
    "readable": false,
    "writable": false
  },
  "diff_available": false,
  "blocked_reason": "not_readable",
  "repair_capability": {
    "supported": true,
    "recursive": true
  },
  "is_binary": false,
  "diff": null,
  "truncated": false
}
```

Notes:

- untracked files should diff against an empty file
- deleted files should still return metadata and diff text when practical
- binary files should not return inline content
- unreadable files should return metadata with `diff_available: false`
- output is retained up to 256 KiB while the Git pipe continues draining;
  larger diffs set `truncated = true` without buffering the complete diff

## Error Handling

Suggested error codes:

- `not_found`
- `validation_failed`
- `path_outside_workspace`
- `git_unavailable`
- `internal_error`

Examples:

- asking for `path=../etc/passwd` → `400 path_outside_workspace`
- asking for a path outside `stacks/` or `config/` → `400 validation_failed`
- asking for a path with no current change entry → `404 not_found`
- trying to commit an unreadable changed file → `409 permission_denied`

## UI Expectations

Expected first UI surface:

- Git visibility lives inside `/config`, not a separate `/git` route
- tree panel gains a mode toggle:
  - `Files`
  - `Changes`
- `Files` browses `config/`; `Changes` shows changed files under both `config/` and `stacks/`
- `Changes` offers **Delete file** for eligible files, including untracked Compose backups absent from `Files`
- clicking a changed file opens unified diff in the right panel
- eligible tracked files offer **Discard changes** (modified) or **Restore file** (deleted), with an explicit review of the full path and source commit

Recommended grouping:

- by `stack_id`
- with an `Other` group for paths outside stack-specific directories

## `DELETE /api/git/workspace/file`

Deletes one regular file currently listed in Changes after explicit review. Send
its full managed `path` (for example `stacks/samba/compose.yaml.bak-20260806T1108`)
and `expected_modified_at` from the diff response. Diff responses expose
`delete_allowed` and `modified_at` for eligible files; clients hide the action
when either is absent.

Directories, symbolic links, paths through symbolic links, Git metadata, and the
active `stacks/<id>/compose.yaml` and `stacks/<id>/.env` are protected. Use stack
management for active stack files. Clean or ignored files cannot be deleted
through this endpoint. Deletion requires a session and same-origin request,
checks the modification time, and shares the commit/push mutation lock.

Success returns `deleted`, `path`, `scope`, `stack_id`, and `audit_action`
(`delete_config_file`). The audit records the full managed path. The UI refreshes
Changes and Files: an untracked backup disappears, while deletion of a tracked
file remains a change to commit. Deletion does not stage, commit, push, or create
a backup. The review explicitly warns that an untracked file needs an operator's
backup for recovery.

A stale review returns `409 edit_conflict`, insufficient directory permissions
return `409 permission_denied`, and a simultaneous Git mutation returns
`409 operation_in_progress`. Protected active stack files return
`400 reserved_path`; non-regular files return `400 path_not_file`; a missing or
no-longer-changed file returns `404 not_found`.

## `POST /api/git/workspace/restore`

Restores one modified or deleted regular file under `config/` or `stacks/` to
its version in the last local commit (`HEAD`), including its staged changes.
Active stack `compose.yaml` and `.env` files are supported. The operation does
not create a commit, push, or deploy; services reading configuration files may
pick up the restored content.

```json
{
  "path": "config/demo/app.conf",
  "expected_state": "<restore_state from the reviewed diff>"
}
```

Diff responses expose `restore_allowed`, and, when eligible, `restore_state`
and `restore_commit`. The opaque state token covers the exact path, HEAD,
that file's index entry, and its working-copy contents, mode, size and mtime
(or absence). The server checks it again before replacing the file. A stale
review returns `409 edit_conflict`; reload the diff before trying again.

New files absent from HEAD, renames, conflicts, directories, symbolic links,
paths through symbolic links, and Git metadata cannot be restored through this
endpoint. New untracked files retain the separate **Delete file** action.
Deleted parent directories are recreated as needed. For an existing file,
Stacklab preserves read/write permissions, ACLs and supported extended
attributes, and restores Git's execute bit. As in the workspace editor, if the
system denies assigning the existing owner or group to the replacement, the
replacement keeps the Stacklab service's ownership. This allows **Discard
changes** after ACL-based **Repair access**. Stacklab still needs permission to
create and replace files in the parent directory.

Restoration requires authentication and a same-origin request, shares the Git
mutation lock, and holds an exclusively owned `index.lock`. An existing lock
or merge/rebase/cherry-pick operation returns `409 operation_in_progress`.
A temporary checkout and index prepare the selected restoration without
changing unrelated staged or working-copy files. File replacement and index
installation are separate filesystem operations; if index finalization fails
after replacement, the request reports an error and the operator should refresh
Changes to inspect the current state.

Success returns `restored`, `path`, `scope`, `stack_id`, `head_commit`, and
`audit_action` (`git_restore_file`). The audit includes the full managed path
and source commit. The UI refreshes both Changes and Files, clearing the old
diff. Discarded uncommitted content is not backed up or recoverable in Stacklab.

Other errors: `400 validation_failed`, `400 path_outside_workspace`,
`400 restore_not_supported`, `404 not_found`, `409 permission_denied`,
`503 git_unavailable`.

## `POST /api/git/workspace/commit`

Purpose:

- create one local Git commit from a selected set of changed managed files

Request body:

```json
{
  "message": "Update demo stack settings",
  "paths": [
    "config/demo/app.conf",
    "stacks/demo/compose.yaml"
  ]
}
```

Notes:

- `paths` is the primary write model
- UI may offer quick-select per stack, but backend still receives explicit file paths
- each selected path must currently be changed under `stacks/` or `config/`
- conflicted files must be rejected
- Stacklab builds the selected commit in an isolated temporary index; unrelated staged
  and unstaged changes in the real index/worktree are preserved
- Stacklab acquires `index.lock` exclusively before the commit transaction and never
  removes a lock whose file identity it does not own
- any existing `index.lock`, regardless of age, returns `409 operation_in_progress`;
  stale-lock recovery remains an explicit operator action
- after the commit, the real index is atomically reconciled to the new `HEAD`, so the
  committed paths are clean while unrelated staged state remains staged

Response:

```json
{
  "committed": true,
  "commit": "abc1234def5678",
  "summary": "Update demo stack settings",
  "paths": [
    "config/demo/app.conf",
    "stacks/demo/compose.yaml"
  ],
  "remaining_changes": 3
}
```

Suggested error codes:

- `validation_failed`
- `path_outside_workspace`
- `not_found`
- `conflicted_files_selected`
- `permission_denied`
- `nothing_to_commit`
- `operation_in_progress`
- `git_unavailable`

## `POST /api/git/workspace/push`

Purpose:

- push current branch `HEAD` to its configured upstream

Request body:

- none

Response:

```json
{
  "pushed": true,
  "remote": "origin",
  "branch": "main",
  "upstream_name": "origin/main",
  "head_commit": "abc1234def5678",
  "ahead_count": 0,
  "behind_count": 0
}
```

Notes:

- the current version only supports push to the current upstream
- push does not switch branches, force push, pull, merge, or rebase
- if branch has no upstream, backend should return a clear non-500 error
- if there is nothing ahead to push, backend may return `pushed: false`

Suggested error codes:

- `git_unavailable`
- `upstream_not_configured`
- `git_auth_failed`
- `git_host_key_failed`
- `permission_denied`
- `push_rejected`

## UI Expectations For Commit And Push

- commit/push live on top of the existing `/config` `Changes` surface
- primary selection stays per-file
- stack quick-select is a convenience action that expands to file paths
- push should be available only when workspace has an upstream and local commits ahead of remote

Blocked diff responses include `repair_capability` from the same permission
helper used by Files. Changes offers **Repair access** when supported, uses
the existing config or stack workspace repair endpoint with a path relative to
that workspace, then refreshes Git status, commit eligibility, and the selected
diff. Repairing one file does not navigate away from Changes or reopen it if
the operator selected a different file while repair was running.

Push uses the Stacklab service account's Git/SSH environment and disables
terminal credential prompts. It does not inherit credentials from an operator's
interactive shell. Authentication or repository authorization failures return
`502 git_auth_failed`; SSH server identity failures return
`502 git_host_key_failed`; file/key access failures return
`409 permission_denied`. These responses explain the configuration to check
without exposing Git output, remote URLs, or credentials. See
[Git authentication under systemd](../ops/systemd.md#git-authentication).

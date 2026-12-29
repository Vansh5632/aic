# ADR-0013: Project Storage Implementation

- **Status:** Accepted for the M5 choices it records. The lab qualification is `docs/qualification/m5-2026-12-03.md`.
- **Date:** 2026-12-02
- **Scope:** How M5 implements ADR-0007 on the current single host: resource and binding states, detach, revoke, mount targets, the host directory layout, import, anonymous Git clone, and the M5b user-namespace addendum
- **Related:** ADR-0007 (Project Storage), ADR-0011 (Lifecycle, Journal, and Crash Recovery), FR-33 through FR-63, FR-66, FR-52

## Context

ADR-0007 already decides ownership, the binding matrix, broker-only mounts, intent before effect, and quarantine before purge. M5 needs the state names, the detach rule, the revoke rule, the reserved mount targets, the host layout, and the import and clone limits. Those were not a second product design. They are the implementation choices for the accepted contract.

M5 is split. M5a builds storage on the Docker daemon as it is configured today. M5b enables `userns-remap` and per-project user and group ids. The addendum at the end records the M5b choices.

## Decision

### Resource states

A resource is one of `PROVISIONING`, `READY`, `PROVISION_FAILED`, `DELETE_REQUESTED`, `QUARANTINED`, `PURGED`, or `RECOVERY_REQUIRED`. `READY` and `DELETE_REQUESTED` are the ADR-0007 names. The other five are this record.

| From | Event | To |
| --- | --- | --- |
| `PROVISIONING` | published and identity checked | `READY` |
| `PROVISIONING` | definitive failure before publication | `PROVISION_FAILED` |
| `PROVISIONING` | identity cannot be verified | `RECOVERY_REQUIRED` |
| `READY` | authorized deletion | `DELETE_REQUESTED` |
| `READY` | identity cannot be verified | `RECOVERY_REQUIRED` |
| `DELETE_REQUESTED` | quarantine rename checked | `QUARANTINED` |
| `DELETE_REQUESTED` | identity cannot be verified | `RECOVERY_REQUIRED` |
| `QUARANTINED` | verified purge finished | `PURGED` |
| `QUARANTINED` | identity cannot be verified | `RECOVERY_REQUIRED` |
| `RECOVERY_REQUIRED` | published identity matches | `READY` |
| `RECOVERY_REQUIRED` | quarantined identity matches | `QUARANTINED` |
| `RECOVERY_REQUIRED` | purge is already complete | `PURGED` |

Any other transition is rejected. `PURGED` keeps the row as the tombstone. `PROVISION_FAILED` and `PURGED` accept no further event. A missing payload, or a marker that does not match, becomes `RECOVERY_REQUIRED`. Reconciliation does not create an empty directory in its place.

The owning project is immutable. The resource row is not deleted. `generation` starts at 1 and never decreases. It advances on each accepted state change.

### Binding states and observed access

A binding is `ACTIVE`, then `REVOKING`, then `REMOVED`. `DETACHED_VERIFIED` is the observed access of a mount, not a binding state.

A mount instance access is `VERIFIED_RO`, `VERIFIED_RW`, `UNKNOWN`, or `DETACHED_VERIFIED`. `UNKNOWN` may become `VERIFIED_RO`, `VERIFIED_RW`, or `DETACHED_VERIFIED`. `VERIFIED_RO` and `VERIFIED_RW` may become `DETACHED_VERIFIED`. No other access change is accepted.

### Detach

A runtime generation is detached when its container has been removed, inspect by that container id returns not-found, and a label search for that runtime id finds nothing. A stop acknowledgement is not detach. `UNKNOWN` still counts as a potential writer.

### Revoke

`aic env unbind` records `REVOKING` and keeps the reservation. It does not stop the environment. The binding stays `REVOKING` until that environment's current generation is recreated or deleted and detach has been verified. The step to `REMOVED` is the transaction that releases the reservation, and only after every mount instance for that binding is `DETACHED_VERIFIED` or was never created.

Recreation builds the mount plan from `ACTIVE` bindings only. A new `EXCLUSIVE_RW` reservation, and the step from `REVOKING` to `REMOVED`, require `DETACHED_VERIFIED` on every earlier generation that mounted that resource. `UNKNOWN` blocks both.

Deleting an environment removes the runtime, verifies absence, then releases that environment's bindings. It does not delete a resource.

### Mount targets

A target is absolute, cleaned, and contains no `..`. Two targets in one environment must not be equal and must not nest. The reserved targets are `/`, `/run/platform`, `/aic-launcher`, `/proc`, `/sys`, `/dev`, `/etc`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, and `/var/run`.

### Host layout

`--storage-root` is required and has no default. The lab scripts pass a directory on the XFS disk, under `/var/lib/aic/storage` when the daemon is the lab service. The layout is:

```text
resources/<resource-id>/identity.marker
resources/<resource-id>/payload
staging/<operation-id>/
quarantine/<operation-id>/
```

`resources`, `staging`, and `quarantine` are created inside the storage root and must stay on one filesystem. The root is mode `0700` and is owned by the uid of the `aicd` process. The lab service runs as root, so the lab owner is root. The import root must already exist and must not be the storage root or a parent or child of it.

The backend object id is the resource id. A caller path is not stored as that id. The marker file holds the resource id. Its device and inode, and the payload directory's device and inode, are recorded when the resource becomes `READY`. The workload mount is the payload directory only.

Publication writes the marker in staging, flushes files and directories, renames with `renameat2(RENAME_NOREPLACE)` onto the same filesystem, flushes the parent, and reads the marker back. `READY` is recorded after that read matches. A sync error, including the `fsync_error` failpoint, blocks `READY`.

A quota-backed create sets the resource project id and the byte and inode limit on the empty staging directory before import or clone writes files. The same limit is read back after publication. A storage root that inherits an XFS project id is refused, because XFS will not rename a directory with one project id into a parent that inherits a different id. A definitive create failure clears that quota and releases the reservation, but only when no staging or published files remain. Otherwise the charge stays and the operation is reconciled. `PROVISION_FAILED` still accepts no further resource event.

### Import and Git

`--import-root` and `--git-clone-timeout` are required and have no default. The lab scripts pass a directory and `60s`. That duration is experimental. It is not a platform default.

A directory import copies only from beneath `--import-root`. Every opened path uses `openat2` with `RESOLVE_BENEATH`, `RESOLVE_NO_SYMLINKS`, `RESOLVE_NO_MAGICLINKS`, and `RESOLVE_NO_XDEV`. The copy accepts regular files, directories, and symlinks. It rejects devices, FIFOs, and sockets. Symlinks are copied as links and are not followed. A name that is replaced with a symlink before it is opened is refused.

`git clone` accepts an `https` or `git` URL with no userinfo. The host must resolve only to global unicast addresses: loopback, private, link-local, unspecified, multicast, and the metadata address `169.254.169.254` are rejected, and a lookup failure is rejected. The check runs before `git` and does not cover a DNS answer that changes afterward. The clone runs as `--job-uid` and `--job-gid`, with an empty `HOME`, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, and `GIT_TERMINAL_PROMPT=0`. The command allows only the `https` and `git` protocols, passes `--no-hardlinks` and `--no-recurse-submodules`, and is limited by `--git-clone-timeout`. The storage root stays `0700`, so when the job uid is not the `aicd` uid, git runs in a private mount namespace where only the empty staging payload is bound at a path that uid can reach. That mount is not visible to the host. After the clone, `.git/objects/info/alternates` is a failure and the staging tree is discarded.

The platform does not run `git` inside a payload a workload can write. Deleting a `SOURCE_TREE` therefore always requires `--discard-local-history`. The daemon does not inspect the repository to decide whether history exists. A `DATA` deletion does not take that flag.

### Owner in M5a

While `--remap-user` is `none`, the recorded file owner is `--job-uid` and `--job-gid`, and the launcher keeps using those two flags. Ownership is set during publication. A later start does not walk the tree and change it.

### Quotas

Byte and inode quotas are M6, recorded in ADR-0014. Each storage resource receives a durable XFS project-quota id. The project total is a SQLite sum, because XFS project quotas are not a hierarchy. The reservation survives environment stop and is released only after verified purge and a verified quota removal, or after a definitive create failure that never published the resource. Git imports and clones are not charged in M5, and ADR-0014 leaves them uncharged. FR-52 is not met by M5a.

### Mount plan and admission

The plan hash is SHA-256 over the active bindings sorted by mount target. The row is committed before Docker create. After create, and before start, the broker inspects the container. Each planned mount must match source inode, destination, read-only or writable mode, and `rprivate` propagation. The container's generation label must match the runtime generation. The launcher bind at `/aic-launcher` is the only extra mount. A mismatch records `UNKNOWN` when no verified row exists, fails that runtime, removes it, and leaves the resource in place. A managed job is not launched until every planned mount is `VERIFIED_RO` or `VERIFIED_RW`. An environment with no bindings has an empty plan, and that empty plan is verified.

### Failpoints

`AIC_FAILPOINT` accepts `after_storage_intent_commit`, `after_staging_publish`, `after_mount_create_before_inspect`, `after_mount_inspect_before_commit`, `after_detach_before_release`, `after_quarantine_rename`, `mid_purge`, and `fsync_error`.

## M5b addendum

These choices are required before the user-namespace code. They do not change ADR-0007.

| Flag | Meaning | Lab script value |
| --- | --- | --- |
| `--remap-user` | `none`, or the subordinate user to read from `/etc/subuid` and `/etc/subgid` | `none` for M5a scripts. `dockremap` for M5b |
| `--project-uid-base` | First container uid to allocate. Must be at least 1 | `1` |
| `--project-gid-base` | First container gid to allocate. Must be at least 1 | `1` |
| `--project-id-count` | How many ids the platform may allocate | `65534` |

`none` does not read `/etc/subuid` and does not allocate project ids. Any other value must be present in both subordinate files. The host id for a project uid is `subuid_start + project_uid`, and the same for the gid, and that sum must fall inside the subordinate range. The lab M5b value `dockremap` is the user Docker creates for `"userns-remap": "default"`. The subordinate start and length are read from the files. They are not compiled in.

When a remap user is set, creating a project allocates the next container uid and gid from the base and count. New resources are owned by the mapped host id. The launcher `Launch` message uses the project's container uid and gid. `--job-uid` and `--job-gid` remain the identity only while the project has no allocated id.

Changing an existing resource's owner is `CHANGE_OWNER`. It is refused while any mount instance for that resource is `VERIFIED_RO`, `VERIFIED_RW`, or `UNKNOWN`. It chowns the payload once, without following symlinks, to the project's mapped host id. Start does not do that walk.

The lab provisioning file sets Docker `userns-remap` to `default` as part of M5b. Image, subuid, filesystem, and bind-mount compatibility are the M5b gate. A failed gate reopens the mechanism in ADR-0007. The passing run is `docs/qualification/m5-2026-12-03.md`.

## What this ADR does not decide

- Backup archive format, encryption, and recovery-time objectives. Those stay with M9.
- A restore that takes over an existing resource id.
- Filesystem project quotas, which ADR-0014 now records for M6. This ADR's ownership, binding, mount, and revoke rules are unchanged.
- Linked Git worktrees, Docker named volumes, and a shared writable mount.
- Rootless Docker and idmapped mounts.

## Qualification

This ADR does not replace the qualification record. The gate list is FR-66, except the clean-install restore, which is M9. The user-namespace cases are part of that record. A published resource survived one hard power cut; a cut in the middle of a copy was not the recorded run.

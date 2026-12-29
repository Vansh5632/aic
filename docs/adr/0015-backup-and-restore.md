# ADR-0015: Whole-Platform Backup and Offline Restore

- **Status:** Accepted for the M9 decisions it records. M9a is implemented. The qualification run is `docs/qualification/m9a-2026-12-24.md`. M9b is complete. The closing run is `docs/qualification/m9b-2026-12-29.md`.
- **Date:** 2026-12-24
- **Scope:** Manual whole-platform export, offline restore onto a clean installation, and the split of the M9 qualification
- **Related:** ADR-0007, ADR-0008 section 10.4, ADR-0011, ADR-0012, ADR-0013, ADR-0014, FR-63, FR-64, FR-65, FR-66, FR-109, FR-111

## How to read this record

| Kind | Meaning |
| --- | --- |
| Approved decision | Chosen in the 2026-12-24 M9 review. Implementation follows it. |
| Specification choice | Added to make an approved decision executable against the current code. A review can reject the choice without reopening the decision. |

Decisions D1 through D9 are approved. A paragraph or list that starts with "Specification choice" is the second kind.

## Context

Project storage survives environment stop, recreation, and deletion while the disk is healthy. Loss of the disk or the host loses it. ADR-0007 fixed the contract for a manual quiesced export and an offline restore. It left the format, the barrier, encryption, and recovery objectives open.

These facts about the current code shape the decisions:

- `env stop` keeps the container. Only delete and recreate remove it.
- A job submitted to a stopped environment waits as `PENDING` and sets that environment's desired state to `RUNNING`.
- A resource leaves `RECOVERY_REQUIRED` only when its identity matches again or its purge is already complete.
- `aicd` increments `installation_epoch` on every start, not only after a restore.
- The SQLite driver needs CGO, and CGO is allowed only in `aicd`.
- The quota code sets a project id on an existing tree by opening each entry without following links. That fails on a symlink.

## D1 — Export format

An export is a directory:

```text
<export-root>/<name>/
  manifest.json
  aic.db
  files/<resource-id>.jsonl
  resources/<resource-id>/payload/...
```

`aic.db` is a SQLite Online Backup API copy. `files/<resource-id>.jsonl` has one line per payload entry. `manifest.json` holds the checksum of `aic.db` and of each file list. Each file list holds the checksum of each regular file. Checksums are SHA-256.

The messages are defined in `proto/backup/v1` and written in the protobuf JSON encoding. A checksum covers the bytes on disk, not a re-encoding.

The manifest records the format version, the export id and name, the applied schema migrations, the `aicd` version and commit, the source installation epoch, the backend type, the ownership mapping, each resource's id, project, kind, state, and generation, each accepted omission, the capture times, and the file and byte counts.

A file entry records the path, type, mode, owner, size, modification time, symlink target, and content checksum. Paths and symlink targets are `bytes` fields, because a Linux file name need not be UTF-8.

`manifest.json` is written last. It is flushed and renamed into place only after verification. A directory without it is not a usable export.

Specification choices for payload entries:

- Symlinks are recorded and are not followed.
- Hard links inside one resource are recorded as links to the first path and recreated. A hard link that leaves the resource blocks the export.
- A Unix socket is listed and is not copied. A device or a FIFO blocks the export and is named in the error.
- `user.*` extended attributes are preserved. Any other extended attribute blocks the export and is named, so that it is not lost silently.
- Sparse files are restored with the same bytes. Their allocation is not preserved.

A checksum detects corruption. It does not detect tampering by someone who can rewrite the export.

## D2 — What counts as quiet

The operator stops every environment first. The export does not stop one.

After the barrier is closed, all of the following must hold. Otherwise the export is refused, the barrier is lifted, and the blocking objects are listed.

- Every environment is observed `STOPPED` or `ABSENT`.
- Every known workload and sidecar container is inspected and is not running. An inspection that fails is not a pass.
- No job is `STARTING`, `RUNNING`, or `CANCELING`. A `PENDING` job is allowed.
- No operation is `EXECUTING` or `UNCERTAIN`, except the export's own.
- No network is `ALLOCATING`, `PROVISIONING`, `DELETE_REQUESTED`, or `DELETING`. A create writes the bridge while its operation can still be `PENDING`, so the operation check alone would miss it.
- Every resource satisfies D4.

A stopped container may remain. The export only reads payloads and gives no new writer access, so the ADR-0013 detach rule for writer handoff is unchanged and is not needed here.

Containers are inspected again after the copy. A container that is running, was started since the first inspection, or cannot be inspected fails the export.

Specification choice: the export does not wait for unfinished work. It refuses, and the operator retries. No timeout is introduced.

## D3 — Maintenance barrier and crash behavior

The barrier is a durable SQLite row. Closing it and creating the export record commit in one transaction. While it is closed, every state-changing request is refused inside that request's own transaction. This covers environment, job, storage, network, and exposure changes, and workspace and project creation. Reads continue. The scheduler and the convergence loop start no new effect. Firewall containment continues, because it only restricts.

Specification choice: a trigger also rejects a new `operations` row while the barrier is closed, except for the export's own.

Export states are `CAPTURING`, `VERIFYING`, `AVAILABLE`, and `FAILED`. The last two are terminal.

| From | Event | To |
| --- | --- | --- |
| `CAPTURING` | Copy finished and containers inspected again | `VERIFYING` |
| `CAPTURING` | Any error, or a daemon restart | `FAILED` |
| `VERIFYING` | Every checksum matches and the manifest is in place | `AVAILABLE` |
| `VERIFYING` | Any error, or a restart with no manifest in place | `FAILED` |

An interrupted export is not resumed. On restart `aicd` marks it `FAILED` and lifts the barrier. The partial directory stays until the operator deletes it. A new export uses a new name. For the "interruption/resumption" case in ADR-0007 gate 8, this means the platform recovers and a fresh export succeeds.

Specification choice: a crash can fall between the manifest rename and the `AVAILABLE` commit. On restart, a manifest that is in place is verified in full. The export becomes `AVAILABLE` if it passes and `FAILED` if it does not.

Verification reads the export back and compares it. It does not prove that the bytes came from the physical medium rather than a cache.

The copied database contains a closed barrier. Restore opens it.

## D4 — Resources that are not `READY`

| State | Export behavior |
| --- | --- |
| `READY` | Payload copied and checksummed |
| `PURGED`, `PROVISION_FAILED` | Record kept, no payload |
| `PROVISIONING`, `DELETE_REQUESTED`, `QUARANTINED` | Export refused, resource named |
| `RECOVERY_REQUIRED` | Export refused, unless the operator accepts that resource id |

Acceptance is per id. There is no option that accepts every damaged resource. The manifest records each omission. After restore the resource is still `RECOVERY_REQUIRED`. It does not become an empty directory.

The check reads resource states. Leftover files in `staging` or `quarantine` do not block an export.

## D5 — What restore does

Restore has two parts.

**`aicd restore`, offline.** It opens neither Docker, systemd, nor nftables. In order, it:

1. Checks the target: no database at `--db`, no resources under `--storage-root`, no authority in `--ca-dir`, and no daemon answering on the socket.
2. Verifies the manifest, every checksum, SQLite `integrity_check` and `foreign_key_check`, and the resource inventory. The set of resources in the database must equal the payloads plus the recorded omissions. Nothing is published before this passes.
3. Publishes each payload through the ADR-0013 staging, flush, and no-replace rename steps.
4. Rewrites a private copy of the database and publishes it last, by rename.

The database rename is the completion point. If restore is interrupted before it, the operator clears the target and runs restore again.

**`aicd`, first start.** The restored database carries a durable `restore pending` mark. While it is set, nothing is admitted. `aicd` creates a new certificate authority, confirms that no labelled AIC container exists on the host, retires the old physical state, and checks quotas. It then clears the mark.

| Treatment | Records |
| --- | --- |
| Kept | Workspaces, projects, environments, resources, bindings, desired configuration, budgets, service definitions, exposures, job history, idempotency keys, and all logical ids |
| Rewritten by restore | Barrier opened, `restore pending` set, installation epoch increased, file device and inode numbers, host owner ids, desired `RUNNING` changed to `STOPPED` with a new revision |
| Kept as history, not as authority | Runtime instances, sessions, mount observations, attachments, routes, grants, runtime allocations |
| Checked on the new host | Subnets, exposure ports, pool sizes, cgroup paths, quotas |
| Not in the export | The authority key, sidecar keys, broker keys, images, container writable layers, container logs |

Desired state must be rewritten. Otherwise an environment that had a waiting job would start by itself.

Retiring old physical state uses transitions that already exist. No environment, job, or journal transition is added.

- Observed `STOPPED` moves to `ABSENT` on "runtime removal confirmed". The evidence is the ADR-0013 rule: inspection by container id returns not-found, and the label search finds nothing.
- Mount observations become `DETACHED_VERIFIED`, and runtime allocations become `RELEASED`, on that same evidence.
- A `PENDING` operation becomes `ABORTED`.
- A network becomes `RECOVERY_REQUIRED` and is provisioned again under a new generation. Drift inspection compares only the current generation. An older instance is left as recorded, because nothing releases a quarantine and a restored network would otherwise stay unusable.

A saved subnet that is outside the pool or overlaps another route leaves that network in `RECOVERY_REQUIRED`. A saved port that is outside the pool or in use leaves that exposure in `PORT_CONFLICT`. Only dependents of that object are blocked. No replacement subnet or port is chosen silently. An environment that no longer fits is reported by the existing admission classes.

Specification choices:

- The numeric XFS project ids are kept, because ADR-0014 never reuses one. Restore refuses if the target filesystem already uses one of them. Restore sets the id and limit on the empty payload directory before it writes files, so every entry inherits them. A quota-backed create uses the same order on the empty staging directory, as ADR-0013 records.
- An owner inside the source subordinate range is stored as a container id and mapped into the target range. Any other owner is stored as a host id and kept. Restore refuses if user-namespace remapping is on at one side and off at the other, or if a project id does not fit the target range.
- Owner is set before mode, because changing the owner can clear mode bits.
- Restore accepts an older schema and applies the missing migrations to the private copy. It refuses a migration it does not know and a format version it does not know.
- The restored record of the export itself becomes `AVAILABLE`, because restore has just verified its manifest.

### Waiting jobs

An export may contain `PENDING` jobs. On the first start after a restore, before admission opens, `aicd` cancels each one. No attempt exists on the clean host, and admission is closed, so prevention of launch is verified. This uses the existing `PENDING` to `CANCELED` row.

The stored reason is `CANCEL`, because the schema allows only `CANCEL` and `TIMEOUT`. The cancel operation records that the cause was this restore. Waiting admission requests become `CANCELED`. The original installation's jobs are not affected.

### What fences the old installation

The installation epoch is increased, and it is not sufficient alone. `aicd` increments it on every start, so an old host that keeps running can reach the same number. The fences are:

- The new authority. An old sidecar certificate fails TLS.
- The clean-host check. An old container is not adopted.
- The gateway and API sockets, which are local to one host.
- The epoch, which rejects grants recorded in the restored database.

If the old host is still alive, two installations can hold the same logical ids. The platform cannot detect that. The operator retires the old host.

## D6 — Commands

```text
aic backup create NAME [--accept-missing RESOURCE_ID]...
aic backup list
aic backup get ID
aicd restore --from DIR --db FILE --migrations DIR --storage-root DIR --ca-dir DIR --socket PATH --remap-user USER --project-uid-base N --project-gid-base N --project-id-count N
```

Restore is a subcommand of `aicd`, because `aic` may not link SQLite.

`--export-root` is a new `aicd` flag with no default. When it is not set, `aicd` starts and refuses exports. `NAME` is one path element and must not exist. A client cannot name a host path.

The export root must exist, be owned by the daemon user with mode `0700`, not overlap the storage root or the import root, and be on a different filesystem from the storage root. A different filesystem is not proof of a different disk. Choosing independent storage is the operator's responsibility under FR-63.

## D7 — Encryption

The first version does not encrypt. It is for a destination the operator trusts. FR-64 still requires encryption and authenticated metadata for an untrusted destination, and that use is unsupported until a later record selects a scheme.

An export contains all project files and the database. The database includes job commands and their environment variables, which can contain secrets. The operator protects the export as they protect the host.

## D8 — Recovery objectives and selective import

There is no recovery-time or recovery-point target. With manual exports, the possible loss is everything since the last `AVAILABLE` export. The qualification run records data size, file count, export duration, and restore duration. Those numbers describe that VM and are not a promise.

Selective import into a running platform is deferred. The FR-65 rule that it assigns new resource ids stays. An operator can copy files out of an export and import them through the existing `--import-root`, which creates a new resource.

## D9 — Qualification

M9 has two stages. M9 is complete when both have a passing record on a clean commit.

**M9a — backup and restore.**

| Gate | Cases |
| --- | --- |
| BR-01 — Quiet | Export is refused for a running environment, an active job, an unfinished operation, an in-progress resource, and an unavailable Docker daemon. A container started by hand during the copy fails the export. |
| BR-02 — Barrier | Every kind of state-changing request is refused while closed. A start racing the barrier is either seen by the export or refused. Reads work. |
| BR-03 — Interruption | Crash after the barrier commit, after the database copy, during a payload copy, and after the manifest rename. A full destination. Each leaves the platform open and no false `AVAILABLE`. A fresh export succeeds. |
| BR-04 — Fidelity | A dirty Git clone with uncommitted files and local-only commits, symlinks, hard links, a non-UTF-8 name, an empty directory, a socket, and `user.*` attributes. A FIFO is refused. |
| BR-05 — Damaged resource | Refused by default. Accepted by id, recorded in the manifest, and still `RECOVERY_REQUIRED` after restore. |
| BR-06 — Rejected input | A changed byte in the manifest, a list, a payload, or the database. A missing file, an extra resource, an unknown version, and a target that is not clean. Nothing is published. |
| BR-07 — Clean install | Export, move it off the VM, destroy the VM, create a new one, and restore. Checksums and Git state match. Every environment is stopped. An old sidecar certificate is rejected. An environment then starts and reads its data. |
| BR-08 — Changed host | A smaller pool, a different subordinate id range, an occupied port, and an overlapping subnet. Only the affected objects are blocked. |
| BR-09 — Waiting jobs | A restored `PENDING` job is `CANCELED`, its command did not run, and its environment did not start. |
| BR-10 — Restore crash | Crash during a payload, before the database rename, and during the first start before the mark is cleared. No admission happens early. |

**M9b — full rerun.** Every gate in ADR-0006, ADR-0007, and ADR-0008 on one pinned VM configuration and one clean commit. It adds the checks no record has accepted: the two ADR-0006 gate 5 journal windows, host reboot ordering, unplanned interface reuse, the VG-06 drift measurement, the cgroupv2 probe match, resolver confinement for `INTERNET_ENABLED`, and power loss during a copy.

A gate that fails is fixed, or the owner narrows the claim in the ADR that made it. The stronger FR-84 no-misdelivery claim stays unaccepted and is not an M9 gate.

One conflict was known. ADR-0008 section 18.6 requires drift detection within 10 seconds, and the lab reconcile period is 30 seconds. ADR-0008 section 18.7 resolves it with a separate drift inspection period.

The M9b runner lists every gate with the checks that prove it. A gate that did not run is reported as not run, and the run fails. All results come from one commit. A fix after a failure requires the full run again.

## Package ownership

| Location | Work |
| --- | --- |
| `internal/backup` (new) | Export and restore sequence, manifest, and verification |
| `internal/store` | Online Backup API call, migration `011`, barrier and export constraints |
| `internal/storage` | Reading and publishing payloads, quotas, ownership |
| `internal/broker` | Container inspection |
| `internal/admission` | Barrier and `restore pending` checks |
| `cmd/aicd`, `cmd/aic`, `internal/api` | Wiring, commands, translation |

`internal/backup` is a separate package because it changes for its own reason and spans the store and storage. It opens neither the Docker client nor its own database connection.

## Failpoints

`after_barrier_commit`, `after_backup_db_copy`, `mid_backup_payload`, `after_manifest_rename`, `mid_restore_payload`, `before_restore_db_publish`, and `after_restore_authority`.

## Alternatives rejected

| Alternative | Reason |
| --- | --- |
| One tar file | Harder to inspect and verify file by file |
| Export stops environments itself | A backup would silently stop work |
| Require that no container exists | The operator would have to delete environments to back them up |
| In-memory barrier | Lost in a crash |
| Resume a partial copy | Must prove that every copied file is still current |
| Skip damaged resources automatically | The gap might be found only during a restore |
| Export the authority key | Old sidecar certificates would still pass TLS |
| Restore through `aic` | Would link SQLite and CGO into the client |
| Restore entirely at daemon startup | The daemon would start on unverified data |

## Not decided here

- The encryption scheme for an untrusted destination.
- Recovery objectives.
- Selective import, and any restore that takes over an existing resource id.
- Scheduled, incremental, or live backups, retention, and replication.
- Authority rotation outside a restore.

## Consequences

An operator can recover the platform after losing the host, up to the last export. The cost is downtime for every environment during an export, a full copy each time, and a barrier check on every path that changes state.

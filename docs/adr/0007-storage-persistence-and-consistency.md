# ADR-0007 — Project Storage Ownership, Persistence, and Consistency

- **Status:** Accepted as V1 architectural direction; implementation and durability guarantees pending validation
- **Date:** 2026-11-24
- **Scope:** Single-host Linux V1; project storage, environment bindings, Docker runtime mounts, lifecycle, consistency, and recovery
- **Related:** ADR-0001 (Environments and Jobs), ADR-0002 (Graceful Environment Shutdown), ADR-0003 (Job Execution and Process Supervision), ADR-0005 (Protected Sidecar Supervision), ADR-0006 (Secure Job Launching and Process Control), ADR-0008 (Networking, Exposure, and Resource Management)
- **Design basis:** Phase 1.4.1–1.4.7 discussions. This ADR records chosen *contracts*, not claims that implementations or failure tests already pass.

## Context

A Project owns durable source and data. Environments are long-lived **logical** execution contexts whose actual runtime containers may stop, crash, or be replaced. Jobs inherit their environment's storage access; completing or removing an environment must not accidentally erase project data. Multiple environments may read the same resource, but parallel writers must not corrupt a shared checkout or application data through overlapping runtime generations.

The platform's control plane and trusted host execution worker/broker reconcile database state with filesystem and Docker state. The protected supervisor sidecar and workload processes do not receive unrestricted Docker or host mount authority. A filesystem write, SQLite commit, and Docker API operation cannot be combined into one atomic transaction; recovery must be explicitly designed.

## Decision summary

1. **Ownership:** Every durable `StorageResource` has one immutable owning Project. Environment access is represented only by an explicit `StorageBinding`; physical attachments are separately observed as `MountInstance` records. A `StorageBackend` translates a resource into physical storage without leaking arbitrary host paths to workloads.
2. **Kinds:** Model `SOURCE_TREE`, `GIT_WORKTREE`, and `DATA`. Implement `SOURCE_TREE` and `DATA` first; defer platform-managed linked Git worktrees.
3. **Access:** V1 permits **any number of `READ_ONLY` bindings OR exactly one `EXCLUSIVE_RW` binding**, with no mixed RO/RW. Reservations live as long as bindings do, even when their environments are stopped. `REVOKING`/uncertain bindings retain reservations.
4. **Backend:** Use a backend-independent logical API with a **host-managed-directory adapter first**, mounted through restricted Docker bind mounts. Support Docker named volumes for suitable `DATA` resources later; the long-term architecture is hybrid.
5. **Git:** Initial writable source checkouts are **standalone, self-contained Git clones** or ordinary imported source directories represented by `SOURCE_TREE`. An environment normally writes its own resource, rather than sharing a writable Git checkout. Shared Git administrative directories for future linked worktrees must stay protected and be managed by a trusted Git component.
6. **Mount security:** Only the trusted worker/broker resolves backend objects, constructs mounts, and verifies them against current bindings and runtime generations. Use protected host path ancestry, constrained resolution and identity checks; do not accept arbitrary host paths from sidecars or jobs.
7. **Fencing:** Database authorization alone does not remove existing filesystem access. Before replacing or transferring a writer, retire/fence the old runtime and prove its potentially effective access has ended; unknown state blocks the new conflicting writer.
8. **Recovery:** Commit lifecycle intent before filesystem/Docker/Git side effects. Use stable operation IDs, generation checks, identity-based observation, and safe reconciliation. Never silently substitute empty data for a missing resource.
9. **Deletion:** Environment deletion releases its bindings only after safe runtime detachment, and **never implicitly deletes** project-owned storage. Resource deletion requires an independent authorized operation and verified absence of bindings and runtime access; use quarantine before irreversible purge.
10. **Consistency and durability:** Preserve Linux filesystem semantics without promising multi-file transactions, immutable RO snapshots, arbitrary application write durability, or automatic application repair. Design a manual, quiesced whole-platform backup/export and offline verified restore; automated backup/snapshot facilities are deferred.

## Logical model and relationships

```text
Workspace
  └── Project
       ├── StorageResource [project-owned; stable ID]
       │    ├── kind: SOURCE_TREE | GIT_WORKTREE | DATA
       │    └── backend object [resolved only by trusted storage code]
       └── Environment [logical identity]
            ├── StorageBinding [resource + target + RO/EXCLUSIVE_RW]
            └── RuntimeInstance [replaceable; generation/epoch]
                 └── MountInstance [observed fulfillment of binding]
```

| Entity | Authoritative meaning | Lifetime |
| --- | --- | --- |
| `StorageResource` | Project-owned durable resource and retention identity | Independent of environments and containers |
| `StorageBinding` | Environment's accepted access configuration and reservation | Persists while environment is stopped; revoke safely |
| `MountInstance` | Observed/potential physical access for a specific runtime generation | Runtime-scoped; can be `UNKNOWN` |
| `StorageBackend` | Trusted mapping to host directory / later Docker volume | Backend-owned physical lifecycle |
| `StorageOperation` | Durable, idempotent lifecycle intent with recovery phase | Retained through completion/failure for reconciliation |
| `RuntimeInstance` | Physical realization of an Environment | Replaceable; globally unique ID and generation |

### Database and identity constraints

- Unique immutable `StorageResource.id` and owning `project_id`; never silently reassign or reuse deleted resource identity.
- Bindings' `project_id`, `environment_id`, and `resource_id` must be consistent. Enforce this with **composite foreign keys** (and matching uniqueness constraints), not only application checks.
- Reject duplicate or overlapping mount destinations and reserved destinations (`/run/platform`, launcher/control paths, critical system paths). V1 binding mode or mount-target changes require runtime quiescence/recreation, not hot remount.
- Check the complete RO/RW compatibility matrix inside a serialized short database write transaction. A unique RW index by itself does not prevent mixed RO/RW.
- Keep operation idempotency key + request fingerprint; repeating a key with different parameters must fail. Mutating operations carry expected resource/binding/runtime generations.
- `StorageBackend` identity is an opaque trusted mapping; never trust user-supplied source paths or Docker volume names as authority.
- Persist operation intents and runtime/mount access claims *before* issuing external actions. No database transaction remains open during Docker, Git, or filesystem I/O.
- Use durable tombstones or immutable identities to reject stale retries and avoid resource ID/path reuse.

## Access consistency and writer fencing

| Reserved bindings on a resource | New `READ_ONLY` | New `EXCLUSIVE_RW` |
| --- | --- | --- |
| None | Allow | Allow |
| One or more `READ_ONLY` | Allow | Reject |
| One `EXCLUSIVE_RW` | Reject | Reject |
| Any unresolved/revoking conflict | Reject if incompatible | Reject if incompatible |

- Binding reservations persist during environment stop. Removing a binding first transitions to `REVOKING`; its reservation is released only after all affected runtime/mount operations are resolved and physical access is verified gone.
- An `EXCLUSIVE_RW` binding is exclusive **among environments**, not among processes inside one environment: terminals, services, and managed jobs can still race on files. Only one *managed job* may run concurrently per environment according to ADR-0001; unmanaged processes are not automatically serialized.
- A resource cannot have two **potentially effective writable runtime generations**, even if they belong to the same environment/binding. Old `UNKNOWN` generations count as potential writers until physically fenced.
- Do not assume that stopping a job leader, receiving a Docker stop acknowledgment, unlinking a path, or lazy-unmounting alone proves all file descriptors or restartable runtime access are gone. Retire the workload runtime and prevent stale restarts before releasing a conflicting writer reservation.
- An ordinary `READ_ONLY` binding is a **live read-only mount**, not a snapshot or stable point-in-time read. Platform-managed payload mutations must honor resource reservations; privileged out-of-band host changes remain outside the V1 contract.
- Linux advisory file locks/Git lockfiles supplement cooperative applications but do not replace durable reservations and physical mount enforcement.

## Backend, Git, and mount security

**Initial host-directory layout (illustrative, not a client-visible API):**

```text
/var/lib/platform/
  resources/<resource-id>/
    identity.marker     # platform-protected; not workload-writable
    payload/            # only declared access is mounted
  staging/<operation-id>/
  quarantine/<deletion-operation-id>/
  operational/          # never mounted as project data
```

- Protect root/resource-wrapper directory ancestry from workload modification. Imported source is copied safely into platform-owned storage rather than mounting arbitrary external host paths. Refuse symlink/path traversal, unexpected nested mounts, and cross-resource hardlink aliasing that would undermine independent mutable resource identities.
- Validate host paths with descriptor-relative constrained resolution (for example Linux `openat2`) and expected backend-object identity. Docker mount APIs resolve paths separately, so descriptor validation **does not eliminate TOCTOU** by itself; the protected ancestry and observation checks are essential. A privileged hostile host actor is outside the V1 threat boundary.
- Create explicit bind mounts with missing-source creation disabled; `READ_ONLY` must be physically RO, `EXCLUSIVE_RW` must be physically RW *and* logically reserved. Use private propagation and disallow unsupported nested mounts and unverified recursive read-only behavior.
- Default to a **rootful Docker daemon using `userns-remap`** and non-root job identities with a tracked project UID/GID assignment. Establish ownership at provisioning/import, not by recursively `chown`ing live resources at every start. Image, subuid/subgid, filesystem, and bind-mount compatibility are validation gates. Rootless Docker and idmapped mounts are deferred profiles/optimizations.
- Deny privileged containers, direct Docker socket access, unrestricted mount/cgroup capabilities, host namespace sharing, and unintended project storage access by the protected sidecar.
- Read-only and writable modes are verified after runtime creation; no user job admission until expected mount identities, destinations, modes, security profile, and runtime generation are validated. An unauthorized mount causes failure/quarantine.
- For Git-backed `SOURCE_TREE`, use self-contained clones (avoid persistent shared-object alternates), retaining the local `.git`, index, stash, uncommitted files, and local-only history. Do not infer remote push or clean Git status means all unique source data is recoverable. `GIT_WORKTREE` later requires protected shared Git metadata and coordinated Git-aware deletion/branch claims.

## Lifecycle and recovery protocol

The database (SQLite initially) is authoritative for **desired** ownership/reservations/intent, not for unverified physical state. A reconciler examines Docker, Git, and filesystem evidence to establish observed state.

### Provision resource

1. In one transaction, allocate `resource_id`, immutable backend identity, and `StorageOperation` intent (`ALLOCATING`/`PROVISIONING`).
2. Create an operation-specific private staging object. Initialize payload, permissions, protected identity, and source import/clone as appropriate.
3. Flush required files and directory entries. Publish with a same-filesystem **no-replace atomic rename**, synchronize directory updates, and re-verify identity.
4. Mark resource `READY` only after successful checks. On crash or uncertain fsync/rename outcome, inspect exact staging/final objects; do not silently adopt an unrelated directory.

### Create/remove a binding

- Create: in one transaction validate same-project ownership, resource readiness, absence of deletion, access compatibility, target-path conflicts, and expected generations; insert binding and durable reservation.
- Remove: transition `ACTIVE -> REVOKING` and increment binding generation first; block new attachments. Fence/retire every affected runtime and reconcile in-flight mount operations. Transition to `REMOVED` and release the reservation in one transaction only after `DETACHED_VERIFIED`.
- Stopped environments retain active bindings and reservations. A stopped container that could restart with an old writable mount is **not** adequate evidence for transferring ownership.

### Create/retire a runtime mount

1. Commit generation-bound runtime/mount intent before Docker create.
2. Trusted broker resolves physical identities and composes a deterministic mount-plan/specification hash from current bindings.
3. Create a deterministically identifiable/labelled container; on lost acknowledgment, rediscover and inspect before retrying.
4. Inspect actual mounts, effective access modes, source identities, and current generations; only then admit jobs to the restricted launcher.
5. On stop/recreate/handoff, close admission, stop all workload processes (including interactive/unmanaged ones), retire old runtime, verify no effective or restartable access, then record `DETACHED_VERIFIED`.
6. If Docker is unreachable or an access claim is `UNKNOWN`, retain the reservation and block conflicting new mounts or deletion. A heartbeat timeout is **not** physical fencing.

### Delete resource

1. Independently authorize and commit `DELETE_REQUESTED`; reject new bindings immediately.
2. Require zero active/revoking bindings, unresolved mount claims, conflicting operations, and potentially effective runtime access. Never automatically delete storage as a consequence of environment deletion.
3. Reopen and verify the *exact* protected backend object. Quarantine by an identity-checked same-filesystem rename and durable directory update; verify quarantine.
4. After the explicit irreversible purge boundary, remove only the verified quarantined object using safe traversal. Resume partial purge after crashes without following untrusted symlinks or crossing unexpected mounts.
5. Mark deleted and retain a tombstone; absence of original path is not sufficient proof of completion. Protect dirty/unpushed Git checkout data unless explicitly authorized to discard.

### General recovery behavior

- Reconcile incomplete operations on worker startup, Docker recovery, and before dangerous state transitions.
- An uncertain API outcome means **inspect, compare identity and expected generation, then resume or block**; never blindly retry external creation/deletion or silently recreate empty resources.
- For conflicting observations, identity mismatch, unverifiable old writer, or insufficient evidence: fail closed with an explicit blocked/recovery-required outcome and diagnostic evidence.
- A database transaction cannot atomically commit Docker + filesystem + Git actions; durable intent and reconciliation make disagreements **detectable/recoverable**, not impossible.

## Durability, consistency, backup and restore

### What V1 promises

- Project-owned storage survives normal environment stop, deletion, and runtime recreation while the underlying healthy persistent storage exists.
- Platform metadata and operations use SQLite WAL with `synchronous=FULL` and per-connection foreign-key enforcement, subject to filesystem/hardware honoring sync operations.
- Resource publication and quarantine use a defined file/directory synchronization protocol; `rename()` atomicity is not power-loss durability, and sync errors prevent claims of durable completion.
- Filesystem contents follow normal Linux/backend semantics. Process crashes and forced cancellation may leave partial application writes. There are **no general filesystem transactions, automatic rollback, application-consistent snapshots, or automatic app-data repair**.
- Disk corruption/destruction is not recoverable without a surviving independent verified backup.

### Manual backup/export target

- Design a **manual quiesced whole-platform export**, not live online snapshots or mandatory automatic scheduled backups in the first vertical slice.
- Commit an admission/mutation maintenance barrier, stop/fence writers and coordinate trusted host Git/storage mutations, reconcile conflicting operations, then capture SQLite through its **Online Backup API** and copy quiesced durable resource payloads.
- Include complete standalone Git clone state; record format/schema versions, resource IDs/generations, backend type, file metadata, permissions/ownership mapping, checksums, and verified completion in a manifest.
- Only publish an export marked `AVAILABLE` after successful capture and verification. A same-disk copy is not protection against disk loss; independent protected storage is recommended. Encryption and authenticated metadata are required when destinations are not trusted.
- Application-consistent backup still requires appropriate application cooperation. Automated retention, replication, incremental backups, and snapshots are deferred.

### Offline restore target

- Restore only into a clean or fully fenced installation. Verify archive, manifest, SQLite integrity and foreign keys, resource inventory, Git/data payloads, and storage identity before publication.
- For a whole-platform restore, preserve project/resource/binding logical IDs; re-resolve physical paths and ownership mapping, and introduce a **new recovery/installation epoch**. Retire old runtime instances, reject stale worker/sidecar credentials, and keep environments stopped until explicit new runtime admission.
- A selective import into an existing platform gets *new* logical resource IDs unless a separate replacement protocol is designed. Never silently overwrite live data.
- Backup creation without a successful clean-install restore test does not constitute demonstrated recoverability.

## Formal V1 safety invariants

| ID | Invariant |
| --- | --- |
| ST-01 | Every durable resource belongs to exactly one project; bindings are same-project. |
| ST-02 | A resource has any number of reserved RO bindings **or** at most one reserved RW binding, never both. |
| ST-03 | Revoking/unknown bindings retain reservations until verified detachment. |
| ST-04 | An exclusive RW resource has at most one potentially effective writer runtime generation. Unknown writers count as potential. |
| ST-05 | No runtime mount without an authorized current binding and generation-bound mount intent. |
| ST-06 | Environment stop/recreate/delete never implicitly deletes a `StorageResource`. |
| ST-07 | Physical deletion requires explicit authorization, verified identity, and no bindings/potential access/in-flight conflicting operations. |
| ST-08 | Missing or identity-mismatched durable data is never silently replaced. |
| ST-09 | Mutating external effects are preceded by a committed operation intent; ambiguous effects are reconciled. |
| ST-10 | Platform-managed writes to a resource respect the same reservation policy as workloads. |
| ST-11 | A backup is not advertised as available until verified and published. |
| ST-12 | Restore must fence stale runtime/worker epochs and cannot silently overwrite active data. |

## Alternatives considered

| Alternative | Decision / reason |
| --- | --- |
| Environment-owned persistent directories | Rejected: deletion/recreation conflates compute and data lifetime. |
| Raw host paths in environment configuration | Rejected: unsafe path authority and cross-project exposure. |
| Docker volumes for every resource | Not initial implementation: inconvenient host-side source/Git management; optional adapter for `DATA`. |
| Host directories only forever | Rejected as architectural limitation: retain backend abstraction for additional storage adapters. |
| Docker volume + host-directory hybrid immediately | Deferred implementation complexity: host-directory adapter first. |
| Shared RW mounts across environments | Deferred: no platform-level distributed filesystem consistency contract in V1. |
| Linked Git worktrees as initial editable checkout | Deferred: protected shared Git metadata and Git-aware coordination required. |
| Runtime-only/expiring leases for storage | Rejected V1: loss of heartbeat is not proof a writer stopped. |
| Advisory locks as primary enforcement | Rejected: not durable authorization and can be ignored by writers. |
| Automatic snapshots/live backups | Deferred: high coordination/backend/application consistency complexity. |

## Consequences and limitations

**Benefits:** durable project identity independent of replaceable runtime, explicit least-privilege mount plans, clear exclusive-writer handoff, conservative deletion, and recoverable external lifecycle steps.

**Costs:** resource/binding/mount/operation records, conservative blocked states, possible downtime for writer handoff and backup, UID/GID and Docker feature compatibility work, Git clone duplication, and recovery testing across DB/filesystem/Docker boundaries.

**Threat model:** Single-host owner-controlled workloads with potentially unsafe dependencies; no claim of strong hostile multi-tenant filesystem isolation against privileged host administrators or kernel/container breakouts. No claim of exactly-once arbitrary application writes or automatic recovery from broken physical media.

## Implementation validation gates (not yet passed)

1. **Ownership/races:** same-project FK constraints; concurrent RO/RW requests; revoked binding vs runtime-create race.
2. **Path/mount security:** symlink/TOCTOU tests, cross-resource hardlink aliasing, missing-source refusal, protected target checks, nested mount/propagation/RO behavior on supported Docker and kernel versions.
3. **Identity and permissions:** selected `userns-remap` profile, non-root UIDs, imported file ownership, launcher control-path and secret isolation.
4. **Writer fencing:** old runtime processes/open descriptors/restartability vs new runtime generation; unknown Docker daemon state must block handoff.
5. **Lifecycle crashes:** failpoints before/after every SQLite commit, staging publication, Docker create/inspect, detach, quarantine, and partial purge; no wrong-object cleanup or duplicate mount authorization.
6. **Git/source:** standalone clone independence, uncommitted/local history preservation, no unexpected shared object alternates, safe deletion with dirty source.
7. **Durability:** `fsync`/directory sync failure, ENOSPC/EIO, VM crash near commit/rename boundaries, verified post-crash reconciliation; do not conflate worker crash and power loss.
8. **Backup/restore:** maintenance barrier quiescence, verified manifest and SQLite copy, interruption/resumption, independent backup destination, clean-install restore, stale epoch fencing, ownership translation, and end-to-end environment startup.

The selection of `userns-remap`, recursive-mount behavior, filesystem sync procedures, backup format, and operational RTO/RPO are subject to supported-kernel/runtime experiments. If a critical gate fails, reopen this ADR for the affected mechanism rather than weakening its ownership and safety invariants silently.

## Later record

ADR-0008 leaves this storage contract in force. ADR-0014 records XFS project quotas and the storage reservation for M6. Those quotas do not authorize a shared writable mount, do not replace writer fencing, and do not turn an I/O rate limit into a durability or capacity guarantee. Writable layers, images, container logs, temporary files, and metadata on a shared filesystem stay outside that quota claim. Whole-platform restore additionally fences gateway and network authority and requalifies host capacity, subnets, ports, quotas, and cgroup paths before new admission. Environments stay stopped. Missing durable data is not replaced with an empty resource. No storage invariant in this ADR is superseded.

ADR-0015 records the export format, the maintenance barrier, and the restore sequence for the backup and restore targets above. It adds no storage state and supersedes no storage invariant. Selective import is deferred. The gate 8 backup and restore checks are recorded in `docs/qualification/m9a-2026-12-24.md`. The M9b rerun of every gate passed and is recorded in `docs/qualification/m9b-2026-12-29.md`.

Wording note for review: the mount-security sentence that an unauthorized mount causes failure or quarantine means the runtime failure already stated in the architecture and in FR-46. It is not the deletion quarantine defined later in this ADR. An unauthorized mount leaves the `StorageResource` in place. That reading is a clarification, not an approved rewrite of the sentence.

## References

- Docker bind mounts: https://docs.docker.com/engine/storage/bind-mounts/
- Docker volumes: https://docs.docker.com/engine/storage/volumes/
- Docker user namespace remapping: https://docs.docker.com/engine/security/userns-remap/
- Git linked worktrees: https://git-scm.com/docs/git-worktree
- Git clone and object-sharing caveats: https://git-scm.com/docs/git-clone
- SQLite WAL and synchronous settings: https://www.sqlite.org/pragma.html
- SQLite Online Backup API: https://www.sqlite.org/backup.html
- Linux fsync(2): https://man7.org/linux/man-pages/man2/fsync.2.html
- Linux rename(2)/renameat2(2): https://man7.org/linux/man-pages/man2/rename.2.html
- Linux openat2(2): https://man7.org/linux/man-pages/man2/openat2.2.html

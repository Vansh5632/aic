# Requirements

## Status

Draft. Phase 1.1 entity and lifecycle requirements remain in force. Phase 1.3 adds architectural requirements for supervision boundaries, reverse gRPC registration, broker-mediated privileged operations, and failure handling. Phase 1.4 adds storage ownership, binding reservations, mount verification, recovery, and backup limits. Phase 1.5 adds network ownership, service exposure, firewall enforcement, resource budgets, and single-host admission. FR-01 through FR-32 keep their existing IDs. ADR-0011 refines FR-13, FR-15, FR-22, FR-26, FR-27, and FR-29, and it records the journal lifecycle, idempotency scope, `LOST` evidence rule, database constraints, and default-deny policy. Those FR IDs keep their subjects. FR-33 through FR-66 keep their existing IDs and meaning. FR-67 through FR-111 restate ADR-0008. They do not report its validation gates as passed.

The recorded environment and job transitions, job admission, crash recovery, operation journal, idempotency scope, and database constraints are [ADR-0011](docs/adr/0011-lifecycle-journal-and-crash-recovery.md). The executable contract in that ADR is the implementation contract. An unlisted transition is rejected. The three termination durations are daemon configuration recorded in ADR-0002. The lab values are experimental and are not platform defaults. Other deadlines, including the ADR-0008 drain deadline, stay unspecified. Execution-journal durability is selected as SQLite WAL with `synchronous=FULL` and is not a passed crash test. The launcher message schema is proposed in ADR-0010. The restricted launcher in ADR-0006 is the accepted launch direction, and its verification gates have not been run. Requirements stay technology-neutral except where an architectural decision selects a technology: separate containers, authenticated reverse gRPC from the supervisor to its worker, Docker as the V1 runtime direction, host-managed directories with bind mounts, SQLite WAL with `synchronous=FULL` for lifecycle metadata, Docker user-defined bridges, Docker embedded DNS, a host TCP gateway, a platform Netfilter guard, and cgroups v2 with systemd parent slices. Docker compatibility, `userns-remap`, firewall coexistence, cgroup hierarchy, and the durability tests are pending. Selecting them here does not report those tests as passed. ADR-0008 is proposed for acceptance as V1 direction. Numerical defaults in that record are experimental hypotheses.

## Functional requirements

### Workspaces and projects

- **FR-01:** A user can create and organize workspaces and projects.
- **FR-02:** A project can own multiple execution environments.
- **FR-03:** Project-owned durable data is managed separately from runtime instances.

### Environments

- **FR-04:** A developer can create, inspect, start, stop, recreate, and delete an environment independently of other environments. Within a project, the environment name is unique among environments whose deletion is not yet verified. Verified deletion is desired `DELETED` and observed `ABSENT`. The environment ID is immutable and is the identity used for operations and recovery. Recreation keeps that ID and allocates a new runtime generation. A name may be used again only after verified deletion, and the new environment receives a new ID. The migration that adds the uniqueness constraint checks existing rows first and fails without renaming or deleting a row if two unfinalized environments in one project share a name.
- **FR-05:** An environment is a reusable execution context; it can host interactive terminals and long-lived processes.
- **FR-06:** An environment has an identity separate from its current runtime grouping and from the container identities of its supervisor sidecar and workload container.
- **FR-07:** Recreating or deleting an environment does not implicitly delete project-owned durable data.
- **FR-08:** The platform exposes environment state and basic logs/status. Job log access in M3 is the live launcher read in ADR-0010. Retention after the launcher is gone, and reads from a stopped container, are not part of that access.

### Jobs

- **FR-09:** A job is a first-class record belonging to exactly one environment.
- **FR-10:** A job represents one tracked, bounded execution (for example a build, test, or script) inside that environment.
- **FR-11:** Job records include status, execution timestamps, exit result, and logs. While the launcher for that attempt can answer, the log is the attempt-specific offset read in ADR-0010. `log_max_bytes` is required. Output past that limit is discarded and does not block or terminate the job. Long-term retention, and retrieval after the container has stopped, are outside M3.
- **FR-12:** The platform supports job submission, inspection, log access, and cancellation. Log access is a bounded read at a caller-supplied offset. Each reader supplies its own offset. The reply reports completion and truncation. `aic job logs -f` repeats that read. It is not a second log stream.
- **FR-13:** In V1, an environment has one managed-job slot. A job in `PENDING`, `STARTING`, `RUNNING`, or `CANCELING` occupies that slot, including while recovery of that job is unresolved. SQLite enforces the slot with the partial unique index in ADR-0011. The slot is released only when a terminal outcome is committed. A second managed job is rejected. There is no job queue. Interactive shell processes are distinct and are not fully managed as jobs.
- **FR-14:** Jobs inherit the parent environment's execution context, mounts, network, and resource envelope; they do not own separate runtimes in V1. FR-104 states that this inheritance is the budget and network binding already admitted for that runtime, not a second allocation.
- **FR-15:** A job submission is accepted for an idle environment whose desired state is `RUNNING`, and for a stopped environment. A stopped environment accepts the submission only by atomically reserving the managed-job slot and setting desired state to `RUNNING`. The job remains `PENDING` until runtime readiness is confirmed. The environment remains running after the job reaches a terminal outcome. Submission is rejected while the environment is stopping or deleting, while the observed runtime is `UNKNOWN`, and while the managed-job slot is occupied. A definitive failure to start that environment records the pending job as `FAILED`. Capacity admission for the start remains FR-104. A submission is also accepted when desired state is `RUNNING` and observed state is `STOPPED`, `CREATING`, or `STARTING`, and the job stays `PENDING` until readiness is confirmed. A submission is rejected when observed state is `ERROR`.

### Resource controls and persistence

- **FR-16:** Explicitly durable project files survive normal environment stop and runtime recreation.
- **FR-17:** Environments have configurable CPU/memory resource limits and controlled filesystem access on supported hosts. Workload limits and supervisor limits are independent; see FR-30. Phase 1.5 states admission and enforcement of those limits in FR-93 through FR-96 and FR-100 through FR-104. Those requirements do not replace this one and do not introduce per-job cgroups.
- **FR-18:** The system must not claim preservation of live process memory or undeclared container writable-layer data when a runtime is replaced.

### Supervision boundaries

- **FR-19:** Each environment has two coordinated runtime components: a protected supervisor sidecar and a separate workload container. Start, stop, and recreate coordinate both.
- **FR-20:** The supervisor initiates an authenticated, encrypted, long-lived reverse gRPC connection to its assigned execution worker. The worker hosts the endpoint. V1 does not require an inbound management endpoint on the supervisor. FR-75 and FR-76 place that connection on the platform control network.
- **FR-21:** Registration presents environment identity, runtime-instance identity, runtime generation, supervisor-instance identity, and protocol version. These values are not credentials. The worker authenticates a provisioned per-runtime identity and checks the claimed runtime generation against trusted metadata. Registration grants no authority over the host, the runtime administrative socket, other projects, or other environments.
- **FR-22:** Each runtime instance has at most one authoritative control session. The daemon allocates and persists a session identity and a monotonic session epoch. A valid new session supersedes the previous epoch. Reconnection does not replace the runtime. Commands and live reports from a stale session, a wrong runtime generation, or a wrong attempt ID must not change authoritative job or environment state. Authoritative reconciliation may commit a terminal outcome from verified historical execution evidence. That path is not a live report from the stale session. M2 persists and validates this contract. M4 implements the reverse gRPC session and physical fencing.
- **FR-23:** Supervisor credentials and supervisor control state are available only to that environment's sidecar. The workload must not receive them through mounts, environment variables, process inspection, logs, or any other platform-granted path. Platform-granted mounts and credentials for a workload are limited to that environment's authorized project resources.
- **FR-24:** Only the trusted execution worker/broker performs privileged runtime operations, including creating, starting, stopping, inspecting, and removing the environment's containers. For each operation the broker checks environment, runtime, generation, attempt when applicable, and operation scope. Sidecar authentication does not satisfy that check. Neither the sidecar nor the workload receives unrestricted access to the container runtime's administrative socket. The broker's job-launch protocol is outside this requirement. FR-73 gives that same broker the only authority to create, attach, detach, or remove managed physical networks.

### Job execution tracking and cancellation

- **FR-25:** Each execution attempt has a stable attempt identity bound to the job, the environment, and the runtime generation. Handling the same attempt again must not knowingly start a second process for that attempt. When the platform cannot tell whether an attempt ran, it must leave the command unrepeated and reconcile from evidence.
- **FR-26:** Job status, timestamps, exit evidence, and logs come from observation. Cancellation and timeout share one termination mechanism and store the reason separately. The first committed termination intent wins; a later request does not change that reason. A repeated cancellation reuses the existing operation. `CANCELED` requires verified cancellation-induced termination or verified prevention of launch. `TIMED_OUT` requires verified timeout-induced termination or verified timeout-induced prevention of execution. Timeout expiration alone does not establish `TIMED_OUT`. A launch timeout from `STARTING`, or an execution timeout from `RUNNING`, moves the job to `CANCELING`. A preparation timeout from `PENDING` records `TIMED_OUT` only when execution prevention is also verified. A cancellation or preparation timeout whose prevention is not yet verified moves `PENDING` to `CANCELING` and fences launch authorization. A definitive launch failure discovered while `CANCELING` records `FAILED`. A process-start observation while `CANCELING` is recorded and leaves the job in `CANCELING`. Withdrawal of a journal operation in `EXECUTING` is rejected. A delivered signal, an exit code alone, or an infrastructure failure does not establish that the command itself failed or was canceled. A natural completion supported by evidence is `SUCCEEDED` or `FAILED` even when a termination request is already recorded. Terminal outcomes are committed once and are not replaced by stale reports. An unlisted job event is rejected and leaves state unchanged. An ambiguous launch leaves state unchanged and is reconciled, not relaunched. Acceptance of a start, confirmation that a process exists, and observation of process exit are separate observations. The agreed transition rows are ADR-0011. The three termination durations are the daemon configuration in ADR-0002. A deadline expiring, or a signal being delivered, does not by itself satisfy a cause row. The active job keeps the slot until a terminal outcome is committed. Environment admission stays closed when the termination is part of shutdown, as FR-27 requires.
- **FR-27:** Environment shutdown closes new managed-job admission, requests graceful cancellation of the active managed job, and stops the workload container and the sidecar only after termination has been observed or the cancellation has been escalated to a forced stop. The durations in force, and the deadlines computed from them, are persisted with the termination intent and resumed after a daemon restart. Admission stays closed while that termination is unverified. A deadline expiring does not reopen it and does not record the terminal outcome. A stop or delete does not overwrite the job's observed outcome. Deletion of an environment identity is irreversible. The logical record keeps a tombstone and its operation history. Shutdown and deletion leave project-owned durable storage in place. The latest committed authorized desired state wins, except that a later start or stop is rejected once desired state is `DELETED`. ADR-0011 records that priority. FR-83 adds exposure draining and endpoint fencing around this procedure. It does not replace the cancellation-before-stop order and does not accept a drain duration.

### Failure recovery

- **FR-28:** Sidecar failure and workload failure are independent. Sidecar exit does not by itself stop the workload container. The worker detects the failed component, inspects whatever runtime remains, and reconciles or terminates it from observation. The platform exposes supervisor connectivity and workload runtime state separately. A healthy sidecar connection is not evidence that the workload is healthy.
- **FR-29:** A worker or control-plane disconnect does not by itself end a managed job that is still running, and it does not authorize a new execution attempt. Connection loss is reported as loss of visibility. Job failure and environment stop require their own observations. `LOST` means the original execution outcome is irrecoverable. It is committed only when the execution is confirmed absent or its runtime is definitively retired, delayed execution of that attempt is prevented, no trustworthy terminal outcome can be recovered, and every applicable evidence source has been inspected or established as irrecoverable. A temporarily unavailable source is not exhausted. A recovery deadline, a missing heartbeat, a daemon restart, or a host reboot does not by itself record `LOST`. If the process is absent and an evidence source is unavailable, reconciliation continues. The managed-job slot stays reserved until a terminal outcome is committed. A `LOST` job is not rerun. Another execution is a new submission and a new attempt identity. Reconciliation status is not a job state. While the supervisor is disconnected it admits no new externally controlled jobs. Desired environment state survives control-plane restart, and an incomplete stop is resumed from that record.

### Container limits and persistence

- **FR-30:** On supported hosts the workload container has configurable CPU, memory, and process limits enforced by the container runtime. M3 requires all three limits to be explicit, stores them as desired configuration on the environment, and stores an immutable snapshot on the runtime generation together with the requested image reference and the resolved image ID. The image must already be present locally. The platform does not pull it. The requested image reference and the three limits are part of the operation fingerprint. The resolved image ID is an observation on the snapshot, not a caller-supplied fingerprint field. A configuration change is applied by recreation, which keeps the environment ID and allocates a new generation. Starting or stopping the current generation keeps that generation and that snapshot. Until M6 these limits are plain Docker limits. The workload runs unprivileged by default, without the host network namespace or the host PID namespace. Supervisor resource consumption is bounded separately. V1 does not define these limits as per-job cgroups. FR-94 and FR-95 add the hybrid parent-slice hierarchy and the rule that a missing mandatory controller blocks admission. They do not change this requirement into per-job cgroups.
- **FR-31:** Replacing the sidecar, the workload container, or both leaves project-owned durable storage in place. Live process memory and undeclared container writable-layer data are outside that guarantee.
- **FR-32:** The sidecar, workload, and broker boundaries are required controls for owner-operated workloads. They do not constitute a sandbox for deliberately hostile code, and V1 does not claim multi-tenant or kernel-level isolation.

### Storage ownership and reference integrity

Labels mark the class of each requirement. **V1 invariant** means the platform must enforce it. **V1 direction** means the mechanism is selected and still awaits the validation gates. **Deferred** means it is outside the first implementation. A requirement that names a pending mechanism must not be read as a test that has already passed.

- **FR-33 (V1 invariant):** Every durable `StorageResource` belongs to exactly one project. The owning project is immutable. A deleted resource identity is not reassigned or reused.
- **FR-34 (V1 invariant):** A `StorageBinding` is stored only when its project, its environment's project, and its resource's project are the same. The metadata store enforces that relationship with composite foreign keys and matching uniqueness constraints. Application checks alone do not satisfy this requirement.

### Bindings and access mode

- **FR-35 (V1 invariant):** An environment can use project storage only through an explicit `StorageBinding` that names one resource, one mount target, and either `READ_ONLY` or `EXCLUSIVE_RW`. Jobs inherit that environment's bindings. A job does not own a resource or a runtime.
- **FR-36 (V1 invariant):** The reserved bindings on one resource are any number of `READ_ONLY` bindings or exactly one `EXCLUSIVE_RW` binding. Mixed read-only and writable reservations are rejected. A second `EXCLUSIVE_RW` reservation is rejected. The full compatibility check runs inside one serialized database transaction. A unique writable index by itself is not sufficient.
- **FR-37 (V1 invariant):** Changing a binding's access mode or mount target requires the affected runtime to be quiescent or recreated before the new mount is used. V1 does not require hot remount.
- **FR-38 (model now; linked worktrees deferred):** The resource model includes `SOURCE_TREE`, `GIT_WORKTREE`, and `DATA`. V1 implements `SOURCE_TREE` and `DATA`. Platform-managed linked Git worktrees are not part of the first implementation.

### Reservations and revocation

- **FR-39 (V1 invariant):** A binding reservation remains while the binding exists, including while its environment is stopped. Stopping or recreating the environment does not release it.
- **FR-40 (V1 invariant):** Removing a binding first records `REVOKING` and retains the reservation. The reservation is released only in the transaction that records `REMOVED` after every affected runtime and mount operation is resolved and physical access is `DETACHED_VERIFIED`. An unresolved or revoking binding continues to block an incompatible new binding.
- **FR-41 (V1 invariant):** Updating or deleting the reservation in the database does not, by itself, revoke filesystem access already held by a runtime. A test that drops the reservation while a runtime can still read or write the mount fails this requirement.

### Provisioning, mounts, and observed state

- **FR-42 (V1 direction):** The first `StorageBackend` is a host-managed directory mounted with a restricted Docker bind mount. Backend identity is an opaque trusted mapping. A caller-supplied host path or Docker volume name is not accepted as that identity. A Docker named-volume adapter for suitable `DATA` resources is deferred.
- **FR-43 (V1 direction):** An initial writable source checkout is an independent standalone Git clone, or an imported directory, stored as `SOURCE_TREE`. The platform preserves that clone's local `.git`, index, stash, uncommitted files, and local-only history. A clean working tree or a successful push is not accepted as proof that unique source data can be recovered. Persistent shared-object alternates are not used.
- **FR-44 (V1 invariant):** Imported source is copied into platform-owned storage. The workload mount exposes the declared payload only. A request to mount an arbitrary external host path is rejected.
- **FR-45 (V1 invariant):** The platform records a `MountInstance` for the observed attachment of one runtime generation. Desired bindings are not treated as proof that the mount exists or has the expected mode. The observation may be `UNKNOWN`.
- **FR-46 (V1 invariant):** The broker admits no managed job until it has inspected the created runtime and matched mount source identity, destination, physical mode, security profile, and runtime generation to the committed mount intent. An unauthorized mount fails that runtime and is not admitted. The `StorageResource` remains in place.

### Writer fencing

- **FR-47 (V1 invariant):** An `EXCLUSIVE_RW` resource has at most one potentially effective writable runtime generation. A generation whose access is `UNKNOWN` counts as a potential writer. The broker blocks a new conflicting writer until the previous runtime is retired and both its effective access and its ability to restart with the old mount have been shown to have ended.
- **FR-48 (V1 invariant):** The following observations do not satisfy FR-47: the managed-job leader has exited, Docker has acknowledged a stop, a path was unlinked, a mount was lazily unmounted, or a heartbeat timed out. A stopped container that can restart with the previous writable mount remains a potential writer.
- **FR-49 (V1 invariant):** Exclusive access is among environments and runtime generations. It does not prevent terminals, services, and the one managed job inside a single environment from racing on files. V1 does not serialize those unmanaged processes.

### Host filesystem isolation and identity

- **FR-50 (V1 invariant):** Only the trusted execution broker resolves a backend object to a physical location, composes the mount plan, and creates the mount. The protected sidecar, the restricted launcher, and the workload receive neither the Docker administrative socket nor authority to mount arbitrary host paths.
- **FR-51 (V1 invariant):** Workload-visible mounts do not include protected storage ancestry, the platform identity marker, staging, quarantine, or operational directories. Duplicate or overlapping mount destinations are rejected, including reserved destinations such as `/run/platform`, launcher control paths, and critical system paths. The platform refuses symlink traversal, unexpected nested mounts, and cross-resource hardlink aliasing that would merge distinct mutable resources.
- **FR-52 (V1 direction, pending validation):** The proposed deployment baseline is a rootful Docker daemon using `userns-remap`, non-root job identities, and a tracked project UID/GID chosen at provisioning or import. The platform does not recursively change ownership of a live resource on every start. This requirement is unmet until image, subuid/subgid, filesystem, and bind-mount compatibility have been tested on a supported host. Rootless Docker and idmapped mounts are deferred. Documentation must not report this baseline as a verified isolation boundary before those tests pass.
- **FR-53 (V1 direction, pending validation):** A `READ_ONLY` binding is mounted physically read-only. An `EXCLUSIVE_RW` mount is physically writable, and it is created only for a binding that currently holds the logical reservation. Removing that reservation in the database does not by itself change the mount; FR-41 still applies. Bind mounts use private propagation and are created with missing-source creation disabled. Descriptor-relative path checks, such as `openat2`, plus backend identity checks, are required and do not by themselves remove the time-of-check/time-of-use gap before Docker resolves the path. Protected ancestry and the post-create inspection in FR-46 remain required. Recursive read-only behavior is pending validation on the supported kernel and Docker versions.

### Crash recovery and idempotency

- **FR-54 (V1 invariant):** Before a filesystem, Docker, or Git side effect, the platform commits a `StorageOperation` with a stable operation ID, an idempotency key, and a request fingerprint. Repeating that key with different parameters fails. Mutating operations check the expected resource, binding, and runtime generations. No database transaction remains open across that external I/O.
- **FR-55 (V1 invariant):** After an ambiguous or lost Docker or filesystem result, reconciliation inspects the recorded identity and expected generation, then resumes or blocks. It does not blindly repeat creation or deletion. Missing data or data whose identity does not match is not replaced with an empty resource. An identity mismatch, an unverifiable previous writer, or insufficient evidence produces a recovery-required outcome that blocks the conflicting operation.
- **FR-56 (V1 direction):** Publication and quarantine flush the required file and directory updates and publish with a same-filesystem rename that does not replace an existing object. The resource is `READY`, and a deletion quarantine is complete, only after the resulting identity is verified. A sync error prevents a claim of durable completion. Atomic rename on one filesystem is not treated as power-loss durability.

### Deletion and Git checkout preservation

- **FR-57 (V1 invariant):** Environment stop, recreate, and delete never delete a `StorageResource`. Delete detaches that environment's runtime and releases its bindings only after `DETACHED_VERIFIED`. FR-07 and FR-31 remain in force; this requirement adds the detach-before-release rule.
- **FR-58 (V1 invariant):** Deleting a resource requires a separate authorized operation. The operation is rejected while any active or revoking binding, unresolved mount claim, conflicting operation, or potentially effective runtime access remains. Trusted storage code verifies the exact backend object, quarantines it by an identity-checked same-filesystem rename, and purges only the verified quarantined object. A partial purge can resume without following untrusted symlinks or crossing unexpected mounts. A tombstone is retained. Absence of the original path is not proof that deletion completed.
- **FR-59 (V1 invariant):** Dirty or unpushed Git checkout data, including uncommitted files and local-only history, is preserved unless the authorized resource deletion explicitly discards it. Environment deletion does not discard it.

### Persistence limits

- **FR-60 (V1 invariant):** Project-owned storage survives normal environment stop, environment deletion, and runtime replacement while the underlying persistent storage remains healthy. Live process memory and undeclared container writable-layer data are outside that guarantee.
- **FR-61 (V1 direction, pending validation):** Lifecycle metadata uses SQLite in WAL mode with `synchronous=FULL` and foreign keys enforced on every connection. The requirement holds only to the degree the filesystem and hardware honor sync. Configuring these settings does not, by itself, mean the crash tests have passed.
- **FR-62 (V1 invariant):** The platform preserves ordinary Linux filesystem semantics for resource payloads. It does not provide multi-file transactions, automatic rollback, immutable read-only snapshots, or automatic repair of partial application writes. A `READ_ONLY` mount is a live view of the resource. Process crashes and forced cancellation may leave partial application writes. Not every application write is required to survive an abrupt crash or power loss.
- **FR-63 (V1 invariant):** Disk corruption or loss is not recoverable unless an independent verified backup survives. Docker's storage, a container writable layer, and a copy on the same disk are not that backup.

### Backup and offline restore

- **FR-64 (V1 design target):** V1 provides a manual quiesced whole-platform export. The export commits a maintenance barrier, fences writers, reconciles conflicting operations, copies the database through SQLite's Online Backup API, and copies quiesced resource payloads, including standalone Git clone state. The manifest records format and schema versions, identities, generations, backend type, file metadata, ownership mapping, checksums, and verified completion. The export is marked `AVAILABLE` only after capture and verification succeed. Automated scheduling, live online snapshots, replication, and incremental backup are deferred. Application-consistent contents still require the application to be quiescent. This design target is not a claim that an export has been produced or verified.
- **FR-65 (V1 design target):** Offline restore is accepted only into a clean or fully fenced installation, and only after the archive, manifest, SQLite integrity, foreign keys, resource inventory, payload bytes, and storage identity have been verified. A whole-platform restore preserves project, resource, and binding logical IDs, resolves physical locations again, starts a new installation epoch, rejects stale runtime and worker or sidecar credentials, and leaves environments stopped until a new runtime is explicitly admitted. A selective import into an existing platform assigns new resource IDs and does not overwrite live data. A backup that has not been restored successfully onto a clean installation is not demonstrated recoverability.

### Recovery and failure-injection acceptance

- **FR-66 (V1 acceptance, not yet run):** The storage direction is not treated as validated until failure-injection tests cover the gates in ADR-0007. The required cases are: concurrent binding requests against the same resource; a revoked binding racing runtime creation; symlink and path-replacement races; cross-resource hardlink aliasing; refusal to create a missing mount source; protected destination checks; writer handoff while the old runtime still has a process, an open descriptor, or a restartable mount; unknown Docker state blocking handoff and deletion; crashes before and after metadata commit, publication, Docker create or inspect, detach, quarantine, and partial purge; preservation of a dirty standalone Git clone; sync and no-space failures; and a clean-install restore that rejects a stale runtime epoch. A passing run is recorded by executing these tests. This document does not record that run.

The same rule applies to the launcher gates in ADR-0006 and to the network, firewall, cgroup, and admission gates in ADR-0008. Accepting Docker Attach, `userns-remap`, mount isolation, crash recovery, or the Phase 1.5 direction in the architecture does not mean those mechanisms have passed.

Labels in the following section use the same classes as the storage requirements. **V1 invariant** means the platform must enforce it. **V1 direction** means the mechanism is selected and still awaits validation. **Optional qualified** means the capability is absent from the enforced claim until a stated gate passes, and the platform reports it as unsupported until then. **Experimental default** means a number proposed for measurement, not an accepted production value. **Deferred** means it is outside the first implementation. **V1 acceptance, not yet run** names tests that this document does not record as passed. FR-32 remains the threat-model limit. Phase 1.5 controls do not widen it into a sandbox claim.

### Network ownership and membership

- **FR-67 (V1 invariant):** Every workload `NetworkResource` has exactly one project owner. Every `NetworkBinding`, `ServiceDefinition`, and `ServiceExposure` references authorized identities in that same project. The metadata store enforces the relationship with composite foreign keys. Application checks alone do not satisfy this requirement. This is NET-01.
- **FR-68 (V1 invariant):** A V1 environment has at most one reserved workload binding. A private network has at most one non-removed environment binding. A ready connected runtime has exactly one workload binding. `OFFLINE` has no workload attachment and uses an explicit disconnected network mode. A revoking or unknown binding keeps its reservation and continues to occupy that slot. This is NET-02.
- **FR-69 (V1 direction):** The logical network carries `INTERNAL` or `INTERNET_ENABLED`. Offline is an environment mode. The default connected environment receives a private project-owned network. A shared network requires intentional same-project bindings. One bridge does not mix egress profiles. Multiple workload network attachments, host networking, arbitrary drivers, and automatic Docker port publishing are outside this direction.

### Address allocation and physical networks

- **FR-70 (V1 invariant):** Distinct reserved or potentially live physical networks do not have overlapping platform subnet allocations. Unique CIDR text is not sufficient. Revoking, releasing, and blocked allocations remain occupied until release conditions are met. An ambiguous allocation stays occupied. This is NET-03.
- **FR-71 (V1 direction):** The platform allocates subnets from administrator-configured IPv4 pools. Docker allocates endpoint addresses. Overlap checks include platform reservations, Docker IPAM, relevant host addresses and routes, LAN and VPN networks, and the control network. A later route conflict degrades the affected network, denies new admission, and quarantines it when security is at risk. A running network is not silently renumbered. Static endpoint addresses, IPv6 networking, in-place subnet resize, and multi-host drivers are deferred.
- **FR-72 (Experimental default):** A fixed `/26` subnet size is an illustrative hypothesis. It is not a mandatory prefix and not a promise of host scale.
- **FR-73 (V1 invariant):** Only the trusted broker may create, attach, detach, or remove a managed physical network. Effective membership matches verified current intent. Unknown attachments and conflicting operations block network deletion, binding release, subnet reuse, and replacement. Logical recreation uses a new physical generation and invalidates old endpoints and routes. A missing bridge is not treated as loss of user data and is not repaired by inventing an empty `StorageResource`. This is NET-04 and NET-06.
- **FR-74 (V1 direction):** Network creation persists operation identity, instance identity, subnet reservation, and specification hash before the Docker call. Membership is set at container create. Attachment intent carries the current binding, network, and runtime generations. A lost create acknowledgment is reconciled by exact candidate identity. Duplicate or mismatched candidates block. A bootstrap guard denies unknown endpoints before workload admission opens.

### Control network and prohibited modes

- **FR-75 (V1 invariant):** Workloads never join the protected control network, host networking, or an unsupported network mode. Supervisors never join workload networks. The control network is not an attachable project resource. The launcher has no management TCP listener. This is NET-05.
- **FR-76 (V1 invariant):** The control network permits sidecar-initiated authenticated reverse gRPC to the broker's dedicated endpoint, and the replies to that flow. It denies other host services, the internet, workload networks, and sidecar-to-sidecar traffic. ADR-0004 session and generation fencing still apply. A workload process cannot open a platform control listener.

### Names and service endpoints

- **FR-77 (V1 invariant):** Each stable alias has at most one reservation inside a logical network, including revoking reservations, and at most one potentially advertising runtime. An unknown advertiser counts. The reservation survives ordinary stop and recreate. Rename and release are explicit and wait until the old advertiser is fenced. Infrastructure names and prefixes cannot be allocated as workload aliases. This is NET-07.
- **FR-78 (V1 invariant):** A `ServiceEndpoint` is derived from a verified attachment and the current binding, network, and runtime generations. A stale observation cannot establish `READY`. DNS existence is neither authentication nor authorization. A `ServiceDefinition` alone does not create an exposure, open a firewall path, grant peer access, or publish a host port. This is NET-08 and NET-09.
- **FR-79 (V1 direction):** Discovery uses Docker embedded DNS and broker-managed aliases, with the catalog in SQLite. Reachability and readiness are separate states. A TCP probe from a defined observer may mark reachability. Only a configured successful readiness check marks `READY`. Probe observations expire. Probes are limited to broker-verified endpoints, bounded time and response size, and a restricted probe identity. They do not choose arbitrary host destinations. Image health checks stay disabled unless separately qualified. Health does not control DNS publication. Replacement invalidates old endpoints and routes, retires the old runtime, and verifies that the old advertisement is gone before the new runtime is attached. An unknown old advertiser blocks replacement.
- **FR-80 (Deferred):** A custom DNS server, DNS SRV records, replica routing, a load balancer, and a service mesh are outside V1.

### Exposure gateway

- **FR-81 (V1 invariant):** Each listener used for exposure has an authorized `ServiceExposure` and an exclusive host reservation for the supported IPv4 loopback TCP bind. `LOCAL_ONLY` never binds a wildcard or public address. Kernel bind is authoritative. A published port stays stable until explicit change or deletion. A conflict after a gateway crash is reported as `PORT_CONFLICT` and is not a silent reassignment. This is NET-10.
- **FR-82 (V1 invariant):** Every usable gateway route targets one verified current service endpoint. An exposure has at most one authorized active route. There is no fallback to another endpoint. The gateway and health probes cannot accept an arbitrary upstream destination, hostname, or address from a client, and they cannot acquire Docker, storage, or control-plane authority. This is NET-11 and NET-13.
- **FR-83 (V1 invariant):** Before coordinated reuse of an endpoint, potential gateway references are zero. References include routes, in-flight dials, forwarded connections, and outstanding effects. Unknown state keeps the reservation. Planned retirement drains within an explicit deadline. Emergency revocation denies traffic and force-closes immediately. Grant expiry is not proof of physical fencing. If revocation of the gateway is uncertain, the gateway is fenced and its connections are verified gone before reuse. This is NET-12.
- **FR-84 (V1 direction, release gate):** Managed retirement in FR-83 is mandatory. Address and port grants alone do not authenticate a runtime if Docker reuses an address before observation. Stronger no-misdelivery is not claimed. If a deployment requires that stronger guarantee and qualification has not demonstrated it, the affected exposure configuration is blocked or the contract is explicitly narrowed. This document does not record that qualification as passed.
- **FR-85 (Experimental default):** The port pool 20000–29999 and a 10-second drain deadline are illustrative. They are not accepted production defaults. Explicit approved ports remain allowed. The ADR-0002 termination durations are a separate daemon configuration. Their lab values are not platform defaults, and they do not accept this drain deadline.
- **FR-86 (Deferred):** Public bind, IPv6 listeners, native tunnels, authenticated HTTP previews, UDP, and QUIC are outside V1. A future HTTP mode keeps the FR-81 through FR-83 authorization and route lifecycle and requires a separate threat review before public exposure.

### Firewall

- **FR-87 (V1 invariant):** A managed connected runtime is admitted only with verified firewall policy for the current network and host identity. Unknown managed interfaces and endpoints receive no default permission. Direct cross-network traffic, unsolicited inbound traffic, and protected host and management paths are denied by default. An explicit gateway reply does not authorize a new workload-initiated connection. `INTERNAL` denies direct external initiation and external DNS forwarding. `INTERNET_ENABLED` permits only the configured public paths. `OFFLINE` has no external attachment. Current hard-deny and quarantine policy overrides connection-tracking state. Observed policy drift closes affected admission. This is NET-14, NET-15, NET-16, and NET-18.
- **FR-88 (V1 invariant):** Unsupported IPv6 paths, bridge paths, and privileged workload network changes cannot bypass the qualified policy. Workloads do not receive `CAP_NET_ADMIN`, `CAP_NET_RAW`, or `CAP_SYS_ADMIN`. Privileged containers, host networking, arbitrary namespace or sysctl changes, the Docker socket, and exposed host network devices are prohibited. IPv4-only configuration of a workload is not, by itself, the IPv6 deny. This is NET-17.
- **FR-89 (V1 direction):** Enforcement covers host `INPUT`, `FORWARD`, and `OUTPUT`, and the managed bridge. Docker keeps bridge mechanics, NAT, and its own filtering. The platform does not flush those rules. The candidate integration is iptables-nft plus independent platform nftables and a bridge-family guard. An iptables-only `DOCKER-USER` integration and Docker's native nftables backend are separate qualification candidates, not silent downgrades. A bootstrap deny guard is installed before a managed runtime can start or restore. During startup only the trusted launcher is permitted until membership and policy are verified. A failed policy update keeps the previous safe state or quarantines. If the guard cannot be established, affected runtimes are fenced. Projects cannot remove host-protection rules.
- **FR-90 (V1 direction):** Internal-network DNS is qualified against host-local and remote resolvers, search suffixes, unknown names, UDP and TCP DNS, and actual external observation, including the failure class illustrated by CVE-2024-29018. If an external query can leave an internal profile, that profile is blocked or replaced by an explicitly qualified internal-only resolver. The isolation rule is not weakened to pass the test. Internet-enabled networks use an approved upstream resolver. Direct external DNS is restricted.
- **FR-91 (Experimental default):** Initial internet egress of TCP 80 and 443, optional explicit TCP 22, an approved DNS path, and bounded ICMP is a tunable hypothesis. It is not a guarantee that arbitrary packages will work. Other ports and QUIC stay denied unless a later authorization says otherwise.
- **FR-92 (Deferred):** Domain allowlists, TLS inspection, and application-content filtering are outside V1. DNS-over-HTTPS inside permitted HTTPS is not claimed to be blocked.

### Resource budgets

- **FR-93 (V1 invariant):** Every admitted runtime has finite verified CPU, memory, and PID ceilings and an authorized cgroup parent chain. Descendants cannot leave that budget or modify it. A missing mandatory controller, or a mismatch between requested and effective enforcement, blocks admission. An optional or unverified limit is reported as unsupported and is not described as enforced. This is NET-19 and NET-21. FR-17 and FR-30 remain in force.
- **FR-94 (V1 direction):** The hierarchy is unified cgroups v2. systemd manages parent slice properties. Docker manages the runtime scope through the systemd cgroup driver and an authorized `CgroupParent`. The broker does not write Docker-owned child settings on the side, and workloads do not receive writable cgroup control. Effective ancestor limits are inspected, not only the API request. All managed jobs, terminals, and background processes in the runtime share that budget. The earlier sentences in ADR-0005 and ADR-0006 that say the container runtime manages these limits remain historical. This requirement is the Phase 1.5 hierarchy. Supersession of those sentences is not approved. Satisfying this requirement also satisfies the environment-level ceiling in FR-30.
- **FR-95 (V1 invariant):** The broker and controller, supervisors, gateway, and maintenance have bounded budgets separate from the workload pool. Cancellation of a workload must succeed without spawning another task inside an exhausted PID budget. A healthy launcher uses its existing signaling channel. Otherwise termination is external and Docker-managed. Sidecars do not receive arbitrary cgroup authority. Host `cgroup.kill` is an emergency research path and is not the V1 launch mechanism. This is NET-20.
- **FR-96 (V1 invariant):** Out-of-memory and other resource-termination classifications require correlated identity and kernel or runtime evidence. Exit status 137 alone is not proof of an out-of-memory kill. CPU throttling alone is not job failure. An ambiguous job is not blindly replayed. This is NET-29.
- **FR-97 (Optional qualified):** Additional workload swap, `memory.high`, `memory.low`, `memory.min`, `cpuset` placement, block I/O limits, and network bandwidth shaping are enforced only after the named mechanism is qualified on the deployment. Until then they are unsupported. The default workload swap allowance is zero. Ordinary real-time scheduling is prohibited. No exclusive-core or minimum-CPU guarantee is claimed.
- **FR-98 (V1 direction):** Persistent byte and inode quotas are capacity commitments on storage resources. They survive stop and recreate. They do not change ADR-0007 ownership, access mode, or writer fencing, and they do not authorize a shared writable mount. A quota is not an I/O throughput guarantee. An I/O rate limit is not protection from disk exhaustion. The preferred strict mechanism is filesystem project quotas. XFS project quotas are the qualification candidate. Writable layers, tmpfs, shared memory, logs, job output, and staging caches are bounded separately. A strict containment claim covers every supported write path. An unsupported backend is offered only as an explicitly authorized monitoring-only configuration with the reduced guarantee disclosed. Operational metadata capacity stays protected.
- **FR-99 (Deferred):** Per-job cgroups, per-project network QoS, eBPF bandwidth control, and strict per-workload connection-tracking isolation are outside V1. Future per-job cgroups would subdivide the runtime budget rather than allocate a second one.

### Admission, scheduling, and backpressure

- **FR-100 (V1 invariant):** Every start has a durable allocation before any external create. Host and project capacity checks are serialized across committed and potential allocations, including preparing, retiring, and unknown scopes. Memory, approved swap, and PID reservations are for the full hard limit, with no intentional managed-workload overcommit of those three. CPU requests fit the request pool. CPU limits fit the configured overcommit factor times the pool quota, and the kernel parent ceiling stays fixed. Low observed usage does not free a memory or PID reservation. This is NET-22 and NET-23.
- **FR-101 (Experimental default):** A CPU-limit overcommit factor of 1.5 is a hypothesis. It is not a fixed production value until it is measured. No other production capacity number is accepted by this requirement.
- **FR-102 (V1 invariant):** A runtime, supervisor, or ephemeral-disk commitment is released only after verified retirement of that scope or backing object. A heartbeat or a timeout is not that proof. Persistent storage quotas, storage bindings, network bindings, alias reservations, subnet allocations, and listener reservations have lifetimes independent of runtime retirement. This is NET-24. FR-39, FR-40, and FR-60 remain in force for storage.
- **FR-103 (V1 invariant):** Queue length, output buffers, provisioning concurrency, gateway connections, and related file descriptors stay bounded. Truncation or bounded spooling is explicit and recorded. Cancellation and control progress continue under output saturation. Queued work does not hold a partial transient admission allocation. Stale or missing required health or configuration observations block new capacity-increasing admission. Requested budgets are not silently reduced. A shrink below existing commitments is marked overallocation, rejects increases, and still allows cleanup. This is NET-25 and NET-26.
- **FR-104 (V1 direction):** The scheduler is single-host. It uses per-project FIFO, a durable enqueue sequence, round-robin among eligible heads, and bounded bypass with durable aging. Basic FIFO is validated before the bypass policy is treated as qualified. Protected waiting stops younger competing requests from consuming the capacity an aged request needs, and it allows unrelated work. A canceled, invalid, dependency-blocked, or permanently unschedulable request does not hold capacity hostage. There is no guaranteed waiting-time bound. One pending start is allowed per environment. A managed job on a running environment inherits the existing runtime budget and does not receive a second allocation. Critical pressure may close new job admission without stopping background services. Recovery and cancellation do not wait behind ordinary starts.
- **FR-105 (Experimental default):** Bypass triggers of five skips or ten minutes, and the pressure-stall and connection-tracking thresholds named in ADR-0008, are experiments. They are not universal acceptance thresholds. High CPU utilization alone is not an emergency stop condition.
- **FR-106 (V1 invariant):** Recovery and cancellation keep a protected execution path that does not depend on a free ordinary workload slot. Ordinary reclamation does not delete project data, Git history, or backups, and it does not preempt a running environment. This is NET-27.
- **FR-107 (Deferred):** Distributed scheduling, migration, automatic preemption, and ordinary eviction are outside V1. Full dominant-resource fairness is deferred to comparison experiments and is not the V1 policy.

### Shared recovery

- **FR-108 (V1 invariant):** Every mutating external effect on Docker, systemd, the filesystem, the firewall, or the gateway is preceded by a committed operation intent. The same idempotency key with different parameters fails. Ambiguous effects are reconciled from identity and generation. They are not blindly retried. A stale broker, runtime, or session epoch cannot authorize new execution. Database transactions are not held open across those external calls. One privileged broker per managed daemon serializes conflicting effects. Replacing it fences the old authority. This is NET-28. FR-54 remains the storage-specific statement of the same rule.
- **FR-109 (V1 invariant):** Whole-platform restore creates a new installation epoch, fences old workers, the gateway, and runtimes, and requalifies host capacity, networks, subnets, ports, quotas, and cgroup paths before any new admission. Logical definitions may be kept. Old observations, grants, and allocations stay unresolved until fenced. Environments stay stopped. Jobs are not blindly replayed. Missing durable data is not provisioned as an empty resource. This is NET-30. FR-65 remains in force.
- **FR-110 (V1 direction):** Workload admission requires verified storage, network, firewall, and resource enforcement, a ready launcher, and a current authorized allocation. A start is admitted only when policy, generations, dependencies, host and project capacity, infrastructure capacity, fresh health, and fencing of the previous runtime all hold. These are logical gates enforced by durable transactions and external inspection. They are not one atomic commit across all of those systems.
- **FR-111 (V1 acceptance, not yet run):** The Phase 1.5 direction is not treated as validated until every ADR-0008 gate below has been run on an isolated qualified Linux VM and the result recorded. No gate in this list has been run. No fixed production threshold or service-level objective is accepted before measurement. Writing this requirement is not a passing run. The same rule applies to FR-66 and to the launcher gates in ADR-0006.
  - **VG-01:** Concurrent subnet allocation, overlap including late routes, exhaustion, same-project constraints, private and shared membership, lost create acknowledgment, and deletion under unknown state.
  - **VG-02:** Pinned kernel, Docker, iptables-nft, systemd, and user-namespace profile; positive and negative input, forward, and output tests; no cross-project access through the host; unrelated host networking still works.
  - **VG-03:** Alias uniqueness and preservation, fresh resolution after an address change, documented stale-cache behavior, no duplicate advertisement, reachability distinct from readiness, and no external DNS leakage from an internal network.
  - **VG-04:** Link-local and same-bridge traffic, unknown endpoints, sidecar isolation, and rejection of unauthorized raw-socket, admin, cgroup, and namespace actions.
  - **VG-05:** Port allocation and bind conflicts, local-only access, protocol transparency, route revocation during dial, drain, gateway crash, stale session, and unexpected endpoint reuse. Stronger identity is qualified here or the affected exposure is narrowed.
  - **VG-06:** No unauthorized packet during bootstrap, start, policy updates, connection-tracking revocation, crashes, reboot, and subnet reuse. Drift detection is measured separately from controlled transitions.
  - **VG-07:** systemd slice ownership, Docker cgroup parent, ancestor limits, mandatory controllers, and rejection of a wrong parent.
  - **VG-08:** CPU quota and weight, project aggregates, memory and swap ceilings, PID exhaustion, external cancellation without a new workload process, and ambiguous resize recovery.
  - **VG-09:** Filesystem quota identity, writable-layer and tmpfs bounds, persistence across recreate, direct and buffered I/O attribution, and no advertisement of an unsupported limit as enforced.
  - **VG-10:** Combined pressure, bounded logs and gateway resources, and recovery and cancellation while the queue and PID budget are saturated, without unintended durable-data loss.
  - **VG-11:** Concurrent last-capacity admission, full memory reservation despite low usage, bounded CPU overcommit, and no double allocation or silent budget reduction.
  - **VG-12:** Crashes at reservation, create, verify, and release boundaries; stale broker and gateway epochs; persistent reservations distinct from transient release; restore onto changed host capacity. No blind retry and no early release of `UNKNOWN`.
  - **VG-13:** FIFO compared with bounded project-aware bypass on the same traces, including restart of queue and bypass state, and the non-preemptive case where capacity never returns.
  - **VG-14:** Pressure freshness and hysteresis, backpressure, capacity shrink, and cleanup racing provisioning. No implicit eviction and no deletion of durable project data.

## Conceptual state vocabulary

Environment and job state names below are accepted by ADR-0011, together with the transition, admission, recovery, journal, idempotency, and database rows recorded there. An unlisted state and event is rejected and does not change state. Reconciliation status is not a job state. Operation outcome and job outcome are independent. The three termination durations are daemon configuration recorded in ADR-0002. The lab values are not accepted platform defaults. Environment display names are unique within a project until verified deletion, as recorded in FR-04. That uniqueness rule does not add a state.

Journal states are `PENDING`, `EXECUTING`, `UNCERTAIN`, `SUCCEEDED`, `FAILED`, and `ABORTED`. The last three are terminal. Intent is committed before execution is authorized, and `EXECUTING` is committed before the external call. Idempotency keys are unique within an ownership scope: platform for workspace creation, workspace for project creation, and project for environment, job, and other project-owned resource operations. The fingerprint is SHA-256 over the deterministic protobuf encoding of `OperationRequest` in `proto/api/v1`. Keys are retained for the life of the installation in V1.

### Environment desired state

`RUNNING`, `STOPPED`, `DELETED`

### Environment observed state

`ABSENT`, `CREATING`, `STARTING`, `RUNNING`, `STOPPING`, `STOPPED`, `ERROR`, `UNKNOWN`

Supervisor connectivity is exposed separately from this workload-oriented observed state. No extra environment enum is accepted for that split. An unreachable runtime is `UNKNOWN`, not `STOPPED`.

### Job state

`PENDING`, `STARTING`, `RUNNING`, `CANCELING`, `SUCCEEDED`, `FAILED`, `CANCELED`, `TIMED_OUT`, `LOST`

`CANCELING` means a termination request is in progress and the terminal outcome is not yet known. The stored reason distinguishes user cancellation from timeout. Terminal states are `SUCCEEDED`, `FAILED`, `CANCELED`, `TIMED_OUT`, and `LOST`. A terminal result is written once.

### Storage records (accepted direction)

Binding: `ACTIVE`, `REVOKING`, `REMOVED`. A mount observation may be `UNKNOWN` or `DETACHED_VERIFIED`. A resource is not `READY` before publication checks. Deletion uses `DELETE_REQUESTED` and retains a tombstone. Recovery-required is an explicit blocked outcome, not a successful state. Export publication uses `AVAILABLE` only after verification. These names come from ADR-0007. They do not extend the environment and job transitions in ADR-0011.

### Network, exposure, and admission records (proposed direction)

These names come from ADR-0008. They do not replace the environment and job states above, and they do not mean the gates have been run.

- Network: `ALLOCATING`, `PROVISIONING`, `READY`, `RECOVERY_REQUIRED`, `DEGRADED`, `DELETE_REQUESTED`, `DELETING`, `DELETED`.
- Attachment: `PREPARING`, `CREATING_RUNTIME`, `VERIFYING`, `ATTACHED`, `DETACHING`, `DETACHED_VERIFIED`, `UNKNOWN`.
- Subnet allocation: `RESERVED`, `ALLOCATED`, `RELEASING`, `RELEASED`, `BLOCKED`.
- Service observation: `UNBOUND`, `STOPPED`, `STARTING`, `REACHABLE`, `READY`, `UNHEALTHY`, `UNKNOWN`.
- Exposure desired: `ENABLED`, `DISABLED`, `DELETE_REQUESTED`. Exposure observed includes `PROVISIONING`, `LISTENING`, `ACTIVE`, `UNAVAILABLE`, `DRAINING`, `CLOSING`, `CLOSED`, `RECOVERY_REQUIRED`, and `PORT_CONFLICT`.
- Resource allocation: `RESERVED`, `PROVISIONING`, `ACTIVE`, `RELEASING`, `RELEASED`, with `RECONCILING` and `BLOCKED` retaining the commitment.
- Admission class: `UNSCHEDULABLE`, `WAITING_CAPACITY`, `WAITING_DEPENDENCY`, `WAITING_PRESSURE`, plus admitted, provisioning, canceled, and failed. Host pressure class: `NORMAL`, `CONSTRAINED`, `CRITICAL`, `UNKNOWN`, and `OVERALLOCATED` when commitments exceed a shrunk pool.

## V1 scope discussed

- Long-lived environments and interactive terminals.
- Environment lifecycle operations and a replaceable runtime grouping of sidecar plus workload container.
- Child jobs with status, history, logs, cancel, and attempt identity.
- One managed job at a time per environment.
- Supervisor-initiated authenticated reverse gRPC, with one authoritative control session per runtime instance.
- Privileged runtime operations restricted to the execution worker/broker.
- Project-owned persistent storage, explicit bindings, and separate workload and supervisor resource controls.
- Host-managed project directories, broker-created bind mounts, and mount verification before managed-job admission.
- Single-host deployment and basic status/observability, including independent sidecar and workload health.
- A manual quiesced backup and verified offline restore as design targets, not as demonstrated operations.
- Project-owned networks, explicit bindings, embedded DNS aliases, and a loopback TCP exposure gateway, as proposed direction in ADR-0008.
- Default-deny firewall policy for managed paths, hybrid cgroup budgets, and single-host admission with full memory and PID reservations. None of these have been demonstrated.

## Explicitly deferred

- Standalone job runtimes.
- Distributed job scheduling, multi-node worker failover, cross-environment queues, automatic preemption, and ordinary eviction of durable project data.
- Automatic retries with attempt history.
- Concurrent managed jobs inside one environment.
- Cron jobs, workflow DAGs, and an artifact-management subsystem.
- Per-job runtime, network, or storage ownership.
- Platform-managed `GIT_WORKTREE` checkouts, shared writable mounts, and a Docker named-volume adapter.
- Rootless Docker, idmapped mounts, automatic snapshots, and scheduled or incremental backup.
- Advanced service supervision with restart policies. Explicit service declarations in FR-78 are a catalog, not that feature. A custom DNS server, DNS SRV, replica routing, and a service mesh are also deferred.
- Public exposure, IPv6 listeners, native tunnels, authenticated HTTP previews, UDP, and QUIC.
- Multiple workload networks, host networking, overlay networking, static endpoint addresses, and in-place subnet resize.
- Per-job cgroups, per-project network QoS, eBPF bandwidth control, and strict per-workload connection-tracking isolation.
- Domain allowlists, TLS inspection, and application-content filtering.
- A hostile-code or multi-tenant isolation claim.

## Important unresolved requirements

- Heartbeat timing and reconnect backoff. The launcher message schema and the M3 log read are recorded in ADR-0010. ADR-0006 gates 1 through 9 passed on the lab VM and are recorded in `docs/qualification/m1-2026-11-27.md`. The two gate 5 windows that need the execution journal were not run.
- Log retention after the launcher process is gone, including after environment deletion, and log retrieval from a stopped container. The live offset read is in scope for M3. Retention is not.
- The process-containment primitive, and how far cancellation reaches descendant processes.
- Sidecar and workload startup order, and the liveness policy after sidecar failure. The execution journal lives in the SQLite metadata store under the ADR-0011 order. Durability of that store past a crash is not a passed test.
- Physical inspection failures during recreate and delete. The identity rule is decided: recreation keeps the environment ID and allocates a new generation, and deletion finalization remains desired `DELETED` with observed `ABSENT`. Storage detach-before-release is required by FR-57 and is not one of those open job races.
- Certificate issuance and whether mutual TLS is mandatory for every deployment. FR-20 requires an authenticated, encrypted reverse gRPC stream and leaves the credential mechanism open.
- The exposure contract is FR-81 through FR-86. Still open: the unexpected address-reuse release gate in FR-84, the unaccepted numerical defaults in FR-72, FR-85, FR-91, FR-101, and FR-105, and which firewall backend passes FR-89 and FR-90.
- Whether the hybrid hierarchy in FR-94 is recorded as an approved supersession of the runtime-managed cgroup sentences in ADR-0005 and ADR-0006. FR-94 is the stricter direction. Supersession is not approved.
- Whether exposure draining in FR-83 is recorded as an approved addition to the ADR-0002 procedure. The cancellation-before-stop order in FR-27 stays in force. No drain duration is accepted.
- Precise acceptance tests for environment and job combinations that ADR-0011 has not yet recorded. The qualification list in that ADR applies to the paths it does record, and no M2 qualification file has been written.
- Backup archive format and recovery-time or recovery-point objectives. FR-64 and FR-65 fix the contract those parameters must satisfy.
- A selective restore that reuses an existing resource identity. FR-65 assigns new IDs instead.
- Whether the proposed `userns-remap` baseline in FR-52 survives compatibility tests. Failure reopens that mechanism and does not drop FR-33 through FR-41 or FR-46 through FR-51.

## Pending validation

These mechanisms are selected or proposed and have not been demonstrated:

- Docker Attach bootstrap, reattach, and cancellation, from ADR-0006.
- `userns-remap`, non-root job identity, and bind-mount mode enforcement, from FR-52 and FR-53.
- Crash recovery across SQLite commit, directory publication, and Docker create or delete, from FR-54 through FR-56, FR-66, and the M2 qualification list in ADR-0011.
- Manual export and clean-install restore, from FR-64 and FR-65, including the network and capacity requalification in FR-109.
- Every Phase 1.5 gate named in FR-111. Optional swap, I/O limits, and bandwidth shaping in FR-97 stay unqualified until their own experiments pass, and they are not part of the mandatory claim.

Passing an implementation review, or writing the requirement, is not a substitute for those runs.

## Related decisions

- ADR-0001 — environments and first-class child jobs.
- ADR-0002 — proposed graceful shutdown. The three termination durations are daemon configuration. The lab values are not accepted platform defaults.
- ADR-0003 — attempt identity, observed cancellation, and recovery rules. Its in-container placement recommendation is superseded.
- ADR-0004 — reverse gRPC registration, session epochs, and reconnection.
- ADR-0005 — protected sidecar, broker-mediated privileged operations, and independent sidecar and workload failure.
- ADR-0006 — restricted launcher and Docker Attach. The verification gates are not acceptance evidence yet.
- ADR-0007 — storage ownership, reservations, mount verification, deletion, and durability limits. FR-33 through FR-66 restate its testable contracts. The verification gates are not acceptance evidence yet.
- ADR-0008 — networking, exposure, firewall, cgroups, and admission. Proposed for acceptance. FR-67 through FR-111 restate its testable contracts. VG-01 through VG-14 are not acceptance evidence yet.
- ADR-0011 — environment and job lifecycle, single-slot admission, crash recovery, the operation journal, idempotency, and database constraints. Accepted for the paths it records. No qualification run is recorded.

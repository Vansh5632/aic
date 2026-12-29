# ADR-0014: Resource Enforcement, Host Capacity, and Scheduling

- **Status:** Accepted for the M6 decisions it records. The lab qualification is `docs/qualification/m6-2026-12-10.md`.
- **Date:** 2026-12-03
- **Scope:** Single-host resource enforcement, capacity accounting, and scheduling for V1. M6 is in V1. M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`. M8 is complete. The closing run is `docs/qualification/m8-2026-12-24.md`. M9a is complete. The closing run is `docs/qualification/m9a-2026-12-24.md`. M9b is complete. The closing run is `docs/qualification/m9b-2026-12-29.md`.
- **Related:** ADR-0005, ADR-0006, ADR-0007, ADR-0008, ADR-0011, ADR-0012, ADR-0013, FR-17, FR-30, FR-93 through FR-107, FR-111

## How to read this record

Three kinds of statement appear below.

| Kind | Meaning |
| --- | --- |
| Approved decision | Chosen by the M6 review. Implementation follows it. |
| Specification choice | Required to make an approved decision executable. Marked as such so a review can reject the choice without reopening the decision. |
| Experimental parameter | A number the operator supplies. The platform has no compiled default. A missing value refuses the configuration. A lab value is a fixture for one experiment, not a platform default. |

## Context

M3 stores an explicit CPU, memory, and PID limit on the environment and passes those numbers to Docker. That is a ceiling on one container. It does not keep a host budget, a project budget, or a record of what the kernel is enforcing.

M4 cancels a job on the launcher channel. The sidecar stream does not carry job control. ADR-0012 records that split.

ADR-0008 proposed parent slices, full memory and PID reservations, a CPU overcommit hypothesis of 1.5, per-project FIFO with round-robin and bounded bypass, and pressure states named `CONSTRAINED`. It left those numbers and the scheduler as proposed direction. FR-107 said full dominant-resource fairness was not the V1 policy. ADR-0005 and ADR-0006 said the container runtime alone manages the environment ceilings, and their later notes said that supersession was not approved.

M6 closes that gap for one host. It does not add a second lifecycle, a second journal, or a per-job cgroup.

## Conflicts this record resolves

| Existing text | Approved replacement |
| --- | --- |
| ADR-0005 and ADR-0006: the container runtime manages environment CPU, memory, and PID limits. Supersession was not approved. | systemd owns the parent slices. Docker owns the container scope under an authorized `CgroupParent`. The broker verifies the kernel result. Those two sentences are superseded for the hierarchy only. |
| ADR-0008 §1.5.7 and §9.3, FR-104, FR-107: round-robin among project heads, bounded bypass, and aging. Full DRF was deferred. | Weighted dominant-resource fairness over charged reservations, strict FIFO inside each project queue, no bypass and no aging. |
| ADR-0008 and FR-101: a CPU overcommit factor of 1.5 is the hypothesis under test. | The factor is configured. The first experiment uses 1.0. Candidates 1.25, 1.5, and 2.0 stay unapproved until the measurements in D5 pass. |
| ADR-0008 §9.4 and the requirements vocabulary: host pressure `CONSTRAINED`. | The PSI admission states are `NORMAL`, `PRESSURED`, and `CRITICAL`. |
| ADR-0013: byte and inode quotas stay with M6, and this ADR does not decide filesystem project quotas. | M6.7 enforces XFS project quotas on persistent storage resources. |
| Roadmap scope note: decide whether V1 stops after M5 before committing to M6. | M6 is in V1. M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`. M8 is complete. The closing run is `docs/qualification/m8-2026-12-24.md`. M9a is complete. The closing run is `docs/qualification/m9a-2026-12-24.md`. M9b is complete. The closing run is `docs/qualification/m9b-2026-12-29.md`. |

These records stay in force. This ADR does not replace them.

- ADR-0011 environment and job states, the operation journal, idempotency, and the single managed-job slot.
- ADR-0012: job launch, cancel, inspect, and log read stay on the launcher channel. The sidecar has no Docker socket.
- ADR-0002 shutdown order and the three configured termination durations.
- ADR-0006 launcher, Docker Attach, and process-group cancellation.
- ADR-0007 and ADR-0013 storage ownership, binding modes, mount verification, and writer fencing.
- ADR-0008 network, exposure, and firewall decisions. Those remain M7 and M8.

## D1 — V1 scope

M6 is part of V1. It covers single-host enforcement, capacity, and scheduling. Network policy, the exposure gateway, and backup stay in M7, M8, and M9. Those milestones are not implementation work until the M6 validation gates have a recorded pass.

## D2 — Cgroup hierarchy and ownership

The qualified host has unified cgroup v2 and Docker's cgroup driver set to systemd. If either check fails, new capacity admission stays closed. `aicd` still starts, so it can reconcile and report the refusal.

```text
platform.slice
  platform-control.slice
    aicd, when the lab unit places it here
    sidecar containers, by CgroupParent
    gateway allowance, reserved now and joined in M8
  platform-workload.slice
    platform-workload-<project-id>.slice
      Docker container scope for that runtime
```

`<project-id>` is the project's primary key. Project ids are 32 hexadecimal characters. The display name is not a unit name.

systemd owns parent-slice properties. The broker asks systemd to create and set those slices through systemd's D-Bus API. Docker places a container with `CgroupParent`. The workload parent is `platform.slice/platform-workload.slice/platform-workload-<project-id>.slice`. The sidecar parent is `platform.slice/platform-control.slice`.

Docker chooses the container scope name. The diagram's `docker-<runtime>.scope` describes the expected child. The broker does not invent that name and does not write files inside a Docker-owned cgroup. The workload does not receive a writable cgroup.

The broker coordinates the Docker effect, including `CgroupParent`, and reads the kernel result through the systemd package below. Slice and runtime state are reconciled after a crash before any new start is admitted. A required controller or parent that cannot be verified fails closed: job admission for that runtime stays closed and the reservation stays charged.

**Package.** `internal/systemd` is the only package that opens the systemd D-Bus connection. It uses `github.com/coreos/go-systemd/v22/dbus`. Its one reason to change is parent slices and read-only cgroup and PSI inspection. `cmd/aicd` constructs the client and passes a small interface into the journal. `internal/broker` stays the Docker client. `internal/journal` describes the effect and does not open D-Bus. D2's "the broker coordinates systemd" means the daemon orders the Docker and slice effects. It does not put the D-Bus client in `internal/broker`.

## D3 — Control-plane protection

Host capacity is split into three configured quantities:

| Pool | What it bounds |
| --- | --- |
| Headroom | Allowance for the host, the operating system, and processes the platform does not put in `platform.slice`, including dockerd and containerd when they sit outside that slice. |
| Control | `platform-control.slice`: controller, broker, sidecars, and the gateway allowance. |
| Workload | `platform-workload.slice` and the per-project slices under it. |

Headroom is an admission subtraction. It is not a kernel cap on processes outside `platform.slice`. The sum of headroom, control budget, and workload budget must fit the observed host. A configuration that does not fit is rejected.

Parent slices use these kernel controls:

| File | Use |
| --- | --- |
| `memory.max` | Hard memory ceiling. |
| `memory.low` | Best-effort protection on the control slice. |
| `cpu.max` | Aggregate CPU ceiling. CPU time, not dedicated cores. |
| `cpu.weight` | Relative priority between the control slice and the workload slice. |
| `pids.max` | Task ceiling. |
| `memory.swap.max` | Swap ceiling. |

Sidecar CPU, memory, and PID limits are reserved against the control pool. They are not reserved against the workload pool.

The platform does not borrow control capacity for a workload start. It does not dedicate physical cores. `cpuset` stays unsupported.

Every quantity in this section is daemon configuration. There is no compiled percentage and no compiled byte value. A missing required key refuses startup. The lab file supplies the values used in an experiment, including a 4 GB workload pool when that experiment is the admission check. Those values are fixtures.

`memory.low` on the control slice is required and positive. The number comes from the control-plane protection experiment. Workload `memory.low`, `memory.min`, and `memory.high` stay unsupported.

The accepted workload swap pool for the first experiment is 0, and the accepted per-environment swap allowance is 0. `memory.swap.max` is still set and read back. A non-zero workload swap allowance waits for its own recorded experiment. Until that record exists, a non-zero workload swap configuration is rejected.

## D4 — Durable capacity ledger

SQLite is the authority for how much capacity is committed. Available capacity is the configured pool minus every charged allocation. Observed process usage does not return capacity.

Charged states are `RESERVED`, `PROVISIONING`, `ACTIVE`, `RELEASING`, `RECONCILING`, and `BLOCKED`. `RELEASED` is uncharged and terminal.

Memory, approved swap, and PIDs are reserved at the full hard limit. Low usage does not shrink the charge. CPU limits are summed against the admission budget in D5. Memory, swap, and PIDs are not overcommitted.

Host pools and project budgets are both enforced. A missing project budget means that project is capped by the host pool. That is the specification choice that avoids inventing a per-project percentage. A configured project budget may be lower than the host pool. It may not be higher. Existing allocations are not rewritten when a budget changes.

### Reservation before effect

One SQLite write transaction, using `BEGIN IMMEDIATE`:

1. Re-read the policy generation, the project budget, and the charged sums.
2. Reject a second non-released runtime allocation for the same environment.
3. Reject a request that does not fit the host pool or the project budget.
4. Insert the allocation as `RESERVED`, bound to the project id, environment id, runtime generation, operation id, policy generation, budget generation, and the reserved quantities.
5. Persist the operation intent and move the admission request out of the waiting queue.

The transaction ends before any systemd or Docker call. The same order as ADR-0007 and ADR-0011 applies: commit intent, perform the effect, inspect, reconcile.

A job does not insert an allocation. Submit checks that the environment's runtime allocation is `ACTIVE` and that the current verification verdict matches the runtime generation. The job uses that reservation.

### Allocation transitions

Any pair that is not in this table is rejected and leaves the row unchanged.

| From | Event | To |
| --- | --- | --- |
| `RESERVED` | Execution of the create is authorized | `PROVISIONING` |
| `PROVISIONING` | Create and kernel verification succeeded for this generation | `ACTIVE` |
| `PROVISIONING` | Create or verification is ambiguous, or verification failed while a container may exist | `RECONCILING` |
| `RECONCILING` | Verification succeeds for this generation | `ACTIVE` |
| `RECONCILING` | Docker inspect and a label search prove this generation's containers are absent | `RELEASING` |
| `RECONCILING` | A candidate exists and does not match this generation | `BLOCKED` |
| `ACTIVE` | Retirement of this generation is committed | `RELEASING` |
| `ACTIVE` | A later verification fails for the live runtime | `RECONCILING` |
| `RELEASING` | Absence of this generation's containers and scope is verified | `RELEASED` |
| `RELEASING` | Absence cannot be verified | `BLOCKED` |
| `BLOCKED` | The mismatched candidate is resolved and absence is verified | `RELEASING` |
| `BLOCKED` | The live runtime matches this allocation and generation | `RECONCILING` |

A timeout, a missed heartbeat, and a deadline do not appear in the table. They do not release a charge.

Release is idempotent. A second release of a `RELEASED` row succeeds and writes nothing. A release whose runtime generation is older than the allocation's generation is rejected, so a stale operation cannot release a newer allocation.

Recreate allocates a new generation and a new `RESERVED` row before the old row is released. Both rows stay charged while both runtimes may exist. If the sum does not fit, the recreate waits. The old charge is released only after the old generation is verified absent.

After a crash, no new start is admitted until every non-released allocation has been reconciled against systemd and Docker.

### Runtime and storage are separate charges

A runtime allocation and a storage quota reservation are different rows. Stopping an environment releases neither the storage reservation nor, by itself, the runtime charge. The runtime charge is released only after that generation's containers are verified absent. The storage charge is released only after the resource deletion path in D10.

## D5 — CPU overcommit

CPU overcommit is a static configured rational `numerator / denominator`. The first experiment sets `1/1`. The values `5/4`, `3/2`, and `2/1` are candidates. They are not approved by this record.

```text
cpu_admission_budget = numerator / denominator * workload_cpu_quota_pool
sum(charged cpu limits) <= cpu_admission_budget
```

`platform-workload.slice` `cpu.max` stays at `workload_cpu_quota_pool`. Admission may commit more CPU limit than that ceiling only when the configured factor is greater than 1. The kernel then throttles the parent. Admission does not change `cpu.max` to match the overcommitted sum, and it does not change allocations that are already charged.

The environment has one CPU quantity, the limit stored since M3. This record does not add a second CPU request. The ADR-0008 split between a CPU request pool and a CPU limit pool is not used in M6.

Dynamic overcommit is deferred.

A factor above `1/1` is approved only after a recorded experiment reports CPU utilization, throughput, P95 and P99 job latency, CPU throttling, PSI, controller responsiveness, and cancellation latency, at that factor, on the pinned lab VM.

## D6 — Weighted dominant-resource fairness

The V1 scheduler is weighted dominant-resource fairness over charged reservations. Round-robin is not the policy. Bypass, aging, preemption, and automatic weight changes are deferred.

### Queues

**Specification choice.** Each project has two waiting queues, because runtime capacity and storage quota have independent lifetimes. One shared head would let a storage request block an environment start.

| Queue | Requests | Share vector |
| --- | --- | --- |
| `runtime` | Environment start and recreate | CPU limit, memory, swap, PIDs |
| `storage` | Storage quota reservation | Bytes, inodes |

Each queue is strict FIFO. The scheduler considers only the head. It does not admit the second request of a queue whose head does not fit. Another queue, including the other queue of the same project, may still be served.

Project weight is a positive integer. A new project is created with weight 1. That default is the approved initial weight. A non-positive weight is rejected.

### Formula

For project `p`, resource `r`, and the host admission capacity `C(r)` of that resource:

```text
share(p, r) = charged(p, r) / (weight(p) * C(r))
dominant(p) = max over r in the queue's vector of share(p, r)
```

`charged(p, r)` is the sum of that project's charged allocations for `r`, not the current kernel usage.

`C(cpu)` is `cpu_admission_budget` from D5. `C(memory)`, `C(swap)`, and `C(pids)` are the hard workload pools. Storage capacities are the configured byte and inode pools. The denominator is the host admission pool. The project hard budget is a separate filter. It is not the denominator. A heavier weight makes the same charge look smaller, so that project is eligible sooner. At equal dominant shares, weight 2 holds twice the unweighted charge of weight 1.

Comparison is exact. `share(p, r) < share(q, t)` when

```text
charged(p, r) * weight(q) * C(t) < charged(q, t) * weight(p) * C(r)
```

The products are computed without wraparound. A wrapping comparison is a defect.

### Zero capacity

If `C(r)` is 0, `r` is left out of the max. A request with a positive demand for that `r` is `UNSCHEDULABLE`. A request whose demand for that `r` is 0 does not consult it. With the accepted swap pool of 0, swap drops out of the runtime vector for every legal request, and any positive swap demand is `UNSCHEDULABLE`.

### Classification

| Class | Rule |
| --- | --- |
| `UNSCHEDULABLE` | Against an empty charge set, a demand exceeds the host pool or the project budget, or it demands a resource whose pool is 0. |
| `WAITING_CAPACITY` | The request fits the empty host pool and the empty project budget, and the current charges leave at least one resource short. |
| `WAITING_PRESSURE` | The request fits capacity, and the PSI state forbids this kind of admission. |
| `WAITING_DEPENDENCY` | The request fits, and a required predecessor is not ready. The predecessor rules stay the ones ADR-0011 and ADR-0013 already use. |

A request is not shrunk to make it fit. A policy change reclassifies a waiting request. An `UNSCHEDULABLE` request returns to the queue when a new policy generation makes the empty-pool check succeed.

### Selection

On each pass, among heads that fit the remaining host pool, the remaining project budget, and the current pressure rule, choose the minimum of:

1. `dominant(p)`, using the charges already committed at the start of the pass.
2. The head's global enqueue sequence, ascending.
3. The project id, ascending, as a final tie-break. Enqueue sequences are globally unique, so this comparison is a backstop.

The chosen request is reserved in the D4 transaction. Shares are recomputed only after that transaction commits. One pass may admit several heads, each in its own transaction, and it never holds a transaction across Docker or systemd.

Enqueue order is a monotonic integer allocated in the same transaction as the queue insert. Cancellation of a waiting request removes that head and does not create an allocation. A repeated cancel of an already canceled request succeeds and writes nothing.

The scheduler runs again when a charge is released, a request arrives, the policy or a project budget changes, reconciliation of non-released allocations finishes, or the PSI state changes.

### What this fairness claim is

Classical DRF results assume divisible allocations or preemption. M6 admits whole environments, keeps strict FIFO inside a queue, and does not preempt a running environment. A head that does not fit can wait while later heads of other projects are admitted. A running environment can hold its charge until the owner stops it. There is no bound on that wait. The starvation experiment in the validation plan is the evidence for this behavior. This record does not claim the textbook fairness bound.

## D7 — Kernel verification

The kernel cgroup files are the evidence that a limit is in force. The Docker API request is not that evidence.

For the runtime generation being admitted, read:

- the cgroup path and the container identity
- every ancestor up to `platform.slice`
- `memory.max`, `cpu.max`, `pids.max`, and `memory.swap.max`
- which required controllers are enabled

The ancestor chain must be the authorized parent for that project or, for a sidecar, the control slice. The four files must match the reserved quantities. A missing controller, a wrong parent, or a mismatched file is a failed verdict.

Verification runs after create and before job admission, before each managed-job launch, during reconciliation, and when a new runtime generation replaces the previous configuration. M6 does not resize a live container. A limit change is a new generation, as FR-30 already requires. Evidence is stored with the runtime generation, the host policy generation, and the project budget generation.

A failed verdict closes job admission for that runtime, leaves the allocation charged, and moves it to `RECONCILING`. If a workload container is running without the required parent or the required files, the broker starts the existing stop sequence for that generation: cancel the active job through the launcher, then stop the workload container from the host. Desired environment state changes only when the operator asked for a stop or a delete. The allocation stays charged until absence is verified.

Inspection is read-only. Continuous high-frequency polling of every runtime is deferred. Reconciliation and the admission points above are the required reads.

## D8 — Cancellation under resource exhaustion

The M4 code path is the message route. This decision does not add a channel and does not give the sidecar a Docker client.

Inspected route:

1. `aic job cancel` calls `JobService.Cancel`.
2. `internal/admission.CancelJob` commits the operation and the termination row in one transaction and moves the job toward `CANCELING`. Desired environment state stays unchanged. A repeated key reuses that row.
3. The journal loop dials the broker-owned Docker Attach session and sends the launcher `Cancel` frame with the configured `grace_ms`.
4. The launcher signals the attempt's process group, waits for that grace, then escalates to `SIGKILL`. `CancelReply` reports completion only when the leader has been reaped and the group is empty.

The supervisor reverse gRPC stream still carries registration and session fencing only, as ADR-0012 requires. A disconnected sidecar does not block this path. The sidecar's part in cancellation is that a job was launched only while its generation session was connected, and that the sidecar process is accounted in the control pool. Moving `Cancel` onto that stream would be a new channel. This record does not do that.

Roles:

| Component | Authority |
| --- | --- |
| Controller (`internal/admission`) | Authorizes cancellation and commits the termination intent. |
| Sidecar | Generation-bound supervisor session. No cancel frame and no Docker socket. |
| Launcher | Process-group termination on the existing `Cancel` frame. |
| Broker | Attach session, generation check, kernel verification, and host-side container stop. |

If the launcher `Cancel` cannot be completed, or the reply still shows a non-empty group after the grace, the broker stops that generation's workload container with the Docker stop API. The call uses the stored container id and the generation labels. It does not stop the sidecar, does not call `docker exec`, and does not use `cgroup.kill`. The runtime-stop grace is the configured duration from ADR-0002.

Today's `Loop.resolve` retries the launcher and does not stop the container while desired state remains `RUNNING`. M6.5 adds the container-stop fallback. It is not a claim that M4 already stops the container.

A successful launcher cancel leaves the container running. The job reaches its terminal state under the existing FR-26 rules. The runtime allocation stays `ACTIVE`.

A fallback stop is verified by inspecting the container. The job stays `CANCELING` until FR-26 evidence exists. An ambiguous stop leaves the job `CANCELING` and the allocation charged. Desired state stays `RUNNING`, because a job cancel is not an environment stop. The existing rule then selects a start. That start reuses the charged allocation when the container still exists, and it opens job admission only after D7 verification passes. Removing the container releases the charge only after absence is verified, and a later start takes a new allocation.

Privileged stop and inspect carry the current runtime id and generation. An older generation does not stop a newer container.

## D9 — Pressure monitoring

Linux PSI is a second admission gate. The ledger remains the reservation authority. PSI does not release a charge, resize an allocation, or stop a running workload.

The monitor runs in the control plane. It reads host `/proc/pressure/{cpu,memory,io}` and the same files on `platform.slice`, `platform-control.slice`, and `platform-workload.slice`. Per-runtime PSI is not an M6 admission input.

| State | Admission |
| --- | --- |
| `NORMAL` | Starts and jobs follow the ledger and the scheduler. |
| `PRESSURED` | New environment starts wait as `WAITING_PRESSURE`. Storage quota reservations and cancellation continue. |
| `CRITICAL` | New environment starts and new managed jobs wait or are rejected. Cancellation, cleanup, and recovery continue. |

`OVERALLOCATED` stays the separate mark for a pool that shrank below existing charges. It is not a PSI state. Missing or stale PSI is `UNKNOWN`. New environment starts fail closed while PSI is `UNKNOWN`. A missing PSI sample does not, by itself, block cancel or block a new job on an environment that is already admitted. `CRITICAL` does block that new job.

Thresholds, the sample interval, and the recovery duration are required configuration. There is no compiled threshold. Entering `PRESSURED` or `CRITICAL` requires the high threshold to be exceeded across the configured sustain interval. Returning to a lower state requires the pressure to stay under the low threshold for the recovery duration. A single sample does not flap the state.

High CPU utilization alone is not `CRITICAL`.

## D10 — Storage byte and inode quotas

M6.7 enforces XFS project quotas on each persistent `StorageResource`.

Each resource receives one positive integer project-quota id, stored on the resource row, unique for the life of the installation, and never reused after purge. The id is allocated from a durable counter. It is not derived from the display name. The counter stops when the mounted filesystem refuses the next id. This record does not invent a maximum.

The quota is set for both bytes and inodes on the empty staging directory, before import or clone writes files, and is read back after publication. That is before the resource is `READY` and before a workload mount is verified. A mismatch between the requested quota and the observed XFS quota leaves the resource out of `READY` and leaves the reservation charged.

XFS project quotas are not a hierarchy. A project with two resources has two quota ids. The project total and the host total are SQLite sums of charged storage reservations. They are not a parent quota id.

A storage reservation is independent of any runtime allocation. It remains charged while the environment is stopped. It moves to `RELEASED` only after ADR-0013 purge has been verified and the kernel quota for that id is verified gone, or after a create has failed definitively, no staging or published files remain, and the kernel quota for that id is verified gone. An ambiguous quota removal stays `BLOCKED` and keeps both the charge and the id.

Crash recovery reloads non-released storage reservations, compares them with `xfs_quota` report output, and blocks admission of a resource whose id or limits do not match.

Dynamic quota changes and block I/O throttling are deferred.

### Coverage that M6 does not claim

XFS quotas on storage resources do not cover every byte a workload can write. Until a later record enforces the paths below, or a qualification file measures them, M6 does not claim host-wide storage protection.

| Path | M6 status |
| --- | --- |
| Container writable layer | Outside the resource projid. Docker's storage driver accounts it. No M6 quota. |
| Docker images | The image store is a host path. Images are not charged to a project quota. |
| Container logs | Docker json-file logs and the launcher's byte cap are not XFS project quotas. |
| Temporary files and staging | Container tmpfs, `/dev/shm`, and the platform staging and quarantine directories themselves are not given a resource projid in M6. The tree of an in-progress create inside staging has its resource's projid and limit. |
| Platform metadata | The SQLite directory is protected only when the operator places it on a filesystem the workload quotas cannot fill. A shared filesystem is a disclosed limitation. No free-space floor is compiled in. |

Free blocks and free inodes are monitored per backing filesystem. They are a signal. They do not replace the quota or the ledger.

Git imports stay uncharged, as ADR-0013 already says. Staging bytes are part of the temporary-file limitation above.

## D11 — What is superseded

The original paragraphs remain in the earlier ADRs. Each file gains a later record that points here.

Superseded:

- ADR-0005 namespace-policy sentence that gives environment CPU, memory, and process limits to runtime-managed cgroups alone, and the later note that the hierarchy supersession was not approved.
- ADR-0006 resource sentence that stops at Docker-managed cgroups, and the later note that the hierarchy conflict was only reported for review.
- ADR-0008 decision row 1.5.7, §9.3 round-robin, bypass, and aging, the 1.5 overcommit hypothesis as the value under test, the pressure name `CONSTRAINED`, and §16's statement that no earlier decision is superseded by that ADR. Network, exposure, and firewall text in ADR-0008 is not superseded.
- FR-101, FR-104, FR-105, and FR-107 where they name 1.5, round-robin, bypass, aging, or deferred DRF as the V1 policy.
- ADR-0013's statement that this record does not decide filesystem project quotas. Ownership, bindings, and mounts are not superseded.
- The roadmap instruction to reconsider V1 before committing to M6.

ADR-0011 is extended, not replaced. Allocation states, admission-request classes, and PSI states are not environment states and not job states. An unlisted environment or job transition is still rejected.

## Database constraints

The migration that implements M6 has to enforce the following. Column types follow the existing text-and-integer style. This list is the constraint contract. It is not a claim that the migration already exists.

Runtime allocations:

- One row per environment and runtime generation. A second row for the same generation is rejected. A recreate may hold two non-released generations, both charged, until the older generation is verified absent. A partial unique index on the environment alone would make that overlap impossible, so the unique key is `(environment_id, runtime_generation)`.
- `environment_id`, `project_id`, `runtime_generation`, `operation_id`, policy generation, and budget generation are required.
- Quantities are non-negative integers. CPU, memory, and PIDs for a runtime allocation are positive.
- The state check lists only the seven states in D4.
- A generation on the row never decreases.
- Composite foreign keys keep the environment in that project.

Storage quota reservations:

- One non-released row per storage resource.
- `xfs_projid` is unique across released and unreleased rows.
- Byte and inode quotas are positive.
- The resource's owning project is immutable, as ADR-0013 already requires.

Admission requests:

- Idempotency matches ADR-0011: one scoped key, SHA-256 fingerprint of the canonical operation request, conflict on a different fingerprint, return of the original row on a match.
- One waiting runtime request per environment.
- Enqueue sequence is unique and monotonic.
- Queue name is `runtime` or `storage`.
- Class is one of `QUEUED`, `WAITING_CAPACITY`, `WAITING_PRESSURE`, `WAITING_DEPENDENCY`, `UNSCHEDULABLE`, `ADMITTED`, `CANCELED`, and `FAILED`.

Policy:

- One current host policy row. Its generation never decreases.
- Overcommit numerator and denominator are positive integers.
- Pool quantities and the control-slice `memory.low` are required. The application rejects a missing key before insert. SQLite stores the values that were accepted.

Enforcement verdicts:

- A row is bound to one runtime generation, one policy generation, and one budget generation.
- Job launch treats a missing verdict, or a verdict for an older generation, as a failed check.

No database trigger releases an allocation because a timestamp has passed.

## Recovery and failpoints

Reconcile on startup, before admitting a new start:

1. Load charged allocations and waiting requests.
2. Ensure the parent slices exist and their configured files match the current policy. A slice mismatch blocks new admission and marks the affected allocations `RECONCILING`.
3. For each runtime allocation, inspect Docker by the stored container id and by the environment and generation labels. Zero matches with a definitive not-found can move `RELEASING` toward `RELEASED` only after the absence check this ADR requires. More than one match, or a match with the wrong generation, is `BLOCKED`.
4. For each storage reservation, compare the projid and the limits with the filesystem report.
5. Recompute charged sums from the rows. The queue is rebuilt from waiting requests in enqueue order.
6. Open new admission only when the policy is verified and no allocation is left unreconciled.

`AIC_FAILPOINT` names for M6, in addition to the names M3 and M5 already use:

| Name | Crash site |
| --- | --- |
| `after_allocation_commit` | Reservation and operation are committed. systemd and Docker have not been called. |
| `after_slice_ensure` | The parent slice call returned. The container is not created. |
| `after_cgroup_verify_before_active` | The kernel files were read. The allocation is not yet `ACTIVE`. |
| `after_release_intent_before_remove` | Retirement is committed. The container is not yet removed. |
| `after_absence_verify_before_released` | Absence was observed. The row is not yet `RELEASED`. |
| `after_quota_set_before_ready` | The XFS quota was written. The resource is not yet `READY`. |

A crash at each site keeps the charge, refuses a second create for the same operation, and reaches `ACTIVE` or `RELEASED` only from a later observation. A lost Docker acknowledgement is reconciled by label and generation. A duplicate container is `BLOCKED`.

## Validation plan

M6 is not complete until each gate below has been run on the pinned lab VM and the result file under `docs/qualification/` records the commit, the kernel, Docker, systemd, the filesystem, and the pass or fail of every case. A design review is not a pass. Numeric fixtures in a test are not platform defaults.

| Gate | Cases |
| --- | --- |
| VG-07 | `systemd-cgls` shows `platform.slice`, `platform-control.slice`, `platform-workload.slice`, and one `platform-workload-<project-id>.slice` per project that has a charged runtime. The workload cgroup is under that project slice. The sidecar cgroup is under `platform-control.slice`. A container created with a different parent fails verification and does not open job admission. A missing memory, CPU, or PID controller fails closed. |
| VG-08 | `memory.max`, `cpu.max`, `pids.max`, and `memory.swap.max` in the runtime cgroup match the reservation. The project slice ceiling bounds two environments of that project. A fork bomb hits `pids.max`, and `aic job cancel` still finishes, including when the launcher session is unavailable and the broker stops the workload container. The sidecar container is still running after that fallback. Control-slice work remains schedulable while the workload slice is saturated. An ambiguous resize is not in M6; the case is a failed recreate that leaves both generations charged until the old one is verified absent. |
| VG-09 | Two resources receive different projids. Filling the byte quota and filling the inode quota each fail the workload write and leave the other resource writable. The quota and the reservation survive environment stop and recreate. Deleting the resource keeps the charge until purge and the XFS report agree, and the projid is not reassigned. The five uncovered paths in D10 are named in the result file as limitations. |
| VG-10 | With PSI driven into `CRITICAL`, a new start and a new job wait, and cancel plus a storage delete still complete. A saturated PID budget does not prevent cancel. No project file and no Git object is deleted by the platform during the test. |
| VG-11 | Two concurrent starts that each need the last unit of memory produce one `ACTIVE` allocation and one `WAITING_CAPACITY` request. A 4 GB workload-pool fixture admits two 2 GB environments and leaves the third waiting. An idle environment keeps its full memory charge. The overcommit fixture `1/1` rejects a CPU sum above the quota pool. No request is stored with a smaller quantity than the caller sent. |
| VG-13 | Projects of weight 1 and weight 2, with different memory and CPU demands, admit in the order the formula specifies, including the all-zero-charge case, which follows enqueue order. Restarting `aicd` preserves enqueue order and charges. A head that does not fit stays the head while a later head of another project is admitted. The long-wait case, where a large request never fits because admitted environments are not stopped, is recorded as observed behavior. |
| VG-14 | Crossing the high threshold for the sustain interval enters `PRESSURED` and pauses starts. A single sample does not. Recovery waits for the configured duration. Cleanup runs during `PRESSURED` and `CRITICAL`. Shrinking the pool below existing charges marks `OVERALLOCATED`, rejects increases, and leaves the recorded charges unchanged. |

VG-12's reservation, create, verify, and release crashes are the failpoints in this ADR. Stale release of a newer generation is part of that gate.

The scheduler tests compare recorded decisions with the integer formula. They do not sample a random tie.

## Implementation sequence

| Stage | Work |
| --- | --- |
| M6.1 | systemd slices, D-Bus parent properties, Docker `CgroupParent`, control and workload split, fail closed on a missing controller or the wrong cgroup driver. |
| M6.2 | Ledger, transitions, idempotency, startup reconciliation, failpoints. |
| M6.3 | Kernel verification bound to the runtime generation, and the job-admission check. |
| M6.4 | The two queues and weighted DRF. |
| M6.5 | Container-stop fallback when the launcher cannot finish cancellation. |
| M6.6 | PSI monitor, hysteresis, and the pressure classes. |
| M6.7 | XFS project quotas and the storage reservation. |
| M6.8 | The lab runs for the gates above. |

A later stage may land only when the earlier stage's records and checks are in the tree. M6.8 is the qualification run. It does not mark the milestone complete by being written down.

## Deferred

Per-job cgroups. Dynamic CPU overcommit. Automatic resizing of a live allocation. Preemption, bypass, and aging. Block I/O throttling. Network bandwidth enforcement. Multi-host scheduling. Workload `memory.low`, `memory.min`, `memory.high`, and `cpuset`. A non-zero workload swap allowance, until its own experiment is recorded.

## Unresolved items

These are not silent defaults.

| Item | Status |
| --- | --- |
| Go package that owns the systemd D-Bus client | Resolved. `internal/systemd` uses `github.com/coreos/go-systemd/v22/dbus`. `cmd/aicd` wires it. The journal and the broker do not open D-Bus. |
| Pool sizes, headroom, control budget, gateway allowance, `memory.low`, `cpu.weight`, PSI thresholds, sample interval, sustain interval, recovery duration | Experimental parameters. Required in daemon configuration. No compiled value. |
| Overcommit factor above `1/1` | Candidate only. The first experiment uses `1/1`. |
| Project weight other than the initial 1 | Operator configuration. No automatic adjustment. |
| Writable layer, images, container logs, temporary files, metadata on a shared filesystem | Documented limitations. Not an M6 enforcement claim. |

## Consequences

M6 can refuse a start the host cannot afford, and it can still cancel a job after the workload PID or CPU budget is exhausted. The control slice is the budget that keeps that cancel path alive.

The cost is a second state machine beside the environment and job machines, and a scheduler whose fairness bound is weaker than textbook DRF. Both are intentional. The allocation machine is not an environment state. The fairness limit is recorded so a later test does not treat a long wait as a surprise.

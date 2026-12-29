# Implementation Roadmap

## Status

Draft plan. This document orders the implementation work and says how each stage is checked. It does not change any ADR or requirement, and it does not report any verification gate as passed. A milestone is complete only when its gate tests have run on the pinned lab VM and the result is recorded under `docs/qualification/`.

The milestones here are named M0 through M9. They are build stages. They are not the design phases (Phase 1.1 through Phase 1.5) used in the ADRs and in `REQUIREMENTS.MD`.

## What is being built

A single-host Linux platform that keeps project-owned durable data separate from replaceable execution environments. An environment is a long-lived workbench that can be stopped, recreated, or deleted without losing project data. A job is one tracked, bounded command inside an environment, with an attempt identity, logs, an observed outcome, and cancellation.

The responsibilities in `ARCHITECTURE.MD` map to these programs. Names are working names.

| Program | Language | Role |
| --- | --- | --- |
| `aicd` | Go | Host daemon. Control plane, metadata store, admission, storage manager, network and policy control, and the execution worker/broker. The only holder of Docker authority. |
| `aic-launcher` | Rust | Restricted launcher. Effective PID 1 in each workload container. Speaks the narrow launcher protocol over the broker-owned Docker Attach session. |
| `aic-sidecar` | Go | Protected supervisor sidecar. Dials `aicd` with authenticated reverse gRPC on the control network. |
| `aic-fw` | Go | Narrow privileged firewall installer. Applies, inspects, quarantines, and removes platform-owned nftables policy. |
| `aic-gateway` | Go | Unprivileged loopback TCP exposure gateway. |
| `aic` | Go | Command-line client. Talks to `aicd` over gRPC on a Unix socket. |

### The pattern every milestone reuses

Every external effect follows the same order, from ADR-0007 and ADR-0008:

1. Commit a durable operation intent with a stable ID, an idempotency key, a request fingerprint, and the expected generations.
2. Perform the external effect (Docker, systemd, filesystem, firewall, or gateway). No database transaction stays open across it.
3. Inspect the real outcome and record the observation.
4. On restart or an ambiguous result, reconcile: inspect by identity and generation, then resume or block. Never repeat a create, delete, or job launch blindly.

This journal is built once in M2 and used by every later milestone.

## Technology stack

Fixed by existing ADRs: Docker as the runtime, SQLite WAL with `synchronous=FULL` and foreign keys on every connection, gRPC with Protocol Buffers for the sidecar stream, Docker Attach for the launcher channel, cgroups v2 with systemd parent slices, Netfilter through iptables-nft plus platform nftables tables, and host-managed directories with restricted bind mounts.

Selected in this roadmap, and proposed in ADR-0009: Go for orchestration and infrastructure, and Rust for the restricted launcher. ADR-0009 is proposed. It is not yet accepted.

### Why Rust for the launcher

The launcher is PID 1 inside arbitrary user images. It must reap every child, own all waiting without a runtime that also waits, place the job in its own process group, use pidfds, drop credentials, and close control descriptors in the child. Rust gives direct control over those system calls without a garbage-collected, multithreaded runtime. It must be a static binary, because it is mounted read-only into images with unknown or missing libc.

### Why Go for everything else

Docker, containerd, and runc are written in Go. The official Docker client, including the stdout/stderr frame demultiplexer used by Attach, is Go. systemd D-Bus, nftables, and gRPC libraries are mature. The daemon does not perform PID 1 duties.

### Components and libraries

| Area | Choice | Note |
| --- | --- | --- |
| Launcher | Rust, synchronous code, no async runtime | Static build for `x86_64-unknown-linux-musl`. Add `aarch64-unknown-linux-musl` only if an arm64 host is supported. |
| Launcher system calls | `rustix` | `pidfd_open`, `pidfd_send_signal`, `waitid`, process groups, credential changes. |
| Launcher protocol | Protocol Buffers with `prost`, length-prefixed frames on stdout | One schema in `proto/launcher/v1/` shared with the Go broker. |
| Daemon and tools | Go | Static builds where required (`CGO_ENABLED=0` for sidecar and gateway). |
| SQLite driver | `mattn/go-sqlite3` | Exposes the Online Backup API needed by FR-64. Uses cgo, which is acceptable for the daemon only. |
| SQL access | Handwritten SQL with `sqlc`, numbered migration files | No ORM. FR-34, FR-36, and FR-67 require the database to enforce invariants. |
| RPC | grpc-go, `buf` for lint and breaking-change checks | Versioned schemas for FR-21 protocol versioning. |
| Docker | Official Docker Go client, pinned API version | Pin to the Docker Engine version installed in the lab VM. |
| systemd | `github.com/coreos/go-systemd/v22/dbus` | Parent slices for FR-94. |
| Firewall | Rule files applied with `nft -f` | Atomic transaction. The applied file is readable for inspection. |
| CLI | `cobra` | |
| Fault injection | Named failpoints enabled by `AIC_FAILPOINT` in test builds | Crash the process at a precise boundary. |
| Lab | Vagrant with the VirtualBox provider, pinned Ubuntu box, extra XFS data disk | Libvirt is an alternative if VirtualBox conflicts with KVM on the host. |
| UI | Deferred | The CLI is the V1 interface. |

### Proposed repository layout

```text
cmd/
  aicd/  aic/  aic-sidecar/  aic-gateway/  aic-fw/
internal/
  store/        SQLite connection setup, migrations, generated queries
  journal/      operation intent, observation, reconciliation helpers
  lifecycle/    environment and job state machines (pure functions)
  broker/       Docker authority, runtime creation and inspection
  systemd/      parent slices and read-only cgroup and PSI inspection
  launcherclient/  Attach session, frame codec, launcher session epochs
  supervisor/   reverse gRPC endpoint, session registry, certificate authority
  storage/      backends, bindings, mount plans, quarantine
  network/      networks, IPAM, aliases, policy compiler
  admission/    capacity ledger, queues
  gateway/      route grants, gateway control
  backup/       whole-platform export and offline restore (M9)
launcher/       Rust crate for aic-launcher
proto/          launcher/v1, supervisor/v1, api/v1, backup/v1 (M9)
migrations/
lab/            Vagrantfile, provisioning scripts, pinned versions
scripts/        demo-mN.sh scripts
test/qualification/   gate tests that run in the lab VM
docs/qualification/   recorded gate results
```

## How each milestone is checked

Each milestone has three levels of evidence.

1. **Demo script.** `scripts/demo-mN.sh` runs the happy path with readable output. A person runs it and reads the result.
2. **Break-it tests.** Failpoints crash `aicd`, the launcher, or the sidecar at named boundaries, for example `AIC_FAILPOINT=after_docker_create`. The test then restarts the process and checks the recorded state.
3. **Gate tests.** Automated tests under `test/qualification/` run inside the lab VM. Each run writes `docs/qualification/<milestone>-<date>.md` with the commit, kernel, Docker, systemd, nftables, and Rust and Go versions, and the pass or fail result of each gate.

Exit rule for every milestone: gate tests pass on the pinned lab VM and the result file is committed. A design review or a written requirement is not a passing run.

## Milestones

### M0 — Lab and skeleton

**Goal:** a disposable, pinned test host and a repository that builds both languages.

**Build:**
- `lab/Vagrantfile` with a pinned Ubuntu box, pinned Docker Engine, cgroups v2, systemd cgroup driver, iptables-nft, and a second disk formatted XFS with project quotas enabled.
- `rustup target add x86_64-unknown-linux-musl` and a static launcher build that prints its version.
- `aicd` and `aic` that exchange a version call over a Unix socket.
- A `Makefile` with `build`, `test`, `lab-up`, `lab-test`, and CI for unit tests.

**Why a VM:** later milestones create systemd slices and rewrite firewall rules. A mistake on the development host can break its networking. ADR-0008 already requires an isolated qualified VM. The development host's root filesystem is ext4 and close to full, and FR-98 needs XFS project quotas.

**Check yourself:**
- `make lab-up`, then `vagrant ssh -c 'docker info'` shows the pinned versions, `CgroupDriver: systemd`, and `Cgroup Version: 2`.
- `file target/x86_64-unknown-linux-musl/release/aic-launcher` reports a statically linked executable.
- `aic version` prints the daemon version.

### M1 — Launcher spike

**Goal:** run the ADR-0006 gates before anything depends on Docker Attach. If a security, reconnection, or correctness gate fails, reopen ADR-0006 with the evidence.

**Prerequisite decision:** the launcher message schema and frame format, proposed in ADR-0010. Language selection is proposed in ADR-0009. Both ADRs are proposed, not accepted.

**Build:**
- Rust `aic-launcher`: PID 1 reaping, one active job slot, attempt deduplication, separate process group per job, pidfd tracking, `SIGTERM` then `SIGKILL` escalation, job output written to a bounded log file instead of the control stream.
- Go `internal/broker`: create the container, attach, demultiplex Docker frames, inspect, and remove. This is the only package that opens the Docker client.
- Go `internal/launcherclient`: decode launcher frames and hold the session epoch. It sees an `io.Reader` and an `io.Writer`, not the Docker client.
- A small Go driver command used only by the spike tests.

The lab run on 2026-11-27 recorded gates 1 through 9 as pass. The two gate 5 windows that need the execution journal were not run. The record is `docs/qualification/m1-2026-11-27.md`. It names a dirty worktree at 5ee8935, so this milestone is not closed.

**Concepts to learn:** PID 1 duties, process groups and sessions, pidfds, Docker stdio multiplexing, application-level session fencing.

**Check yourself:**
- The launcher starts as PID 1 in Alpine, Debian, and distroless images and keeps running with no client attached. (gate 1)
- Detach, reattach, and attach a second client at the same time. Stdin stays usable for the owning session, EOF from a dropped client does not stop the launcher, and the second client cannot take over the session. (gate 3)
- Launch `sleep 600`. `kill -9` the driver. Start a new driver. `INSPECT` shows the same attempt running, and `CANCEL` ends it. (ADR-0006 gate 2)
- Send the same `LAUNCH` twice with one `attempt_id`. `docker top` shows one `sleep`. (gate 4)
- Launch a script whose children ignore `SIGTERM`. Cancellation escalates and `docker top` is empty afterwards. A child that runs `setsid` to escape is reported as incomplete cleanup, not `CANCELED`. (gate 6)
- Run `yes` and cancel it. The cancel response arrives within a bounded time and memory stays bounded. (gate 8)
- From inside a job, try to write to the launcher's standard streams or find its control descriptors. Both fail. (gate 7)
- Restart Docker during a job. The result is conservative reconciliation, not a duplicate run and not an invented `STOPPED`. (gate 9)

**Exit:** ADR-0006 gates 1 through 9 recorded, or ADR-0006 reopened.

### M2 — Metadata store, state machines, and journal

**Goal:** durable desired state, lifecycle rules, operation journaling, and crash-recovery contracts that later milestones reuse. M2 does not execute workload containers or implement physical termination.

**Prerequisite decision:** ADR-0011, including its executable contract. An unlisted transition is rejected. Do not add a row the ADR does not record.

**Build:**
- SQLite setup that sets WAL, `synchronous=FULL`, and `foreign_keys=ON` on every connection and fails startup if a setting did not apply.
- Tables for workspaces, projects, environments, runtime instances, jobs, attempts, and operations, with composite same-project foreign keys. Logical environment identity stays separate from runtime identity and generation.
- `internal/lifecycle`: the ADR-0011 job and environment transitions as pure functions with table-driven tests. Unlisted events are rejected. No `RECOVERING` job state. Reconciliation status stays outside the job lifecycle.
- One managed-job slot per environment, enforced by the partial unique index on `PENDING`, `STARTING`, `RUNNING`, and `CANCELING`. The slot is released only when a terminal outcome is committed. No job queue.
- `internal/journal`: operation states `PENDING`, `EXECUTING`, `UNCERTAIN`, `SUCCEEDED`, `FAILED`, and `ABORTED`; scoped idempotency keys; SHA-256 fingerprints; separate attempt records; and a reconciliation interface. External adapters arrive in later milestones.
- `internal/store`: the SQLite settings, the composite foreign keys, the partial unique index, the idempotency unique key, `CHECK` constraints, and triggers that keep terminal outcomes and session epochs in place.

**Concepts to learn:** why invariants live in the database, idempotency keys, generation fencing, single-assignment terminal outcomes, desired state distinct from observed state.

**Check yourself:**
- `aic workspace create`, `aic project create`, and `aic env create` leave rows that are still present after a daemon restart.
- Insert a row by hand that links an environment to another project's record. The database rejects it.
- Concurrent submissions cannot reserve two active job slots.
- A matching idempotency fingerprint returns the original operation. A different fingerprint for the same scoped key is rejected.
- Lifecycle tests cover every permitted transition and every prohibited state and event. Duplicate and stale events leave state unchanged. A conflicting event preserves state and starts reconciliation.
- A unit test where a job exits successfully while a cancel is in progress records `SUCCEEDED`, and a later stale report does not change it.
- Timeout expiration alone does not record `TIMED_OUT`. An ambiguous launch does not relaunch the attempt.
- `LOST` is not committed unless all four ADR-0011 conditions hold.
- A stale session report does not replace a terminal result. A session epoch cannot decrease. A runtime generation cannot be reused.
- Intent is committed before execution authorization, and `EXECUTING` is committed before a controlled test effect. An `UNCERTAIN` operation is not blindly retried.
- `kill -9` a write loop, then `PRAGMA integrity_check` returns `ok`, and the committed rows still satisfy the invariants.

**Requirements covered:** FR-01 through FR-03, FR-09, FR-11, FR-13, FR-15, FR-22 data model, FR-25, FR-26, FR-27, FR-29, FR-54 and FR-108 journal shape, FR-61 configuration. The behavior record is ADR-0011. The lab run is `docs/qualification/m2-2026-11-30.md`. That record names a dirty worktree, so M2 is not closed.

### M3 — Environments and jobs without the sidecar

**Goal:** the first usable slice. Environments run `OFFLINE`, which is a valid V1 mode (FR-68), so this work is not replaced later. M3.1 through M3.4 are recorded decisions. They add no environment state and no job state. The lab gates passed on the pinned VM at 04f6efd with a clean worktree. The record is `docs/qualification/m3-2026-12-02.md`.

**Build:**
- Broker in `aicd`: create, start, stop, recreate, delete, and inspect labelled workload containers bound to environment ID and runtime generation. Docker `none` network. Plain Docker CPU, memory, and PID limits until M6. No image pull.
- Job submit, inspect, launcher-mediated log reads, and cancel. One managed job per environment.
- ADR-0002 shutdown order. The three durations come from daemon configuration.
- Reconciliation on `aicd` start from the journal, the stored termination record, and Docker inspection. `LOST` only after evidence is exhausted.

#### M3.1 — Grace periods and termination

The durations are daemon configuration, not constants in the lifecycle package, the launcher, or the schema. The lab configuration supplies 10 seconds for job cancellation, 15 seconds for runtime stop, and 5 seconds for forced-termination verification. Those are experimental lab values. They are not platform defaults. A daemon start that omits any of the three refuses to start and does not substitute the lab values.

Authorizing a termination persists the durations then in force and the deadlines computed from them. A restart of `aicd` resumes that record. A deadline expiring, or a signal being delivered, is not proof that the attempt or the runtime has stopped. The job and the environment stay in the non-terminal states the existing rules already use, and admission stays closed, until verification.

#### M3.2 — Runtime configuration

Desired configuration is stored on the environment: the requested image reference and explicit CPU, memory, and PID limits. Each runtime generation stores an immutable snapshot of that image reference, the resolved image ID, and the three limits. The image must already be local. The fingerprint of a request that admits or recreates a runtime covers the requested image reference and the three limits. The resolved image ID is an observation on the snapshot.

A change of desired configuration is applied only by recreation. Recreation keeps the environment ID and allocates a new generation. Start and stop of the current generation keep that generation and that snapshot.

#### M3.3 — Log retrieval

The launcher serves an attempt-specific read at a caller-supplied offset and a caller-supplied maximum length. Readers do not share a cursor. The reply reports the next offset, whether the attempt will write no further bytes, and whether output was discarded at `log_max_bytes`. `log_max_bytes` is required. Reaching it discards further output and does not block or terminate the job. `aic job logs -f` repeats the read. Long-term retention and reads from a stopped container are outside this milestone.

#### M3.4 — Environment identity

Environment names are unique within a project until deletion is verified. Verified deletion is desired `DELETED` and observed `ABSENT`. The environment ID is immutable and is what operations and recovery use. Recreation keeps that ID and allocates a new runtime generation. A name may be reused only after verified deletion, and the new row receives a new ID. The migration that adds the partial unique index checks existing rows first and fails, without rewriting them, if two unfinalized environments in one project share a name.

**Check yourself:**
- `aic env start web`, then `aic job run web -- sh -c 'for i in $(seq 100); do echo $i; sleep 1; done'`, then `aic job logs -f`. The follow flag repeats the offset read.
- `aic env stop web` during the job. The job reaches its terminal state before the container is removed.
- `kill -9 aicd` during the job and restart it. The job finishes `SUCCEEDED` and no second copy ran.
- Failpoint between launch dispatch and launch observation, with a job that appends one line to a file. After recovery the file has at most one line, and the job is reconciled or `LOST`.
- Submitting a second managed job while one runs is rejected.
- Starting `aicd` with any of the three durations unset fails. A lab run that uses 10 seconds, 15 seconds, and 5 seconds passes them in daemon configuration. Those numbers are not defaults in the lifecycle package or the launcher.
- `kill -9 aicd` after cancellation is authorized and before the outcome is verified. Restart resumes the stored durations and deadlines. The deadline expiring without a verified exit does not record `CANCELED`, `TIMED_OUT`, or observed `STOPPED`, and a new job is still rejected.
- A delivered `SIGTERM` or `SIGKILL`, with no reaped outcome, does not record `CANCELED`.
- A start without an explicit CPU, memory, or PID limit is rejected. A start whose image is not present locally is rejected and does not pull.
- The same idempotency key with a different image reference or a different limit conflicts.
- Stop, change the desired image or a limit, then start. The generation and the snapshot are unchanged. Recreate keeps the environment ID, allocates a new generation, and writes a new snapshot.
- Two log readers use different offsets and each sees the bytes from its own offset. After `log_max_bytes` is reached the job is still running, the read reports truncation, and further output is discarded. Omitting `log_max_bytes` is rejected. After the container is stopped, this milestone does not require the log to remain readable.
- A second environment with the same name in the same project is rejected. After verified deletion the name can be used by a new environment ID, and the deleted ID is not reused. Seeding two unfinalized rows with the same project and name, then applying the uniqueness migration, fails and leaves both rows in place.

**Implementation choices recorded in ADR-0011:**

- Daemon flags `--job-cancel-grace`, `--runtime-stop-grace`, and `--termination-verify`, as Go durations with no default. Stored as integer milliseconds. The lab scripts pass `10s`, `15s`, and `5s`.
- Deadlines are UTC RFC3339 values taken when termination is authorized. A deadline already past on restart advances to the next escalation step. A backward clock step only delays escalation. Expiry does not choose an outcome.
- Limits are `cpu_millis`, `memory_bytes`, and `pids`, each a positive integer. Docker receives `NanoCPUs = cpu_millis * 1000000`, `Memory`, and `PidsLimit`.
- A desired-configuration write while a generation exists is stored and unused until recreate.
- The job command is `jobs.launch_spec` plus `log_max_bytes`, both in the submit fingerprint. `--job-uid` and `--job-gid` are required daemon flags with no default. The lab uses `65534`.
- After the verification deadline with no verified outcome, record a recovery finding, stay non-terminal, keep admission closed, and inspect again after one verification duration.
- Environment names compare as stored text, with no case folding.
- One log read returns at most the caller's `max_bytes`, and never more than the existing 1 MiB frame payload limit minus the reply envelope.
- `ClientFrame.read_log` is field 15. `LauncherFrame.read_log_reply` is field 17. New `OperationRequest` fields start at field 8.

**Requirements covered:** FR-04 through FR-13, FR-16, FR-18, FR-25 through FR-27, FR-29 (control-plane restart part), FR-30 (container-level limits, as plain Docker limits).

### M4 — Sidecar, reverse gRPC, and the control network

**Prerequisite decision:** ADR-0012. The sidecar is the control presence for one runtime generation. It holds that generation's certificate and a supervisor session. Job launch, cancel, inspect, and log read stay on the launcher. The sidecar keeps no execution journal. The lab gates passed on the pinned VM at f155024 with a clean worktree. The record is `docs/qualification/m4-2026-12-02.md`.

**Build:**
- An internal certificate authority in `aicd` that issues a per-runtime certificate to each sidecar. Mutual TLS on the stream.
- A platform-owned control network that only sidecars and the broker endpoint use.
- Registration with environment, runtime instance, generation, supervisor instance, and protocol version. Durable session epochs. Stale-session rejection.
- Supervisor connectivity reported separately from workload state.
- Coordinated start, stop, and recreate of sidecar and workload.

**Check yourself:**
- `docker kill` the sidecar. The workload keeps running. `aic env status` shows the supervisor disconnected and the workload running.
- A sidecar with copied identifiers and no valid certificate is rejected.
- Open a second session for the same runtime. The older epoch's commands and reports are rejected.
- Search the workload filesystem, environment, and process list for sidecar credentials. Nothing is found.

**Requirements covered:** FR-19 through FR-24, FR-28, FR-29, ADR-0004 validation items, ADR-0005 validation items.

### Terminals

Interactive terminal sessions (FR-05) need a design first. Reconnect behavior is open in `ARCHITECTURE.MD`. Schedule the design after M4.

### M5 — Project storage

**Prerequisite decision:** ADR-0013. It records the M5 state tables, detach rule, revoke behavior, mount targets, host layout, import root, and anonymous Git clone. It does not supersede ADR-0007. The lab gates passed on the pinned VM at 8905a9a with a clean worktree. The record is `docs/qualification/m5-2026-12-03.md`.

M5 is two stages. M5a runs on the current Docker daemon. M5b enables `userns-remap`.

#### M5a — Host directories, bindings, and verified mounts

**Build:**
- Host-directory backend on the XFS disk with private staging, flush, no-replace rename publication, and identity verification before `READY`.
- Directory import from `--import-root` and standalone anonymous `git clone` into `SOURCE_TREE`. `DATA` resources.
- Bindings with the many-`READ_ONLY` or one-`EXCLUSIVE_RW` matrix checked in one serialized transaction.
- Deterministic mount plans, protected destinations, descriptor-relative path checks, post-create inspection before job admission.
- Writer fencing, revoke flow (`ACTIVE`, `REVOKING`, `DETACHED_VERIFIED`, `REMOVED`), and resource deletion through quarantine with a tombstone.
- File owner recorded as `--job-uid` and `--job-gid` while `--remap-user` is `none`.

**Check yourself:**
- Bind one resource `EXCLUSIVE_RW` to environment A. An `EXCLUSIVE_RW` binding to B is rejected. A `READ_ONLY` binding to B is also rejected.
- Make an uncommitted change and a local-only commit in the clone. Recreate A. Both survive.
- Delete A. The resource remains.
- A mount target of `/run/platform` is rejected. A symlink swapped into the source path is refused.
- Failpoints at commit, publication, Docker create, inspect, detach, quarantine, and partial purge each recover without an empty replacement resource.

**Requirements covered:** FR-33 through FR-51, FR-53 through FR-63, and the FR-66 cases other than clean-install restore. Clean-install restore stays with M9.

#### M5b — userns-remap and project identity

**Prerequisite:** the M5b addendum in ADR-0013. The lab remap user is `dockremap`. The container id range is daemon configuration: base `1` and count `65534`. Those numbers are experimental lab values.

**Build:**
- Docker `userns-remap` set to `default` in the lab provisioning file, with subordinate ids read from `/etc/subuid` and `/etc/subgid`.
- One container uid and gid allocated per project, passed on the launcher `Launch` message.
- `CHANGE_OWNER` for a resource created before remap, refused while a mount is still verified or unknown.
- The FR-52 compatibility gate on alpine, distroless, and debian, then a rerun of the M3 and M4 gates on the remapped daemon.

**Requirements covered:** FR-52 for the recorded image, project-identity, and bind-mount cases. The record does not call that a hostile-code sandbox.

### M6 — Resource enforcement, host capacity, and scheduling

M6 is in V1. The contract is ADR-0014. M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`. M8 is complete. The closing run is `docs/qualification/m8-2026-12-24.md`. M9a is complete. The closing run is `docs/qualification/m9a-2026-12-24.md`. M9b is in progress and open. The runner is `test/qualification/m9b.sh`. No file under `docs/qualification/` records a passing M9b run. No pool size, PSI threshold, or overcommit factor is compiled in. The first CPU overcommit experiment uses 1.0. A 4 GB workload pool is a lab fixture for one check, not a platform default.

**Build, in order:**

| Stage | Work |
| --- | --- |
| M6.1 | `internal/systemd` slices through `github.com/coreos/go-systemd/v22/dbus`, Docker `CgroupParent` from the internal project id, control and workload budgets, fail closed when cgroup v2 or the systemd cgroup driver is missing. |
| M6.2 | Capacity ledger, the allocation allow-list, idempotent reserve and release, startup reconciliation. |
| M6.3 | Read-only kernel verification before job admission, bound to the runtime generation. |
| M6.4 | Weighted dominant-resource fairness and strict per-project FIFO. No bypass and no aging. |
| M6.5 | When the launcher `Cancel` cannot finish, the broker stops that generation's workload container. No `docker exec` and no new sidecar channel. |
| M6.6 | PSI admission states `NORMAL`, `PRESSURED`, and `CRITICAL`, with hysteresis. |
| M6.7 | XFS project quotas on storage resources. Writable layers, images, container logs, temporary files, and shared metadata stay documented limitations. |
| M6.8 | The lab gates. The milestone is not complete when this row is written. |

**Check yourself:**
- `systemd-cgls` shows `platform.slice`, `platform-control.slice`, `platform-workload.slice`, and `platform-workload-<project-id>.slice`. The sidecar is under the control slice.
- With a 4 GB workload-pool fixture, two 2 GB environments start and a third waits as `WAITING_CAPACITY`.
- A fork bomb reaches the PID limit and `aic job cancel` still ends it, including when the launcher session is down.
- `memory.max` in the runtime cgroup matches the reservation.
- Two projects with different weights admit in the order the ADR-0014 formula specifies.
- A crash after the reservation commit does not create a second container and does not drop the charge.
- Filling the byte quota or the inode quota stops that write. Deleting the environment leaves the resource in place. The charge remains until purge and the XFS report agree.

**Requirements covered:** FR-17, FR-30, FR-93 through FR-107, gates VG-07, VG-08, VG-09, VG-10, VG-11, VG-13, and VG-14. The failpoints in ADR-0014 are the M6 part of VG-12.

### M7 — Networks, discovery, and firewall

M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`, on a clean tree at `90c6116`. The contract is ADR-0008 section 18. VG-05 is M8 and was not part of this close. The drift measurement, host reboot, unplanned interface reuse, and the probe cgroup match have no accepted record under `docs/qualification/`. Earlier records `docs/qualification/m7-gate-a-2026-12-10.md`, `docs/qualification/m7-gate-a2-2026-12-11.md`, and `docs/qualification/m7-2026-12-11.md` do not accept the gates.

**Built:**
- `NetworkResource`, `NetworkBinding`, `NetworkInstance`, and `NetworkAttachment` records. Subnet allocation from configured IPv4 pools with overlap checks. The prefix is operator configuration per pool. A `/26` is a lab illustration, not a compiled size.
- Docker user-defined bridges, membership at create, aliases through Docker embedded DNS. `INTERNAL` uses Docker's internal flag. An nft forward drop alone did not stop embedded-DNS leakage on the pinned guest.
- `aic-fw` with a bootstrap deny guard, a deterministic policy compiler, and `INTERNAL` and `INTERNET_ENABLED` profiles. Table names and hook priority stay unqualified.
- Service definitions, TCP reachability probes, and readiness checks. Probe timing is operator configuration.

**Check yourself:**
- An `INTERNAL` environment reaches a peer by alias and cannot reach `example.com`.
- A workload cannot reach host services, the bridge gateway, the control network, or another project's network.
- An `INTERNET_ENABLED` environment reaches TCP 443 and cannot reach TCP 22 or TCP 25.
- `nft list ruleset` shows the platform tables. The policy file matches what is applied.
- An external DNS query from an `INTERNAL` network does not leave the host, including a query that dockerd or the host resolver forwards.

**Requirements covered:** FR-67 through FR-80, FR-87 through FR-92, and the VG-01, VG-02, VG-03, VG-04, and VG-06 checks named in `docs/qualification/m7-2026-12-12.md`. VG-05 is M8. The VG-06 drift limits are recorded. The harness is `test/qualification/m9b/drift-time.sh`. No file under `docs/qualification/` records an accepted measurement.

### M8 — Exposure gateway

**Build:**
- `aic-gateway` running as its own unprivileged identity, bound to `127.0.0.1` only.
- Listener reservations, route grants from the broker, gateway session epochs, draining and emergency revocation.

**Check yourself:**
- `aic expose web 3000` returns a port. `curl 127.0.0.1:<port>` reaches the service. `ss -ltnp` shows only a loopback bind.
- Recreate the environment with a connection open. The connection drains or closes and is never forwarded to another endpoint.
- Kill the gateway. The workload keeps running and the listener is reacquired on restart.
- Occupy the reserved port with another process before the gateway restarts. The exposure reports `PORT_CONFLICT`.

**Requirements covered:** FR-81 through FR-86, gate VG-05.

M8 is complete. The closing run is `docs/qualification/m8-2026-12-24.md`, on a clean tree at `bc49eeb`. The stronger FR-84 no-misdelivery claim is not accepted.

### M9 — Backup, restore, and full qualification

**Prerequisite decision:** ADR-0015. M9a is complete. The closing run is `docs/qualification/m9a-2026-12-24.md`. M9 has two stages, and it is complete when both have a passing record on a clean commit.

#### M9a — Backup and restore

**Build:**
- `aic backup create`, `list`, and `get`. A durable maintenance barrier, the quiet check, an SQLite Online Backup API copy, a payload copy including Git state, and a manifest with checksums.
- `aicd restore` into a clean installation, and the first start that creates a new certificate authority and checks the new host before admission.

**Check yourself:**
- Export, move the export off the VM, destroy the VM, create a new one, restore. File and Git checksums match. Every environment is stopped. Old sidecar certificates are rejected.
- `kill -9 aicd` during an export. After restart the export is `FAILED`, the platform accepts work, and a fresh export succeeds.
- Restore with a waiting job in the export. The job is `CANCELED` and its command did not run.
- The gates are BR-01 through BR-10 in ADR-0015.

#### M9b — Full qualification

**Run:**
- Every gate in ADR-0006, ADR-0007 (FR-66), and ADR-0008 (FR-111) on one pinned VM configuration and one clean commit.
- The checks no record has accepted, as listed in ADR-0015 D9.

M9b is in progress and open. The runner is `test/qualification/m9b.sh`. No file under `docs/qualification/` records a passing M9b run. ADR-0008 section 18.7 records the drift inspection settings that can meet the 10-second detection limit. The VG-06 harness is `test/qualification/m9b/drift-time.sh`. No file under `docs/qualification/` records an accepted measurement.

**Requirements covered:** FR-64, FR-65 except selective import, FR-109, VG-12, VG-14.

## Open items that block specific milestones

| Item | Blocks | Source |
| --- | --- | --- |
| Certificate renewal within a generation, and authority rotation | After the M4 issuance recorded in ADR-0012 | ADR-0004, ADR-0012 |
| Terminal session model and reconnect | After M4 | `ARCHITECTURE.MD` |
| Host reboot across Docker socket activation, unplanned interface reuse, and the measured cgroupv2 probe match | A claim that those passed | Level 3 is the lab fixture for `/platform.slice/platform-control.slice/aicd.service`. It is not compiled in. The M7 record did not reboot the guest. No file under `docs/qualification/` records those later checks. |
| The VG-06 drift measurement | A claim that the window passed | ADR-0008 section 18.6 records 10 seconds to detect, 15 seconds from the change to contain, and 60 seconds after containment to recover. The harness is `test/qualification/m9b/drift-time.sh`. No file under `docs/qualification/` records an accepted measurement. |
| Live profile restriction, an ICMP type list, and probe timing | Still unqualified | The internal-network DNS check is in the M7 record. `INTERNET_ENABLED` resolver confinement, live restriction, and an ICMP allow-list were not accepted. |
| Subnet prefix, port pool, and exposure drain deadline | Compiling any of them | The prefix stays per-pool operator configuration. The port pool and drain deadline are required daemon configuration. The lab fixture is 20000–29999 and 10 seconds. VG-05 is recorded in `docs/qualification/m8-2026-12-24.md`. |
| M6 numeric configuration (pool sizes, `memory.low`, `cpu.weight`, PSI thresholds) | Compiling a default | FR-101, FR-105. The policy is decided. The numbers stay daemon configuration. `internal/systemd` and `github.com/coreos/go-systemd/v22/dbus` are the resolved D-Bus placement. |
| Launcher heartbeat and reconnect | Not an open launcher item. `aicd` opens a fresh launcher connection for each operation. The sidecar session is separate; `--sidecar-redial` is required daemon configuration. | ADR-0010, ADR-0012 |
| Log retention, and retrieval from a stopped container | Any work that keeps logs after the launcher exits | ADR-0010 |
| Encryption scheme for an untrusted backup destination | Exporting to a destination the operator does not trust | ADR-0015 |
| Drift detection faster than the 30-second lab reconcile period | Already decided in ADR-0008 section 18.7. The remaining block is an accepted VG-06 record. | ADR-0008 section 18.6 and 18.7 |

## Scope note

The requirements contain 111 functional requirements. M3 is the first slice that is usable day to day. M6 is in V1 and its gates are recorded in `docs/qualification/m6-2026-12-10.md`. M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`. Writing ADR-0008 section 17 did not complete it. M8 is complete. The closing run is `docs/qualification/m8-2026-12-24.md`. The stronger FR-84 no-misdelivery claim is not accepted. The VG-06 harness is `test/qualification/m9b/drift-time.sh`. No file under `docs/qualification/` records an accepted measurement. M9a is complete. The closing run is `docs/qualification/m9a-2026-12-24.md`. M9b is in progress and open. No file under `docs/qualification/` records a passing M9b run. M6 is not complete when ADR-0014 is accepted.

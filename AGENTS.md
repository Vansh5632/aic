# AIC agent guide

## What this is

AIC is a single-host Linux platform. Project-owned durable data stays separate from replaceable execution environments. A job is one tracked, bounded command inside an environment.

The repository builds `aicd`, `aic`, and a static `aic-launcher`. Qualification records through M9b and the merged-feature run are under `docs/qualification/`. Milestones M0 through M9 are build stages in `docs/implementation-roadmap.md`. M1 implements the launcher protocol proposed in ADR-0010. ADR-0006 gates 1 through 9 were run on the lab VM and recorded in `docs/qualification/m1-2026-11-27.md`. The two gate 5 windows that need the execution journal passed in `docs/qualification/m9b-2026-12-29.md`. The M1 record names a dirty worktree at 5ee8935. The M9b run repeats gates 1 through 9 on a clean commit.

## Which document wins

- **Behavior.** `REQUIREMENTS.MD`. A **V1 invariant** means the platform must enforce it. **V1 direction** means the mechanism is selected and still unproven. **Deferred** means out of scope. A requirement that names a pending mechanism is not a test that has already passed.
- **Decision and status.** The ADR named by `ARCHITECTURE.MD`. The status line on that ADR is the status. ADR-0008 is proposed for acceptance. The M7 guest checks are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim is not accepted. The VG-06 drift limits are recorded in ADR-0008 section 18.6. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. The M9a guest checks are recorded in `docs/qualification/m9a-2026-12-24.md`. That run closes M9a.
- **Picture and open list.** `ARCHITECTURE.MD`, section "Accepted direction and open decisions".
- **Build order, languages, and directories.** `docs/implementation-roadmap.md`, as a working plan.
- **Purpose and non-goals.** `PROJECT_VISION.MD`.

When the roadmap and an ADR disagree, the ADR and the requirements win for behavior. The roadmap may still decide file layout and milestone order. Stop and ask when a change would require picking an open decision. Leave the conflict unresolved in code.

Go for orchestration and Rust for `aic-launcher` are proposed in ADR-0009. Describe them as the proposed selection. ADR-0009 is not yet accepted.

ADR-0015 is accepted for the M9 backup and restore decisions. M9a is implemented. The qualification run is `docs/qualification/m9a-2026-12-24.md`. M9b is complete. The closing run is `docs/qualification/m9b-2026-12-29.md`. The merged-feature full run is `docs/qualification/features-2026-12-29.md`.

ADR-0011 is accepted, including its executable contract. An unlisted transition is rejected. The lab run is `docs/qualification/m2-2026-11-30.md`. That record names a dirty worktree, so M2 is not closed.

## Read before editing

- `PROJECT_VISION.MD` — purpose and deferred product scope
- `ARCHITECTURE.MD` — model, authority boundaries, non-guarantees, open decisions
- `REQUIREMENTS.MD` — FR-01 through FR-111
- `docs/adr/0001-environments-and-jobs.md` through `docs/adr/0019-install-and-upgrade.md`
- `docs/implementation-roadmap.md` — M0 through M9, the journal pattern, and the directory layout

## Repository shape

This is the only layout to create. `internal/api` and `internal/buildinfo` already exist: they are the M0 control API and the link-stamped build identity.

```text
cmd/
  aicd/  aic/  aic-sidecar/  aic-gateway/  aic-fw/
internal/
  store/          SQLite connection, migrations, generated queries
  journal/        operation intent, observation, reconciliation
  lifecycle/      environment and job state machines (pure functions)
  broker/         Docker authority, runtime creation and inspection
  systemd/       parent slices and read-only cgroup and PSI inspection
  launcherclient/ Attach session, frame codec, launcher session epochs
  supervisor/     reverse gRPC endpoint, session registry, certificate authority
  storage/        backends, bindings, mount plans, quarantine
  network/        networks, IPAM, aliases, policy compiler
  admission/      capacity ledger, queues
  gateway/        route grants, gateway control
  backup/         whole-platform export and offline restore
  api/            gRPC handlers for the CLI (M0)
  buildinfo/      version strings stamped at link time (M0)
launcher/         Rust crate for aic-launcher
proto/            launcher/v1, supervisor/v1, gateway/v1, api/v1, backup/v1
migrations/
lab/              Vagrantfile, provisioning, pinned versions
install/          production installer, units, and configuration templates
scripts/          demo-mN.sh
test/qualification/
docs/qualification/
```

## Package rules

- One program per `cmd/` directory. Shared code lives in `internal/` and is imported only by this repository.
- `cmd/aicd` is the composition root. It owns the Unix socket, constructs the concrete types, and runs the process lifetime. It does not decide whether a job may start.
- `internal/lifecycle` is pure state transitions. It does not import Docker, SQLite, systemd, or nftables.
- `internal/broker` is the only package that opens the Docker client. The sidecar, launcher, gateway, and CLI do not.
- `internal/systemd` is the only package that opens the systemd D-Bus connection. It uses `github.com/coreos/go-systemd/v22/dbus`. The journal describes the slice effect and does not open D-Bus.
- `internal/store` owns the SQLite connection, migrations, and sqlc output. Callers do not open their own database.
- `proto/` is the only schema source. Go and Rust generate from it. Hand-copied message structs are rejected. The gateway control schema is `proto/gateway/v1`.
- A new top-level directory needs a reason that matches an ADR. Do not add `pkg/`, a second RPC stack, or an ORM.

## External-effect order

Every Docker, systemd, filesystem, nftables, and gateway change follows the same order, from ADR-0007 and ADR-0008:

1. Commit a durable operation with a stable ID, an idempotency key, a request fingerprint, and the expected generations.
2. Perform the external effect. No database transaction stays open across it.
3. Inspect the real outcome and record the observation.
4. On restart or an ambiguous result, reconcile by identity and generation, then resume or block.

A missing observation is not proof that the effect did not happen. Create, delete, and job launch are not retried blindly.

## Invariant refusals

Reject a change that breaks any of these. The requirement text in `REQUIREMENTS.MD` is the full contract.

- **FR-07, FR-33.** Deleting or recreating an environment leaves project-owned storage in place. A `StorageResource` has one immutable owning project. A deleted resource identity is not reused.
- **FR-34, FR-35, FR-36.** An environment reaches storage only through an explicit `StorageBinding` of `READ_ONLY` or `EXCLUSIVE_RW`. The database enforces the same-project rule with foreign keys. Many readers, or one writer, never both. A Go check alone does not satisfy this.
- **FR-41.** Deleting or updating a reservation row does not revoke a mount a runtime can still use.
- **FR-42, FR-50.** Only the broker resolves a backend to a host path and creates the mount. A caller-supplied host path or Docker volume name is rejected.
- **FR-45, FR-47.** `MountInstance` is what a runtime generation was observed to have. Desired bindings are not that observation. `UNKNOWN` counts as a potential writer.
- **FR-23.** Supervisor credentials and control state stay in that environment's sidecar. The workload does not receive them by mount, environment variable, log, or any other platform path.
- **FR-22.** One authoritative control session per runtime. A stale session epoch does not change job or environment state.
- **FR-13, FR-14.** One managed-job slot per environment, including a pending job and a job held for unresolved recovery. There is no V1 queue. The job inherits that environment's mounts, network, and budget. It does not get its own container, cgroup, or second allocation.
- **FR-25.** The same attempt does not start a second process. When the platform cannot tell whether the attempt ran, the command stays unrepeated.
- **FR-26.** `CANCELED` is recorded only after verified cancellation-induced termination or verified prevention of launch. A natural completion supported by evidence stays `SUCCEEDED` or `FAILED`. `TIMED_OUT` requires verified timeout-induced termination or verified prevention. Timeout expiration alone does not establish `TIMED_OUT`. An unlisted job event is rejected.
- **FR-28, FR-29.** Sidecar exit does not by itself stop the workload. Loss of the control connection does not by itself fail a job that is still running, and it does not authorize a new attempt.

## Claims to leave unwritten

- **FR-32.** V1 is owner-operated isolation. It is not a sandbox for deliberately hostile code, and it is not multi-tenant or kernel-level isolation.
- **FR-18, FR-31.** Live process memory and undeclared container writable-layer data are outside the durability guarantee.
- A verification gate in ADR-0006, ADR-0007, or ADR-0008 is unrun until a file under `docs/qualification/` records that run. ADR-0006 gates 1 through 9 are recorded in `docs/qualification/m1-2026-11-27.md`. The M6 cgroup and admission gates are recorded in `docs/qualification/m6-2026-12-10.md`. The M7 guest checks are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim is not accepted. The VG-06 drift limits are recorded in ADR-0008 section 18.6. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. The M9a guest checks are recorded in `docs/qualification/m9a-2026-12-24.md`. That run closes M9a. The M5 storage and `userns-remap` identity gates are recorded in `docs/qualification/m5-2026-12-03.md`. The two gate 5 windows that need the execution journal passed in `docs/qualification/m9b-2026-12-29.md`. The merged-feature full run is `docs/qualification/features-2026-12-29.md`.
- Subnet prefix length stays per-pool operator configuration. The port pool and the exposure drain deadline are required daemon configuration. The lab fixture is ports 20000 through 29999 and a drain deadline of 10 seconds. Those values are not compiled defaults. M6 pool sizes, `memory.low`, `cpu.weight`, and PSI thresholds are required daemon configuration and are not compiled defaults. The first CPU overcommit experiment is 1.0. Scheduler bypass and aging are deferred.
- The three ADR-0002 termination durations are daemon configuration. The lab values of 10 seconds, 15 seconds, and 5 seconds are experimental and are not compiled in as platform defaults. A deadline or a delivered signal is not proof of termination.

## Open decisions that stop implementation

The full list is "Open, and not part of a closed decision" in `ARCHITECTURE.MD` and "Open items that block specific milestones" in `docs/implementation-roadmap.md`. These items block code until a design decision exists:

| Item | Blocks |
| --- | --- |
| Authority rotation | After the M4 issuance recorded in `docs/qualification/m4-2026-12-02.md`. In-place renewal of a generation certificate is ADR-0017. |
| Boot ordering across a Docker socket activation | A claim that it passed. Host reboot passed in `docs/qualification/m9b-2026-12-29.md`, and no check there starts Docker through its socket at boot. |
| Compiling a subnet prefix, a port pool, or a drain deadline | The lab fixture may supply them. The binary may not. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. |
| Compiling an M6 pool size, `memory.low`, `cpu.weight`, or PSI threshold | Any M6 change that needs a number the operator did not set |
| Launcher heartbeat and reconnect | Not an open launcher item. `aicd` opens a fresh launcher connection for each operation. The sidecar session is separate and long-lived. `--sidecar-redial` is required daemon configuration. |
| Host-side log retention after the container is removed | Any work that keeps logs after that container is gone. Retrieval while the container still exists is ADR-0018. |

When a task needs one of these, write the design note or ask. Do not invent the schema, the timeout, or the constant in an implementation change.

## How design changes

A behavior change updates the requirement and the ADR in the same change as the code. A new decision becomes the next ADR. Edit an accepted ADR to match code only when the task asks for that design change.

Supersession is explicit. ADR-0003's in-container placement is already superseded. ADR-0011 supersedes ADR-0003's Phase 1.2 lifecycle authority for the paths it records, and it supersedes ADR-0002's rejection of a conflicting environment start, stop, or delete while a mutation is active. ADR-0002's shutdown order remains. Its three termination durations are daemon configuration, and the lab values are not platform defaults. ADR-0014 supersedes the runtime-only cgroup sentences in ADR-0005 and ADR-0006, and it supersedes the ADR-0008 round-robin scheduler, the 1.5 overcommit hypothesis as the value under test, and the pressure name `CONSTRAINED`. The launcher, sidecar placement, storage ownership, and the ADR-0011 environment and job transitions stay in force. ADR-0008's exposure and fencing steps remain a proposed refinement of ADR-0002, not an approved replacement.

## Evidence

`make test` runs `buf lint`, `go test ./...`, `cargo test`, and the static-link check for the launcher. That is the unit-test bar.

A milestone is finished only when its gate tests have run on the pinned lab VM and the result file is committed under `docs/qualification/`. The file names the commit, kernel, Docker, systemd, nftables, and Rust and Go versions, and the pass or fail result of each gate. Demo scripts in `scripts/demo-mN.sh` show the happy path. Failpoints crash a process at a named boundary (`AIC_FAILPOINT`, for example `after_docker_create`); the restarted process must reconcile. A design review does not mark a roadmap box complete.

Apply nftables rules and systemd slices on the lab VM. The development host is the wrong place for those effects.

## Code conventions

- Go for orchestration and infrastructure programs. Rust only in `launcher/`.
- Launcher builds are static `x86_64-unknown-linux-musl`, synchronous, with no async runtime. Add `aarch64-unknown-linux-musl` only if an arm64 host is in scope.
- SQLite through `mattn/go-sqlite3`: WAL, `synchronous=FULL`, foreign keys on every connection. SQL is handwritten and generated with sqlc. No ORM.
- gRPC and Protocol Buffers, with `buf` for lint and breaking-change checks.
- CLI through cobra.
- Firewall rule files are applied with `nft -f` as one transaction.
- CGO is allowed in `aicd` only, because of the SQLite driver. Sidecar and gateway builds use `CGO_ENABLED=0`.
- A test that protects an invariant names the FR or NET ID in the test name.
- Qualification tests live in `test/qualification/` and run inside the lab VM.

## SOLID, as dependency rules

Each package changes for one reason:

| Package or program | Reason it changes |
| --- | --- |
| `internal/lifecycle` | Pure environment and job transitions, event classification, and default-deny |
| `internal/journal` | Operation lifecycle, idempotency policy, attempt records, and reconciliation |
| `internal/store` | SQLite connection, migrations, constraints, and sqlc queries |
| `internal/broker` | Docker create, inspect, attach, and remove |
| `internal/systemd` | Parent slices, and read-only cgroup and PSI inspection |
| `internal/storage` | Backends, bindings, and mount plans |
| `internal/network` | Networks, addresses, aliases, and firewall policy text |
| `internal/admission` | The capacity ledger and queues |
| `internal/supervisor` | The reverse gRPC session and its epoch |
| `internal/gateway` | Route grants and loopback forwarding |
| `internal/backup` | Whole-platform export, restore, and the manifest |
| `cmd/aic-fw` | Applying, inspecting, and removing nftables rules |
| `launcher/` | PID 1: reaping, credentials, and the one job process group |
| `cmd/aic` | Parsing user commands and printing results |
| `internal/api` | Translating service results into gRPC status |
| `internal/buildinfo` | Version strings stamped at link time |

A second reason to change means a new package along this boundary. `aicd` stays one process. The control plane, admission, storage, network control, and the broker may share it.

Import direction:

```text
cmd/aicd
  -> api, admission, supervisor, systemd
      -> lifecycle, journal
          -> store, broker, storage, network
```

`lifecycle` imports none of `store`, the Docker client, systemd, or nftables. `journal` defines the effect it needs. `broker` performs the Docker effect. `store` performs the database effect. Handlers in `internal/api` translate. They do not open SQLite, Docker, or nftables.

Extension points that already exist in the ADRs:

- A new storage backend is a new adapter behind the backend boundary. Mount verification, generation checks, and the journal sequence stay as they are.
- A new protocol version is a new `proto/.../vN` package.

A second firewall backend or a second container runtime becomes an extension point when a qualification gate rejects the current one and an ADR says so. The M7 record ran iptables-nft plus platform nftables. `DOCKER-USER` alone and Docker's native nftables backend were not that run.

Callers declare interfaces of one to three methods, at a trust boundary or where a test must substitute a failure outcome. A single concrete type with no substitute stays a concrete type. The three protobuf trees are the process edges: `proto/api/v1` for the CLI, `proto/supervisor/v1` for the sidecar, and `proto/launcher/v1` for the launcher. A launcher message does not go in the public API. The sidecar service does not gain a method that creates containers.

A test double returns the same terminal outcomes as the real driver, including `UNKNOWN`, conflict, and refusal to repeat an ambiguous create or delete. A fake that returns success without an inspection is not a valid substitute.

`internal/buildinfo` currently exposes mutable `Version` and `Commit` variables, and `internal/api/server_test.go` assigns them. The next change to that API passes a value with those two strings into `Server` from `main`. Leave the variables in place until that change.

## Working rules

Change only what the task needs. Deferred items in `ARCHITECTURE.MD` stay deferred, including a service mesh, a second container runtime, per-job cgroups, public exposure, and IPv6 managed networking. Commit, open a pull request, or write an ADR only when the task says so. Extend an existing package before adding a new one. When a file takes on a second responsibility from the table above, split it along that boundary.

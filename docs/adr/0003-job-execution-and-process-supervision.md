# ADR-0003 — Job Execution & Process Supervision

**Status:** Proposed — feasibility experiments pending. The in-container placement recommendation is superseded by ADR-0005.  
**Scope:** V1, single-node, self-hosted persistent workspace and execution platform  
**Depends on:** Phase 1.1 (first-class jobs inside long-lived environments); Phase 1.2 (graceful job cancellation before environment stop)  
**Superseded in part by:** [ADR-0005](0005-protected-sidecar-supervision.md) (placement and privilege). Communication direction: [ADR-0004](0004-supervisor-communication.md).

## Supersession

ADR-0005 supersedes the **in-container supervisor placement** recommended in §5 and §14. The protected supervisor runs in its own sidecar, beside a separate workload container. Privileged runtime operations belong to the execution worker/broker. Supervisor-to-worker communication follows the reverse gRPC direction accepted in ADR-0004.

These requirements remain in force:

- A job is a first-class child of one environment, with at most one active managed job in V1.
- Each attempt has a stable identity. Handling a known attempt again must not knowingly start a second process for that attempt.
- Cancellation is complete only when termination is observed. A terminal outcome is recorded once and is not overwritten by a stale report.
- An ambiguous launch is reconciled from evidence and is not automatically executed again.
- Environment stop still cancels the active managed job before stopping the runtime. Under ADR-0005 that stop covers both the workload container and the sidecar.

§4 keeps the original alternatives and the assessment made when this ADR was written. §5, the process-creation steps in §6, the shared-failure-domain paragraph in §10, §12, and §14 keep their original text. The notices on those sections say what later ADRs changed.

## 1. Context and purpose

Define how managed jobs are launched, observed, canceled, and recovered inside long-lived execution environments. This document is a **pre-implementation design proposal**, not a claim that the chosen mechanism has been validated.

The platform is an open-source **engineering project**, not a commercial product. We optimize for correctness, explainable trade-offs, failure handling, and experimentally verified guarantees.

## 2. Previously agreed invariants

- A project can have multiple independently controlled execution environments.
- An environment is a reusable logical execution context; its runtime instance may be replaced.
- A **Job** is a first-class tracked child of an environment, distinct from a terminal session.
- V1 allows at most **one active managed job per environment**.
- Jobs inherit the environment's runtime, filesystem mounts, networking, and resource envelope.
- A job finishing does not automatically stop its environment.
- When an environment is stopped, new job admission closes, the active job is gracefully canceled, and the runtime is stopped only afterward (with forced termination as a fallback).
- Explicitly project-owned durable files survive environment runtime replacement.
- Terminal job results must be based on observed evidence; submitting a cancellation request does not prove cancellation succeeded.
- Arbitrary commands do **not** have an exactly-once execution guarantee in V1, and ambiguous attempts are not automatically retried.

## 3. The engineering problem

Executing a command is not equivalent to supervising it. For a command such as `npm test`, the system must determine:

1. Whether the command was launched, and under which unique execution attempt.
2. Whether it is still executing, including relevant child processes.
3. How to stream logs independently of the submitting browser connection.
4. How to capture a trustworthy exit result.
5. How to signal and eventually force termination of its managed process scope.
6. How to continue observing execution if the control plane or worker disconnects.
7. How to avoid blindly re-running a command after an uncertain launch.

The exact scope of child-process containment needs experimental validation; POSIX process groups alone are not an adversarial isolation boundary.

## 4. Approaches considered

| Approach | Benefits | Limitations | Current assessment |
|---|---|---|---|
| **A. Direct Docker Exec** | Minimal custom infrastructure; supports command execution and output streaming | Durable job completion evidence, process-tree cancellation, disconnected execution, and recovery require extra mechanisms | **Baseline prototype** |
| **B. Host-side supervisor** | Centralized control without a mandatory per-container service | Complicated namespace/PID mapping, process identity, privilege boundary, and runtime coupling | Alternative; not preferred for V1 |
| **C. In-container job supervisor** | Stable execution IDs; explicit job management, signaling, and observable results | Requires an extra process, protocol, security boundary, and recovery journal | **Preferred candidate for experimentation** |

A minimal init process such as Tini is not a substitute for a job supervisor: reaping zombies and forwarding signals do not inherently provide job state, logs, attempt identities, or persistent result records.

## 5. Proposed V1 architecture

> **Placement notice.** The diagram and the "In-container supervisor" row below are the original proposal. ADR-0005 moves those supervisor duties into a protected sidecar beside a separate workload container, and it leaves privileged runtime operations with the worker/broker. The diagram stays so the earlier reasoning remains readable.

```text
User / CLI / UI
      |
      v
Control plane / API -----> Metadata database
      |                     (durable intent and observed evidence)
      v
Execution worker
      |  runtime lifecycle / narrow supervisor protocol
      v
Runtime provider (Docker candidate)
      |
      v
Long-lived environment runtime
  ├── Job supervisor (proposed)
  │   ├── Managed job [at most one active]
  │   │   └── Child processes
  │   ├── Process signaling / exit observation
  │   ├── Output collection
  │   └── Execution attempt journal (durability to validate)
  └── Interactive terminals (separate session model)
```

### Component responsibilities

| Component | Responsibility |
|---|---|
| Control plane | Authenticate requests, own durable job/environment metadata, enforce admission policy, reconcile state |
| Execution worker | Own runtime actions and communicate through a narrowly scoped supervisor interface |
| Runtime provider | Create, start, inspect, stop, and remove runtime instances |
| In-container supervisor | Launch jobs, identify active attempts, signal processes, observe exits, collect logs, provide execution evidence |
| Storage manager | Own durable paths and mounts; distinct from job runtime state |

The control plane is authoritative for **user-visible state**, while the supervisor provides the **underlying execution evidence**. The supervisor is not responsible for project ownership, user authorization, or global scheduling.

## 6. Job execution protocol (conceptual)

> **Process-creation notice.** The steps below are the original proposal, in which the supervisor created the workload process. ADR-0005 leaves the launch path undecided. The attempt-identity rules still apply on whichever path is chosen: a repeated attempt ID must not knowingly start a second process, acceptance is distinct from launch and from exit, and an ambiguous launch is reconciled from evidence rather than executed again.

1. API validates that the environment admits jobs and that no conflicting managed job is active.
2. API persistently creates a `PENDING` job, including a stable `job_id`.
3. Worker claims an execution and assigns an `attempt_id`, bound to `environment_id` and `runtime_generation`.
4. Worker sends `Start(job_id, attempt_id, command, cwd, environment overrides, timeout)` to the supervisor.
5. Supervisor checks whether the attempt is known; a repeat request must **not knowingly spawn a second process**.
6. Supervisor records launch intent, attempts process creation, and returns its execution identity and observed state.
7. Worker publishes `STARTING` / `RUNNING` observations to the control plane.
8. Supervisor captures process exit evidence and output; control plane commits `SUCCEEDED`, `FAILED`, or another supported terminal state exactly once.

**Identity fields:** `project_id`, `environment_id`, `runtime_generation`, `job_id`, `attempt_id`, and, where relevant, a worker fencing epoch.

### Important guarantee boundaries

- Re-sending the *same attempt ID* should be idempotent whenever evidence survives.
- A crash can occur between process creation and durable observation. This ambiguity cannot be eliminated by a simple database transaction.
- V1 does not promise exactly-once arbitrary command execution.
- If it cannot prove whether an attempt ran, the platform must not automatically re-execute it.
- The recovery design must distinguish *unknown, still investigating* from terminal `LOST`.

## 7. Job and terminal separation

| Workload | Lifecycle owner | Recorded information |
|---|---|---|
| Managed job (`npm test`, `go build`) | Job supervisor + control plane | Attempt ID, status, timestamps, exit status, output |
| Interactive shell | Terminal/session manager | Session connection and stream state; exact reconnect policy remains open |
| Process manually launched from shell | Operating system/runtime, not automatically a Job | Runtime visibility only, unless later promoted to managed service |
| Managed service with restart policy | **Out of V1 scope** | Future design |

A user disconnecting from the UI must not automatically end a managed job. However, reconnectable terminal sessions and unmanaged background-process durability are **not promised** by this design.

## 8. Cancellation and process containment

### Proposed cancellation sequence

1. Persist cancellation intent; transition a nonterminal running job toward `CANCELING`.
2. Supervisor identifies the current attempt and its tracked process scope.
3. Send a graceful termination signal (e.g., `SIGTERM`) to that scope.
4. Wait until the configured job grace deadline, gathering exit evidence.
5. If needed, escalate to forced termination (e.g., `SIGKILL`) and verify that execution has ended.
6. Publish the observed outcome, preserving whether normal completion raced with the cancellation request.
7. If environment shutdown was requested, stop its remaining runtime processes separately, then inspect runtime status before committing `STOPPED`.

### Process model alternatives for experiments

- **Dedicated process group:** Simpler implementation and group signaling, but descendants may escape by creating new sessions/groups.
- **Dedicated cgroup:** Stronger membership/termination model, but requires investigating nested cgroup access, privileges, and compatibility with selected container configuration.
- **Container-level fallback:** Stops all processes in the environment, but cannot be used as the standard way to cancel one job while keeping the environment running.

**Do not claim complete process-tree cancellation** before the experiments establish the supported process model and documented limits.

## 9. State interaction

Job states discussed for V1:

```text
PENDING -> STARTING -> RUNNING -> SUCCEEDED | FAILED
                  \       \
                   \       -> CANCELING -> CANCELED | SUCCEEDED | FAILED
                    -> LOST  (only after recovery evidence is exhausted)
RUNNING -> TIMED_OUT (termination must be verified)
```

The authoritative lifecycle specification remains Phase 1.2. The central rule is that a `CANCELING` request can race with natural completion; a terminal result requires trustworthy evidence and cannot be overwritten by stale events.

> **Runtime-stop notice.** Phase 1.2 remains the proposed state-machine detail, including the completion-versus-cancel race. ADR-0005 applies that stop to both the workload container and the sidecar. The three termination durations are daemon configuration, recorded in ADR-0002. The lab values are experimental and are not platform defaults. A deadline or a delivered signal is not proof of termination.

Environment desired states: `RUNNING`, `STOPPED`, `DELETED`. Stop admission must close atomically with persisting `STOPPED` intent. An environment reaches observed `STOPPED` only after runtime inspection confirms it is stopped.

## 10. Failure and recovery semantics

> **Reading the supervisor-crash row.** That row matched the in-container proposal, where supervisor failure was treated as a runtime-level failure. ADR-0005 separates the two components: sidecar exit leaves the workload container running, and the worker inspects and reconciles or terminates the workload. The row is unchanged as a record of the earlier proposal.

| Failure | Expected behavior | Open verification |
|---|---|---|
| API/control plane crashes | Runtime and supervisor may continue; reload intent and inspect execution on restart | Durable state and reconciliation |
| Execution worker crashes | Supervisor may continue job; new worker reconnects to same attempt | Transport reconnection, journal reads |
| Supervisor crashes | Treat as runtime-level failure for V1; do not assume safe reattachment to surviving job processes | Whether supervisor failure can reliably bring runtime to a known state |
| Runtime/container crashes | Processes terminate; recover any trusted output and exit evidence; otherwise classify outcome `LOST` | Result durability and log survival |
| Host reboots | No live processes survive; reconcile environments and job attempts against durable records | Boot ordering and runtime restart policies |
| Docker/runtime unavailable | Preserve desired intent; observed runtime state is `UNKNOWN`, not `STOPPED` | Retry and backoff policy |
| Worker sends delayed result | Reject stale results based on attempt identity/generation/epoch | Fencing behavior |

**Recovery invariant:** Never turn an unknown launch result into an automatic retry of a potentially side-effecting command.

### Supervisor-crash policy proposed for V1

> **Failure-domain notice.** The next paragraph assumed the supervisor and the job shared one container. ADR-0005 replaces that assumption. Sidecar exit does not stop the workload container. The worker must inspect the workload and reconcile or terminate it. The exact restart-versus-stop policy is still open. The paragraph is kept as the historical proposal.

Prefer **supervisor and job sharing one failure domain**: failure of the supervisor makes the environment unhealthy and triggers runtime-level reconciliation. Seamless supervisor restart and job reattachment are deferred. The exact implementation must still prevent unsupervised processes from continuing indefinitely.

## 11. Concurrency and fencing

- V1: at most one managed job in `STARTING`, `RUNNING`, or `CANCELING` per environment.
- Job admission must serialize with the transition to environment stop, not rely on a stale `RUNNING` read.
- Launch checks environment/runtime generation immediately before creating the process.
- Terminal job outcomes are single-assignment during normal operation.
- Messages from obsolete attempts cannot overwrite current state.
- Database fencing alone cannot stop an outdated worker from making runtime side effects; enforce one active worker or authority checks at the execution boundary.

## 12. Supervisor communication — **not yet decided**

> **Transport notice.** The comparison below is the historical record. This ADR selected none of the three options. ADR-0004 later selected supervisor-initiated reverse gRPC. The message schema and credential-provisioning details remain open.

Three alternatives were identified, but **none selected**:

1. **Unix domain socket:** Local, narrow interface; needs socket path isolation, ownership, permissions, and authorization even if code inside the container is untrusted.
2. **TCP + HTTP/gRPC:** Familiar transport; needs listener exposure controls and explicit peer authentication.
3. **Docker Exec + stdin/stdout protocol:** Avoids a persistent socket but complicates reconnection and durable management sessions.

**Next decision:** compare these against control-channel security, reconnection, runtime portability, and failure recovery. Do not lock in a Unix socket yet.

## 13. Feasibility experiments before acceptance

### Experiment 1 — Direct Docker Exec baseline

Run a command, capture stdout/stderr and exit code, disconnect its client, cancel it, and restart the container. Identify gaps relative to the lifecycle contract.

### Experiment 2 — Minimal supervisor

Use stable attempt IDs; demonstrate launch, output collection, completion journal, repeated request handling, and observable status across worker restarts.

### Experiment 3 — Cancellation containment

Run workloads that spawn children, ignore `SIGTERM`, and create new sessions. Compare group signaling, stronger containment options, and whole-container fallback.

### Experiment 4 — Fault injection

Crash the worker, supervisor, and runtime during: before spawn, immediately after spawn, during execution, and after exit but before metadata commit. Verify accurate states, no unsafe automatic replay, and no orphaned execution.

### Acceptance conditions

- Job execution and output can be attributed to a unique attempt.
- A completed job has a trustworthy terminal outcome or is explicitly marked uncertain/`LOST` after recovery attempts.
- Cancellation correctly escalates and respects the documented containment boundary.
- Worker disconnection does not by itself terminate managed jobs.
- Supervisor failure is handled without silently leaving unmanaged jobs running.
- Ambiguous launch recovery never automatically repeats arbitrary commands.
- Environment stop coordination obeys the Phase 1.2 cancellation-before-stop rule.

Measure startup latency, CPU/memory overhead, and log throughput **after** the behavioral checks.

## 14. Decision and consequences

**Provisional recommendation:** Investigate **Option C, a minimal in-container job supervisor**, as the leading V1 architecture. Keep **Option A, direct Docker Exec**, as the baseline experiment.

> **Recommendation notice.** The sentence above is the original placement recommendation, and ADR-0005 supersedes it. The accepted V1 placement is a protected sidecar, a separate workload container, and privileged runtime operations only at the worker/broker. Direct runtime exec remains an unselected launch-path experiment. The supervision requirements in this ADR — attempt identity, observation, cancellation, and recovery — continue to apply.

**Benefits expected:** Explicit execution identity, clearer cancellation ownership, job observability, and controllable recovery behavior.

**Costs:** Supervisor runtime footprint, new protocol, extra crash cases, additional code and security review.

**Deferred from V1:** Concurrent managed jobs in the same environment, automatic ambiguous-attempt retries, standalone job runtimes, distributed worker orchestration, workflow DAGs, advanced managed-service supervision, and supervisor reattachment to arbitrary surviving processes.

## 15. Open questions

Questions 1, 2, 3, and 7 were posed against the in-container placement. ADR-0004 answers question 1 at the transport level: the sidecar initiates reverse gRPC. ADR-0005 answers the placement behind questions 2, 3, and 7. Launcher packaging, journal durability, and the precise liveness policy remain open. The questions are retained unchanged.

1. Which worker-to-supervisor transport will we use?
2. How is the supervisor installed or packaged into runtime images?
3. How is control-channel access restricted from arbitrary project processes?
4. What process-containment primitive can V1 reliably support?
5. Where is the attempt journal stored, how durable is it, and what happens if the journal itself fails?
6. What is the precise terminal session/disconnection policy?
7. How do we ensure the supervisor's failure cannot leave indefinitely running unsupervised processes?
8. Which runtime and Docker configurations are supported and tested?

---

**Documentation rule:** Keep this Phase 1.3 proposal separate from accepted ADRs until its core guarantees are validated. After experiments, record the finalized supervisor approach and its rejected alternatives in a dedicated ADR.

**Later record:** ADR-0004 records the communication decision. ADR-0005 records placement and privilege, and it supersedes the in-container placement in §5 and §14. ADR-0006 records the restricted-launcher direction and does not retire the experiments in §13. ADR-0007 records project storage. The storage-manager row in §5 is the original sketch and is kept for that reason. Physical resolution and mount creation belong to the trusted broker, as ADR-0007 specifies. This file remains the historical comparison and the job, attempt, cancellation, and recovery requirements that are still in force.

ADR-0008 records how the inherited network and resource envelope is realized. A job uses the environment budget already admitted for that runtime. It does not receive a second allocation. Dedicated per-job cgroups remain an experiment, not a V1 dependency. Cancellation must not depend on spawning an extra workload task when the PID ceiling is exhausted. ADR-0006's launcher channel and external runtime termination remain the supervision path. The historical text above is unchanged.

ADR-0011 is the lifecycle specification for the environment and job paths it records. It supersedes the statement in §9 that Phase 1.2 remains the authoritative lifecycle specification. Attempt identity, observation, cancellation evidence, and the refusal to rerun an ambiguous command remain in force. Reconciliation status is not a job state. There is no V1 job queue. An unlisted transition is rejected. The historical diagram in §9 does not add a row.

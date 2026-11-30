# ADR-0002 — Graceful Job Cancellation Before Environment Stop

## Status

Proposed

## Context

The platform supports long-lived execution environments containing interactive processes and first-class managed jobs. An environment may be stopped while a job is executing.

Immediate runtime termination can interrupt work and leave incomplete results. Simply sending a cancellation signal does not prove that execution has terminated.

The system also needs deterministic behavior under concurrent requests, worker crashes, host restarts, and delayed status updates.

## Decision

Environment shutdown will be coordinated through a durable lifecycle operation.

### Shutdown procedure

1. Persist `desired_state = STOPPED` and atomically close admission for new jobs and sessions.
2. Cancel pending jobs that have not launched.
3. Request graceful termination of the active managed job.
4. Wait for the configured cancellation grace period.
5. Escalate to forced termination if necessary.
6. Stop the underlying runtime, allowing its remaining processes a separate grace period.
7. Inspect the runtime and reconcile job outcomes.
8. Mark the environment `STOPPED` only after confirming the runtime has stopped.

### Job lifecycle

Jobs support:

- `PENDING`
- `STARTING`
- `RUNNING`
- `CANCELING`
- `SUCCEEDED`
- `FAILED`
- `CANCELED`
- `TIMED_OUT`
- `LOST`

Terminal outcomes are committed once and are not overwritten by stale worker reports.

A cancellation request does not automatically mean a job was canceled successfully.

### Concurrency

- One managed job may be active per environment in V1.
- Job admission is serialized with environment shutdown admission closure.
- Conflicting lifecycle operations are rejected while a mutating operation is active.
- Runtime generation and execution attempt identifiers are used to identify stale events.

### Recovery

- Desired state and operation progress must survive control-plane restarts.
- The reconciler resumes incomplete operations using runtime observations.
- A job must not automatically be re-executed after an ambiguous launch.
- Unrecoverable job results are marked `LOST`.
- Unknown runtime state must not be reported as `STOPPED`.

### Timeouts

Use separate configurable deadlines for managed job cancellation, runtime graceful shutdown, and forced-termination verification.

Initial proposed defaults:

- Job cancellation grace: 10 seconds
- Runtime stop grace: 15 seconds
- Forced-termination verification: 5 seconds

These values require experimentation before being accepted as implementation defaults.

### Persistence

Environment shutdown must not delete project-owned persistent storage.

The platform does not guarantee application-level data consistency after forced termination.

## Consequences

Benefits:

- Predictable environment shutdown behavior.
- Explicit job cancellation semantics.
- Improved recovery from interrupted operations.
- Better observability and debugging.
- Reduced risk of duplicate execution.

Costs:

- More complex lifecycle state management.
- Additional synchronization requirements.
- Need for reliable process supervision.
- More recovery and fault-injection testing.

## Deferred

- Concurrent managed jobs per environment.
- Automatic retry of ambiguous or lost jobs.
- Distributed worker coordination.
- Workflow scheduling and job dependencies.
- Advanced service supervision.

## Validation Required

Before final acceptance, prototypes must demonstrate:

1. Graceful and forced job termination.
2. Cancellation of child processes.
3. Correct behavior when job completion races with cancellation.
4. Atomic job admission closure during shutdown.
5. Recovery from worker crashes at different shutdown phases.
6. Correct handling of runtime inspection failures.
7. No automatic duplicate execution of jobs after ambiguous failures.

## Later record

ADR-0007 specifies the storage consequence of this shutdown procedure. Active bindings and their reservations remain while the environment is stopped. Verified detachment is required before a revoked binding can release its reservation. Shutdown does not delete a `StorageResource`. The procedure and the unaccepted timeout defaults in this ADR are unchanged. ADR-0005 applies the runtime stop to both the workload container and the sidecar.

ADR-0008 adds physical retirement around this procedure and does not replace it. Close service admission, revoke or drain exposures, and quarantine when required, then follow the cancellation and runtime stop above. Before a conflicting generation is authorized, verify storage detachment, network endpoint and alias retirement, and resource-scope retirement. Network bindings, aliases, subnet reservations, listener reservations, and storage bindings can remain while the environment is stopped. The illustrative exposure drain deadline in ADR-0008 is not an accepted timeout. Supersession of this procedure is not approved.

ADR-0011 records the state outcome of cancellation and timeout, and the priority among environment start, stop, and delete. That priority supersedes the concurrency bullet above that rejects conflicting lifecycle operations while a mutation is active, for environment start, stop, and delete. The shutdown order in this ADR remains. The timeout defaults in this ADR remain unaccepted. A `LOST` job is not rerun.
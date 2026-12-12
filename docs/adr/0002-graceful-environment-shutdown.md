# ADR-0002 — Graceful Job Cancellation Before Environment Stop

## Status

Proposed. The job-cancellation order below is unchanged. Exposure draining is now part of this procedure, between admission closure and job cancellation, as recorded on 2026-12-12. The configuration rule in Timeouts is the M3 record for the three termination durations. The drain deadline is a separate required daemon configuration. Neither the three lab durations nor the lab drain deadline of 10 seconds is a platform default. This record does not mark the validation list as run.

## Context

The platform supports long-lived execution environments containing interactive processes and first-class managed jobs. An environment may be stopped while a job is executing.

Immediate runtime termination can interrupt work and leave incomplete results. Simply sending a cancellation signal does not prove that execution has terminated.

The system also needs deterministic behavior under concurrent requests, worker crashes, host restarts, and delayed status updates.

## Decision

Environment shutdown will be coordinated through a durable lifecycle operation.

### Shutdown procedure

1. Persist `desired_state = STOPPED` and atomically close admission for new jobs and sessions. Close service admission and new route installation for the old runtime.
   For a planned shutdown, drain existing forwarded sessions until the configured drain deadline, then close any forwarded connection still open. For an emergency revocation, deny traffic and force-close immediately. If gateway revocation is uncertain, fence the gateway and verify that its connections are gone, including inherited descriptors, before the old endpoint may be reused. A conflicting generation stays unauthorized until that verification. The drain deadline is required daemon configuration. The lab fixture is 10 seconds. It is not compiled in, and a missing deadline does not fall back to that fixture.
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

Managed job cancellation, runtime stop, and forced-termination verification have three separate durations. They come from daemon configuration. They are not constants in the lifecycle rules, the launcher, or a database default.

The lab configuration supplies these experimental values:

- Job cancellation grace: 10 seconds
- Runtime stop grace: 15 seconds
- Forced-termination verification: 5 seconds

A lab run sets those values in the daemon configuration. They are not compiled into the platform, and they are not accepted platform defaults. If any of the three is absent, the daemon refuses to start. It does not fill in the lab values.

The exposure drain deadline is not one of those three durations. It is required daemon configuration for a planned shutdown. The lab fixture is 10 seconds. It is not compiled in. A missing drain deadline does not fall back to 10 seconds. Authorizing a shutdown commits the drain deadline then in force with the termination intent. A restart resumes that stored deadline.

Authorizing a termination commits the durations then in force, and the deadlines computed from them, in the same transaction as the termination intent. A restart of `aicd` resumes that stored policy and those stored deadlines. It does not replace them with the configuration loaded at startup. A later configuration change applies to terminations authorized after the change.

A deadline expiring, and delivery of `SIGTERM` or `SIGKILL`, are not observations that the process or the runtime has stopped. The job stays in its existing non-terminal state, and the environment stays in the observed state that closed admission, until the existing lifecycle rules verify the outcome. Admission stays closed for that wait. This record adds no environment state and no job state.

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
8. A daemon start without the three durations fails, and a lab run that supplies 10 seconds, 15 seconds, and 5 seconds does so through configuration.
9. A restart during an authorized termination resumes the stored durations and deadlines. Expiry of a deadline without a verified outcome does not record `CANCELED`, `TIMED_OUT`, or observed `STOPPED`, and new job admission stays closed.
10. A signal delivered to the attempt is not, by itself, that verified outcome.

## Later record

ADR-0007 specifies the storage consequence of this shutdown procedure. Active bindings and their reservations remain while the environment is stopped. Verified detachment is required before a revoked binding can release its reservation. Shutdown does not delete a `StorageResource`. The procedure is unchanged. The three durations are the daemon configuration in Timeouts. ADR-0005 applies the runtime stop to both the workload container and the sidecar.

ADR-0008's exposure drain is part of step 1 above. The job cancellation and runtime stop that follow are unchanged. Before a conflicting generation is authorized, verify storage detachment, network endpoint and alias retirement, and resource-scope retirement. Network bindings, aliases, subnet reservations, listener reservations, and storage bindings can remain while the environment is stopped. The drain deadline is the required daemon configuration in Timeouts. The lab value of 10 seconds is not a platform default. This integration is not a passed shutdown test.

ADR-0011 records the state outcome of cancellation and timeout, and the priority among environment start, stop, and delete. That priority supersedes the concurrency bullet above that rejects conflicting lifecycle operations while a mutation is active, for environment start, stop, and delete. The shutdown order in this ADR remains. The three durations are the daemon configuration in Timeouts. A `LOST` job is not rerun.
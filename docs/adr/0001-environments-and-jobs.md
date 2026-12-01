# ADR-0001: Long-Lived Environments and First-Class Child Jobs

- **Status:** Accepted at conceptual-model level during Phase 1.1
- **Scope:** V1 execution entity model (implementation details unresolved)

## Context
We want to support interactive development, running services, repeated shell sessions, and bounded tasks such as tests, builds, and scripts. Treating every command as an untracked `exec` loses status/history. Giving every job a separate top-level runtime introduces two independent execution models too early.

## Alternatives considered
1. **No Job entity:** use ad-hoc commands in an environment. Simpler, but weak tracking and cancellation semantics.
2. **Top-level Job with its own runtime:** clean batch isolation, but duplicates execution concepts and expands V1 scope.
3. **Job as a child of Environment:** one reusable execution context with separately tracked bounded executions.

## Decision
Choose **Option 3**.

- A **Project** may own multiple **Environments**.
- An **Environment** is a long-lived logical execution context with replaceable runtime instance(s) over its lifetime.
- A **Job** is a first-class, tracked command execution associated with exactly one Environment.
- A Job inherits its parent environment's configured mounts, network, and resource envelope.
- Interactive terminal sessions are distinct from managed Jobs.
- The Environment remains the primary compute lifecycle unit.
- In V1, allow at most **one managed Job running per Environment** at a time.
- V1 does not implement standalone job runtimes, concurrent managed jobs, or distributed scheduling.

## Proposed behavior
- Job submission, inspection, cancellation, result status, and logs are supported.
- Environment start, stop, recreate, and delete are separate from job completion.
- A completed Job does not terminate the Environment.
- Environment deletion should stop active work and must not erase project-owned durable storage. Exact cancellation ordering and failure handling are pending.

## Consequences
**Benefits:** unified execution model, first-class job observability, straightforward V1 boundaries, future path for richer job management.

**Costs:** job state machine, process termination tracking, environment dependency, and explicit handling of job/environment races.

## Follow-up decisions required
- Exact job state transitions and terminal-state persistence.
- Job execution on stopped environments and auto-start failure semantics.
- Stop/recreate/delete effects on running jobs.
- Timeouts, cancellation signals, crash recovery, and `LOST` classification.
- Logs retention and eventual job history cleanup.

## Later record

ADR-0007 records the accepted storage contract behind the deletion rule above. A project owns each `StorageResource`. An environment holds access only through an explicit `StorageBinding`. Environment deletion releases that binding after verified runtime detachment and does not delete the resource. This ADR's entity decision is unchanged.

ADR-0008 records the network and resource envelope a job inherits. Inheritance means the environment's authorized network membership and the resource budget already admitted for that runtime. A managed job does not receive a second capacity allocation, its own network, or a per-job cgroup. Per-job network, storage, and cgroup ownership stay deferred. This entity decision is unchanged.

ADR-0011 records the M2 lifecycle, admission, crash-recovery, journal, idempotency, and database contract. For the paths it records, it closes the follow-ups above on exact job transitions, submission to a stopped environment, stop and delete interaction with an active job, and `LOST` classification. Log retention after the launcher is gone stays open. This ADR's entity decision is unchanged.

The M3 identity rule is recorded in ADR-0011. An environment name is unique within its project until deletion is verified. The environment ID is immutable and is the identity used for operations and recovery. Recreation keeps that ID and allocates a new runtime generation. A name may be used again only after verified deletion, by a new environment ID. The live log read is recorded in ADR-0010. It does not close retention or job-history cleanup.

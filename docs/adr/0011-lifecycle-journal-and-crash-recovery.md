# ADR-0011: Lifecycle, Journal, and Crash Recovery

- **Status:** Accepted for the decisions recorded below, including the journal lifecycle, idempotency scope, `LOST` evidence rule, database constraints, and default-deny policy recorded on 2026-11-30. The final implementation-contract review is open and blocks M2 implementation. This ADR does not report a qualification run.
- **Date:** 2026-11-30
- **Scope:** Durable desired state, environment and job lifecycle, operation journaling, and crash recovery for M2
- **Related:** ADR-0001 (Environments and Jobs), ADR-0002 (Graceful Environment Shutdown), ADR-0003 (Job Execution and Process Supervision), ADR-0007 (Storage Persistence and Consistency), ADR-0010 (Launcher Protocol v1), FR-13, FR-15, FR-22, FR-25, FR-26, FR-27, FR-29, FR-54, FR-61, FR-108

## Context

M0 and M1 can build the daemon and run one launcher-controlled process. They do not retain a workspace, a project, an environment, or a job across a restart, and they do not record whether an external effect happened.

Later milestones create containers, mounts, networks, and firewall rules. Each of those effects needs the same order: commit intent, perform the effect, inspect the result, and reconcile after a crash. That order has to exist before M3 starts a workload.

`REQUIREMENTS.MD` left the environment and job transition tables unresolved, including a natural completion that races a cancellation request. ADR-0003 sketched the state names and left Phase 1.2 as the proposed authority for the moves. ADR-0002 proposed a shutdown procedure and a rule that conflicting lifecycle operations are rejected while a mutation is active. Its timeout numbers were not accepted.

M2 establishes the durable records and the legal moves. It does not execute workload containers, and it does not implement physical termination.

The same-day supplement below records the operation-journal lifecycle, idempotency scope and retention, the `LOST` exhaustion rule, the database constraints, the completed job and environment rows, and default-deny event handling. Where that supplement names a row, it replaces the earlier row in this ADR.

## Alternatives considered

1. **Leave the moves unspecified until M3 needs them.** Each later milestone would choose a next state when a crash or a race appeared.
2. **Add a `RECOVERING` job state.** Recovery would be visible as a lifecycle state of its own.
3. **Queue a second managed job on the same environment.** The second submission would wait.
4. **Reject every new environment request while another lifecycle operation is active.** This is the concurrency bullet in ADR-0002.
5. **Record the paths below, keep reconciliation out of the job state, allow one slot and no queue, and let the latest desired state win except for irreversible deletion.**

## Decision

Choose **Option 5**.

### Persistence and ownership

- SQLite uses WAL, `synchronous=FULL`, and foreign keys on every connection. Startup verifies those settings and fails if any of them did not apply.
- Write transactions stay short. Schema migrations are transactional. Contention on the database is bounded. No busy-timeout number is accepted here.
- The store persists workspaces, projects, environments, runtime instances, jobs, attempts, and operations.
- A project owns its environments. Each job belongs to exactly one environment.
- Same-project relationships are composite foreign keys.
- An environment's logical identity stays separate from a replaceable runtime identity and from that runtime's generation.
- Lifecycle transitions are pure functions. They do not import SQLite, Docker, systemd, or networking.

Configuring the SQLite settings does not, by itself, mean the crash tests have passed.

### Job admission

An environment has one managed-job slot. The slot is occupied while a job is `PENDING`, `STARTING`, `RUNNING`, or `CANCELING`. Unresolved recovery leaves the job in one of those states, so the slot stays reserved. There is no job queue in V1. There is no `RECOVERING` job state.

SQLite enforces the slot:

```sql
CREATE UNIQUE INDEX one_active_job_per_env
ON jobs(environment_id)
WHERE status IN (
    'PENDING',
    'STARTING',
    'RUNNING',
    'CANCELING'
);
```

The slot is released only when a terminal job outcome is committed. A second managed job is rejected.

A submission is accepted for an idle environment whose desired state is `RUNNING`, and for a stopped environment. Accepting a submission on a stopped environment atomically reserves the slot and sets desired state to `RUNNING`. The job stays `PENDING` until runtime readiness is confirmed. After the job reaches a terminal outcome, the environment stays running.

A submission is rejected while the environment is stopping or deleting, while the observed runtime is `UNKNOWN`, and while the slot is already occupied.

### Job transitions

Non-terminal states are `PENDING`, `STARTING`, `RUNNING`, and `CANCELING`. Terminal states are `SUCCEEDED`, `FAILED`, `CANCELED`, `TIMED_OUT`, and `LOST`.

| Current state | Event or verified evidence | Next state |
| --- | --- | --- |
| `PENDING` | Environment ready and launch authorized | `STARTING` |
| `PENDING` | Preparation definitively fails | `FAILED` |
| `PENDING` | Cancellation, and execution prevention verified | `CANCELED` |
| `PENDING` | Preparation timeout, and execution prevention verified | `TIMED_OUT` |
| `STARTING` | Execution confirmed | `RUNNING` |
| `STARTING` | Launch definitively fails | `FAILED` |
| `STARTING` | Cancellation requested | `CANCELING` |
| `STARTING` | Launch timeout expires | `CANCELING` |
| `STARTING` | Natural successful exit | `SUCCEEDED` |
| `STARTING` | Natural unsuccessful exit | `FAILED` |
| `RUNNING` | Natural successful exit | `SUCCEEDED` |
| `RUNNING` | Natural unsuccessful exit | `FAILED` |
| `RUNNING` | Cancellation requested | `CANCELING` |
| `RUNNING` | Execution timeout expires | `CANCELING` |
| `CANCELING` | Natural successful exit | `SUCCEEDED` |
| `CANCELING` | Natural unsuccessful exit | `FAILED` |
| `CANCELING` | Cancellation-induced termination verified | `CANCELED` |
| `CANCELING` | Cancellation-induced execution prevention verified | `CANCELED` |
| `CANCELING` | Timeout-induced termination verified | `TIMED_OUT` |
| `CANCELING` | Timeout-induced execution prevention verified | `TIMED_OUT` |
| `STARTING` | `LOST` conditions satisfied | `LOST` |
| `RUNNING` | `LOST` conditions satisfied | `LOST` |
| `CANCELING` | `LOST` conditions satisfied | `LOST` |
| Any terminal state | Subsequent event | Unchanged |

A final result is single-assignment. The record stores status, timestamps, and exit result where that evidence exists.

Acceptance of a start, confirmation that a process exists, and observation of process exit are separate facts. Sending a launch is not confirmation that the process exists. An ambiguous launch leaves the job state unchanged and starts reconciliation. It is not relaunched.

Cancellation intent alone does not establish `CANCELED`. Timeout expiration alone does not establish `TIMED_OUT`. A launch timeout or an execution timeout moves `STARTING` or `RUNNING` to `CANCELING`. The terminal word waits for verified cause. Infrastructure failure does not establish command failure. Natural completion is preserved when verified evidence supports it. The first committed termination intent determines the reason. Recovery does not by itself change the job state. After termination intent is committed, further execution authorization for that attempt is fenced. A `LOST` job is not rerun.

### Cancellation and timeout

Termination intent is persisted before any external effect. Cancellation and timeout use one termination mechanism and store the reason separately. The first committed termination intent wins. A later request does not change that reason. A repeated cancellation reuses the existing operation.

During `STARTING`, the platform resolves whether execution occurred before it finalizes cancellation. The request asks for graceful termination, waits, escalates when necessary, and verifies the outcome. The wait duration and the physical mechanism are M3 decisions. No duration is accepted here.

Natural completion wins when the evidence supports it, including when a cancellation request is already recorded. Delivery of a signal, or an exit code alone, does not establish that the cancellation or the timeout caused the exit. `CANCELED` requires verified cancellation-induced termination or verified prevention of execution. `TIMED_OUT` requires verified timeout-induced termination or, on the rows above, verified timeout-induced prevention of execution.

### Crash recovery and `LOST`

`LOST` means the original execution outcome is irrecoverable. It does not mean the runtime is temporarily unavailable. Reconciliation status stays separate from the job lifecycle.

The reconciler inspects every applicable source: the operation journal, runtime inspection, launcher execution records, supervisor execution records, persisted exit and termination evidence, and the runtime generation and attempt identities.

| Observation | Action |
| --- | --- |
| A matching process exists | Resume monitoring |
| Trustworthy terminal evidence exists | Commit that terminal outcome |
| Execution definitively never started | Resume the launch if it is still authorized, or resolve the termination intent |
| Runtime is temporarily unreachable | Continue reconciliation |
| Process is absent and an evidence source is unavailable | Continue reconciliation |
| Host rebooted | Inspect the persistent execution evidence |
| Execution is absent and recovery is exhausted | Evaluate the `LOST` conditions |

All four conditions must hold before `LOST` is committed:

1. The original execution is confirmed absent, or its runtime is definitively retired.
2. Delayed execution of that same attempt is prevented.
3. No trustworthy terminal outcome can be recovered.
4. Every applicable evidence source has been inspected, or has been definitively established as irrecoverable.

A temporarily unavailable evidence source is not exhausted. A recovery deadline may escalate investigation or record diagnostics. A deadline, a missing heartbeat, a daemon restart, or a host reboot does not by itself authorize `LOST`. The findings and the `LOST` justification are persisted. The managed-job slot stays reserved until a terminal outcome, including `LOST`, is committed. A `LOST` job is never rerun automatically. Another execution is a new submission and a new attempt identity.

A launch that definitively never happened follows the resume-or-resolve row. It is not an automatic `LOST`. `PENDING` has no `LOST` row.

Physical evidence collection and escalation durations are M3 and M4 work.

### Environment lifecycle

Desired states are `RUNNING`, `STOPPED`, and `DELETED`. Desired state is the latest committed authorized request. `DELETED` is irreversible for that environment identity.

Observed states are `ABSENT`, `CREATING`, `STARTING`, `RUNNING`, `STOPPING`, `STOPPED`, `ERROR`, and `UNKNOWN`. Observed state records verified facts and tracked operation progress. A desired-state change does not establish that the runtime changed. A transitional observed state is not proof that the external effect finished.

| Current observed state | Event | Next state |
| --- | --- | --- |
| `ABSENT` | Creation authorized | `CREATING` |
| `CREATING` | Creation confirmed | `STOPPED` |
| `STOPPED` | Startup authorized | `STARTING` |
| `STARTING` | Runtime readiness confirmed | `RUNNING` |
| `RUNNING` | Stop authorized | `STOPPING` |
| `STOPPING` | Runtime stopped and verified | `STOPPED` |
| `STOPPED` | Runtime removal confirmed | `ABSENT` |
| Any | Inspection unavailable | `UNKNOWN` |
| Any | Definitive lifecycle failure | `ERROR` |
| Any | Authoritative reconciliation evidence | The verified actual state |

An evidence-based recovery move requires trustworthy evidence and a matching runtime identity and generation. It does not bypass retirement, admission, or fencing. The precise set of those evidence-based moves is still in the final review below.

Desired state and observed state are reconciled as follows:

| Desired | Observed | Action |
| --- | --- | --- |
| `RUNNING` | `ABSENT` | Create and start the runtime |
| `RUNNING` | `STOPPED` | Start the existing runtime |
| `RUNNING` | `RUNNING` | No runtime action |
| `STOPPED` | `RUNNING` | Close admission, resolve the active job, stop the runtime |
| `STOPPED` | `STOPPED` or `ABSENT` | No runtime action |
| `DELETED` | `RUNNING` | Close admission, resolve the active job, stop and remove the runtime |
| `DELETED` | `STOPPED` | Remove the runtime |
| `DELETED` | `ABSENT` | Finalize logical deletion after the required cleanup |
| Any desired state | `UNKNOWN` or `ERROR` | Inspect and resolve before an unsafe effect |

An unreachable runtime is not treated as stopped. The previous runtime is verified retired before a replacement is created. Every replacement runtime receives a new generation. Generations are not reused. Conflicting lifecycle operations for one environment are serialized. The latest committed desired state wins, except irreversible deletion. A superseded operation can still have performed an external effect. That effect is inspected and recorded, and the platform then reconciles to the latest desired state. Deletion keeps a tombstone and the operation history. Deletion does not delete project-owned storage. Execution history is not removed by cascading delete.

### Concurrent requests

The latest committed authorized desired state wins. Deletion is the exception: once desired state is `DELETED`, a later start or stop is rejected.

| Current operation | Incoming request | Behavior |
| --- | --- | --- |
| Start | Start | Reuse the equivalent operation |
| Start | Stop | Record desired `STOPPED`, and resolve the startup safely |
| Start | Delete | Record desired `DELETED`, and resolve the startup and the cleanup |
| Stop | Start | Record desired `RUNNING`, finish stopping, then start |
| Stop | Stop | Reuse the equivalent operation |
| Stop | Delete | Finish stopping, then remove the runtime |
| Delete | Start or stop | Reject |
| Active job | Another job | Reject |
| Active job | Stop or delete | Close admission, cancel the job, and resolve termination before cleanup |
| Observed runtime `UNKNOWN` | Recreate | Block until safe retirement of the current runtime is established |

Admission and desired-state changes commit in one database transaction. Desired-state revisions increase monotonically. Conflicting external lifecycle operations for one environment, including recovery, are serialized. A database transaction is not held open across an external effect.

An environment request does not overwrite a job's observed outcome.

This table supersedes ADR-0002's rule that conflicting lifecycle operations are rejected while a mutating operation is active, for environment start, stop, and delete. ADR-0002's cancellation-before-stop order remains. Its timeout defaults remain unaccepted.

### Event handling

| Event category | Behavior |
| --- | --- |
| Valid | Apply the authorized transition in one commit |
| Duplicate | Return the existing outcome and leave state unchanged |
| Stale | Ignore the state update and record diagnostics |
| Conflicting | Preserve state and start reconciliation |
| Unlisted | Reject and leave state unchanged |
| Ambiguous | Preserve state and investigate |
| Event for a terminal job | Preserve the committed terminal outcome |

The lifecycle function is default-deny. Every permitted transition is an explicit rule with its evidence and preconditions. An unlisted state and event does not change state. A handler does not invent a transition of its own. An accepted transition is persisted atomically.

An execution event validates the environment ID, runtime generation, job ID, attempt ID, session epoch, and the relevant state revision when those fields apply. A stale session does not directly change current execution state. Authoritative reconciliation may apply verified historical evidence from an older session.

### Session authority

Every execution report carries the environment ID, runtime generation, job ID, attempt ID, and session epoch.

The daemon allocates session epochs, persists them, and increases them monotonically. The database rejects an epoch that decreases. One runtime has one authoritative control session. A reconnection does not replace the runtime. An outdated session is fenced at the daemon and at the execution-control boundary.

A live report is accepted only when the identities match, the epoch is the authoritative epoch, and the lifecycle transition is legal. A stale epoch, a wrong generation, or a wrong attempt ID is rejected as a live update. A duplicate observation is handled idempotently. A terminal outcome is preserved. Conflicting evidence is recorded diagnostically and does not replace that outcome.

Authoritative reconciliation may apply verified historical execution evidence. That path is separate from a live report. Session authority and execution evidence are different checks. M2 defines the persistence and validation contract. M4 implements reverse gRPC sessions and physical fencing.

### Operation journal

Every external operation has a durable journal entry before execution is authorized. Operation outcome and job outcome are independent. A launch operation that reaches `SUCCEEDED` does not mean the job completed successfully.

Journal states, distinct from job states:

| State | Meaning |
| --- | --- |
| `PENDING` | Intent is committed. External execution is not authorized. |
| `EXECUTING` | Execution is authorized. The external effect may already have happened. |
| `UNCERTAIN` | The external outcome cannot currently be established. |
| `SUCCEEDED` | The intended external effect is verified. |
| `FAILED` | Definitive failure is established, and partial effects are accounted for. |
| `ABORTED` | The operation is withdrawn, and further execution is safely prevented. |

`SUCCEEDED`, `FAILED`, and `ABORTED` are terminal.

| Current state | Event | Next state |
| --- | --- | --- |
| `PENDING` | Execution authorized | `EXECUTING` |
| `PENDING` | Operation withdrawn | `ABORTED` |
| `EXECUTING` | Intended effect verified | `SUCCEEDED` |
| `EXECUTING` | Definitive failure verified | `FAILED` |
| `EXECUTING` | Crash or ambiguous response | `UNCERTAIN` |
| `UNCERTAIN` | Intended effect discovered | `SUCCEEDED` |
| `UNCERTAIN` | A safe retry is established | `EXECUTING` |
| `UNCERTAIN` | Definitive failure established | `FAILED` |
| `UNCERTAIN` | No effect occurred, and future execution is prevented | `ABORTED` |
| Any terminal state | Subsequent event | Unchanged |

Intent is committed before external execution. `EXECUTING` is committed before the external system is called. No database transaction stays open across that call. The operation ID stays stable across retries. Each execution attempt of that operation is recorded separately. An RPC failure does not establish definitive operation failure. An unresolved `EXECUTING` operation is reconciled after restart. An `UNCERTAIN` operation is retried only when evidence establishes that repeating the effect is safe. Creation, deletion, and job launch are not repeated merely because the outcome is unknown. A missing observation is not proof that the effect never happened. Terminal journal outcomes are immutable. An unlisted journal transition is rejected.

M2 provides this journal and the reconciliation interface. Later milestones supply the external adapters. FR-54 remains the storage-specific statement of the order. FR-108 remains the statement for Docker, systemd, the filesystem, the firewall, and the gateway.

### Idempotency

Keys are scoped by ownership:

| Operation | Scope |
| --- | --- |
| Workspace creation | Platform |
| Project creation | Workspace |
| Environment operations | Project |
| Job operations | Project |
| Other project-owned resource operations | Project |

A key is unique among operations in the same scope. Each record stores the scope type, the scope ID, the idempotency key, the canonical request fingerprint, the stable operation ID, and the creation timestamp. The fingerprint is SHA-256 over a deterministic representation of the request that includes the operation type, the target, and the parameters. The byte encoding of that representation is part of the final review below.

| Condition | Behavior |
| --- | --- |
| New key | Create the operation |
| Existing key, matching fingerprint | Return the existing operation |
| Existing key, different fingerprint | Reject with conflict |
| Existing key, operation `UNCERTAIN` | Return the existing operation and continue reconciliation |
| Existing key, terminal operation | Return the existing outcome |

Authorization is checked before an existing operation is returned. Records are kept for the life of the installation in V1. Keys do not expire. A later compaction of the journal has to keep this deduplication. An internal retry keeps the original operation ID. A new operation needs a new key.

SQLite enforces uniqueness. `scope_type`, `scope_id`, and `idempotency_key` are `NOT NULL`.

```sql
UNIQUE (scope_type, scope_id, idempotency_key)
```

Deduplication and operation creation commit in the same database transaction.

### Database constraints

| Invariant | Enforcement |
| --- | --- |
| Unique resource identities | Primary key |
| Valid ownership | Foreign key |
| No cross-project reference | Composite foreign key |
| One active managed job per environment | Partial unique index above |
| Runtime generations are not reused | Unique constraint and monotonic allocation |
| Unique attempt identities | Unique constraint |
| Unique scoped idempotency keys | Composite unique constraint above |
| Legal state values | `CHECK` constraints |
| Terminal outcomes stay unchanged | Triggers |
| Session epochs do not decrease | Triggers |

These changes commit atomically:

| Operation | What one transaction covers |
| --- | --- |
| Job admission | Check admission, reserve the slot, create the job, and update desired state when that submission starts a stopped environment |
| Operation creation | Deduplicate the request and persist the intent |
| Execution authorization | Check current authority and persist `EXECUTING` |
| Cancellation | Persist termination intent and update job status |
| Runtime replacement | Check the recorded retirement evidence and allocate the new generation |
| Job completion | Persist the terminal evidence and outcome, which releases the slot |
| Session replacement | Increase the epoch and establish the new authority |

Durable invariants are enforced by database transactions, database constraints, revision-checked conditional updates, generation fencing, session-epoch fencing, and per-environment serialization of conflicting operations. An in-process mutex may coordinate workers. It is not the only enforcement of a durable invariant.

SQLite enforces recorded consistency. The lifecycle functions decide whether a transition is legal. The reconciler establishes what the external system did. SQLite cannot by itself prove that a process died, that a runtime is retired, or that an external effect succeeded.

### Package boundaries

`internal/store` owns the SQLite configuration, schema, migrations, constraints, transactional persistence, revision-checked updates, and durable identities and counters.

`internal/lifecycle` owns the pure transition functions, event classification, preconditions, terminal-state protection, and default-deny behavior. It does not import SQLite, Docker, systemd, or nftables.

`internal/journal` owns durable operation intents, execution-authorization records, idempotency policy, operation-attempt tracking, operation lifecycle transitions, and the reconciliation interface. The external call stays outside these packages.

### Supersession

For the paths this ADR records, it supersedes:

- ADR-0001's open follow-ups on exact job transitions, submission to a stopped environment, stop and delete interaction with an active job, and `LOST` classification. Log retention in that follow-up list stays open.
- ADR-0002's rejection of conflicting environment lifecycle operations while a mutation is active, as stated above. The shutdown procedure and the unaccepted timeouts in ADR-0002 stay in force.
- ADR-0003's statement that Phase 1.2 remains the authoritative lifecycle specification. ADR-0003's attempt identity, observation, cancellation evidence, and refusal to rerun an ambiguous command stay in force.
- The earlier rows in this ADR for job transitions, journal shape, and `LOST`, where the tables above name a more specific path. An ambiguous launch no longer has a self-transition. It preserves state and is reconciled. `LOST` is not a row from `PENDING`.

## Final review before implementation

The decisions above are accepted. They are not yet the executable implementation contract. M2 code waits until this ADR also records, and the review accepts:

- Concrete event types and their required fields.
- The evidence predicate for each evidence-gated transition.
- Complete state-event matrices, including the explicit rejection for every unlisted pair.
- The exact schema, constraints, indexes, and triggers.
- The canonical request-fingerprint encoding.
- Transaction boundaries and the conditional-update predicates.
- Journal attempt identity and the rule that authorizes a safe retry.
- Which recovery sources apply to an attempt, and the predicate that marks a source exhausted.
- A qualification test mapped to each invariant.

In particular, the review resolves these cases. They follow the safety rules above, and implementation does not choose them:

- `PENDING` cancellation or timeout when execution prevention is not yet verified.
- A definitive launch failure discovered while the job is `CANCELING`.
- A delayed observation that the process has started while the job is `CANCELING`.
- Journal withdrawal after execution has been authorized.
- The precise set of permitted evidence-based environment observed-state transitions.
- Submission while desired state is `RUNNING` and observed state is `STOPPED`, `CREATING`, `STARTING`, or `ERROR`.

No unlisted transition, retry policy, or external effect is invented in implementation.

## What this ADR does not decide

M3 owns physical runtime creation and inspection, job execution and termination, launch fencing at the process, timeout durations, graceful and forced termination, reboot-safe deadline handling, and physical execution evidence. M4 owns reverse gRPC session establishment, session authentication, physical session fencing, supervisor reconnection, and retrieval of historical execution evidence from the supervisor. Firewall backend choice, certificate setup, and backup format stay outside M2. No numerical timeout from ADR-0002 is accepted by this record.

## Qualification

M2 is closed only when this specification is finalized, the implementation matches it, and a result file under `docs/qualification/` records the run. Physical Docker and launcher crash recovery is qualified in the milestones that implement those mechanisms. The M2 run covers:

- Rows survive a daemon restart. Required SQLite settings are verified at startup.
- Killing a database write loop and then running `PRAGMA integrity_check` returns `ok`, and the committed rows still satisfy the invariants.
- A cross-project reference is rejected.
- Concurrent admission cannot create two active jobs for one environment.
- A duplicate scoped idempotency key with a different fingerprint is rejected. A matching fingerprint returns the original operation.
- An illegal state value is rejected.
- A terminal job outcome and a terminal journal outcome cannot be overwritten.
- A session epoch cannot decrease. A runtime generation cannot be reused.
- Every permitted transition is tested. Every prohibited state and event is tested.
- Duplicate and stale events leave state unchanged. A conflicting event preserves state and starts reconciliation.
- A natural success observed while cancellation is in progress remains `SUCCEEDED`.
- Timeout expiration alone does not record `TIMED_OUT`.
- `LOST` is not committed unless all four conditions hold.
- Intent exists before execution authorization, and `EXECUTING` is committed before the external effect in a controlled test. An `UNCERTAIN` operation is not blindly retried.
- Crash recovery is tested at each journal boundary with a controlled test effect.

## Consequences

**Benefits:** M3 and later milestones share one admission rule, one journal state machine, one idempotency scope, and one crash-recovery contract. A completion that races a cancel has a recorded winner. A second job, a blind relaunch, and a stale session have recorded refusals. The database, not only Go checks, holds the single slot, the idempotency key, the terminal outcome, and the session epoch.

**Costs:** The pure lifecycle function, the journal, and the store each enforce part of the same contract. The final-review list is still open, so the first implementation change cannot treat this ADR as a finished schema or a finished event matrix.

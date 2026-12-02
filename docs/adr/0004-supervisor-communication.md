# ADR-0004 — Supervisor-Initiated Reverse gRPC Communication

**Status:** Accepted as architectural direction; protocol and security details require validation  
**Scope:** V1, single-node, self-hosted persistent workspace and execution platform  
**Related:** ADR-0001 (environments and jobs), ADR-0003 (job execution and supervision), ADR-0005 (protected sidecar), ADR-0006 (restricted launcher), ADR-0008 (control-network placement)

## Context

Each project may have multiple independently controlled execution environments. Each environment has a protected supervisor responsible for job control and execution evidence. The execution worker must exchange commands and lifecycle events with many supervisors, including across worker restarts, without blindly re-launching jobs.

We considered Unix domain sockets, worker-initiated TCP/gRPC, Docker Exec with stdin/stdout framing, and supervisor-initiated reverse streams. The chosen connection topology is distinct from the RPC message contract and distinct from the job-execution mechanism.

## Decision

**The protected supervisor sidecar initiates an outbound, authenticated, long-lived bidirectional gRPC stream to its assigned execution worker.** The worker hosts the stream endpoint and dispatches authorized commands over the established connection. No inbound supervisor management endpoint is required in V1.

We will define versioned Protocol Buffer messages independent of the transport where practical. V1 uses gRPC over TCP; multi-node scheduling and cross-node worker failover remain deferred.

### Registration and identity

- Registration includes `environment_id`, `runtime_instance_id`, `runtime_generation`, `supervisor_instance_id`, and protocol/capability version.
- These identifiers are **not credentials**. The worker authenticates the peer using a provisioned per-runtime identity and verifies the claimed runtime/generation against trusted metadata.
- The worker assigns a `session_id` and monotonically increasing, durable `session_epoch` for the runtime's authorized control session.
- Registration does not confer arbitrary Docker, host, project, or other-environment authority.
- Re-registration triggers reconciliation against job attempt identity and supervisor execution evidence before new job commands are issued.

### Connection ownership and fencing

- Exactly one **authoritative control session** per runtime instance at a time.
- A valid replacement session supersedes the old epoch. Stale sessions cannot mutate authoritative job or environment state.
- The supervisor rejects commands bound to obsolete epochs; the control plane/worker ignores stale mutation reports.
- V1 has one assigned worker per runtime; distributed ownership transfer and cross-worker fencing are not provided.
- Stream fencing alone is insufficient for preventing side effects from obsolete worker processes. Single-worker ownership and broker-side operation validation are required.

### Command and event protocol

- Command messages carry a stable `command_id` and, where relevant, `job_id`, `attempt_id`, `environment_id`, and `runtime_generation`.
- Supervisor acceptance, actual process launch, and process completion are separate observations.
- `StartJob` with an already-known `attempt_id` must not knowingly spawn a duplicate attempt.
- `CancelJob` is idempotent as a request; success requires observed process termination or a properly classified outcome.
- Lifecycle events (`JobStarted`, `JobExited`, etc.) are replayable from durable evidence when available and acknowledged only after safe processing.
- Transport/RPC deadlines are distinct from job execution deadlines.
- On ambiguous launch after disconnection, **inspect/reconcile; do not automatically retry arbitrary execution**.

### Multiplexing, logs, and backpressure

- Use the bidirectional stream primarily for registration, control commands, acknowledgments, heartbeat, and lifecycle events.
- Use a separate log stream or resumable retrieval protocol with offsets/sequence numbers for stdout/stderr. Exact log storage and retention are pending design.
- Logs have bounded buffering and must not indefinitely block cancellation/control messages. Independent queues on one stream alone do not guarantee this.
- Treat heartbeat loss as loss of **connection visibility**, not proof of job failure or runtime shutdown.

### Worker disconnection and reconnection

- Previously launched jobs continue while the sidecar and workload execution path remain healthy, unless a previously accepted local timeout/cancellation deadline applies.
- During disconnection, no new externally controlled jobs are admitted by the supervisor.
- On reconnection, perform authentication, registration, epoch replacement, then reconcile current job attempt, completion evidence, event journal, and log positions.
- The control plane retains durable desired state. A pending environment STOP is resumed on reconnection rather than inferred completed.
- A supervisor that cannot reconnect must not acquire broader permissions or fall back to an unauthenticated management channel.

### Security

- Use authenticated and encrypted worker–sidecar communications; per-runtime identity and mTLS are the leading implementation candidate, subject to credential-provisioning tests.
- Sidecar credentials must be excluded from workload mounts, environment variables, process visibility, and logs.
- The sidecar does **not** receive the unrestricted Docker socket or host administrative credentials.
- Supervisor authentication does not replace authorization checks in the execution broker.
- Workload code remains outside the trusted management boundary.

## Alternatives considered

| Alternative | Why not primary V1 choice |
| --- | --- |
| Unix domain socket | Effective local IPC, but container socket sharing/permissions and host-local connectivity need extra arrangements; not rejected on throughput or number-of-connections grounds. |
| Worker-initiated TCP/gRPC | Feasible, but requires a reachable protected supervisor endpoint and careful network exposure. |
| Docker Exec + stdin/stdout protocol | Useful baseline, but tightly coupled to Docker and harder to reconnect/restore a management session. |
| Supervisor-initiated reverse gRPC | Selected: naturally supports outbound registration, remote-capable transport, typed streaming, and worker-owned session registry. |

## Consequences

**Benefits:** no inbound supervisor listener requirement; per-runtime sessions; typed/versioned protocol; explicit recovery and event flow; plausible path to future remote nodes.

**Costs:** stream/session registry; durable epochs; per-runtime credentials; reconnection and log backpressure design; need to prevent stale controllers and maintain strict trust boundaries.

## Deferred or unresolved

- Concrete `.proto` schema, error codes, and compatibility policy.
- Whether mTLS is mandatory for every deployment and exact certificate issuance/rotation/bootstrap.
- Exact event journal/log retention and sequence acknowledgment semantics.
- Heartbeat intervals, replay windows, reconnect backoff, and benchmark targets.
- Multi-worker failover, distributed leases, and cross-node routing.
- The job-launch transport. ADR-0006 later selects a restricted workload launcher controlled through broker-owned Docker Attach. That selection is architectural direction, and its verification gates have not been passed. It does not close the message-schema item above.

## Validation required

1. Authenticate legitimate sidecars; reject forged identities, invalid generations, and expired credentials.
2. Overlap old and new sessions; prove stale commands/events cannot mutate newer state.
3. Kill the worker during job launch, completion, log streaming, and cancellation; reconcile without blind duplicate execution.
4. Flood output while issuing cancellation; verify bounded resource usage and responsive control.
5. Recover a completed job from replayed journal evidence and resumable log offsets.
6. Verify a workload cannot read sidecar credentials or impersonate its connection.

## Related design constraint

ADR-0005 defines where the trusted sidecar runs and where privileged execution authority resides. This ADR chooses **communication direction and semantics**, not the mechanism used to spawn a workload process.

## Later record

ADR-0006 selects the restricted launcher and Docker Attach direction. Its verification gates have not been passed. ADR-0008 places this stream on a platform-owned control network. The sidecar initiates authenticated reverse gRPC to the broker's dedicated endpoint. Workloads do not join that network. Supervisors do not join workload networks. Sidecar-to-sidecar traffic, other host services, and a workload management listener stay denied. Session and generation fencing in this ADR remain in force. ADR-0012 records the V1 sidecar as the control presence: mutual TLS, one certificate per runtime generation, and a supervisor session that does not carry job launch, cancel, inspect, or log read. Those stay on the launcher channel. Log retention stays open. The message schema for the control stream is recorded in ADR-0012. ADR-0008 restates bounded log buffering as an explicit backpressure contract and does not select retention durations. ADR-0012 supersedes the placement of job commands on this stream. The reverse-dial direction, session fencing, and generation checks remain.

# ADR-0010: Launcher Protocol v1

- **Status:** Proposed
- **Date:** 2026-11-27
- **Scope:** The M1 message schema and frame format between the broker and `aic-launcher`
- **Related:** ADR-0006 (Secure Job Launching and Process Control), ADR-0009 (Implementation Languages), FR-13, FR-22, FR-25, FR-26

## Context

ADR-0006 selects a restricted launcher as PID 1, controlled through a broker-owned Docker Attach session. It names the verbs `HELLO`, `LAUNCH`, `INSPECT`, `CANCEL`, and shutdown coordination, and it leaves the bytes undecided. `ARCHITECTURE.MD` lists that schema as open, and the roadmap blocks M1 until a decision exists.

Docker Attach is the transport. It does not provide authorization, replay, exactly-once execution, or a single writer. The protocol has to supply session fencing, attempt identity, and observed outcomes. Job output must stay off the control stream.

M1 has no durable epoch store and no execution journal. Those arrive with the metadata store and the sidecar. This ADR defines the bytes and the launcher's in-memory rules. It does not define the M2 job state machine.

## Decision

The schema source is `proto/launcher/v1/launcher.proto`, package `launcher.v1`. There is no gRPC service. The messages are frames on the launcher's standard streams. Go and Rust generate from that file.

### Frame format

One layout in both directions.

| Offset | Size | Meaning |
| --- | --- | --- |
| 0 | 4 | Magic `AIC1` (`0x41 0x49 0x43 0x31`) |
| 4 | 4 | Payload length, big-endian `u32` |
| 8 | length | One protobuf message |

Toward the launcher the frame bytes are written raw to the container's stdin. Toward the broker the frame bytes are the payload of Docker's stdout multiplex frames. Stderr is diagnostic text only and is never parsed as frames.

`MAX_FRAME_PAYLOAD` is 1048576 bytes. A length above that is a corrupt frame. The reader scans forward for the next magic. It does not skip the claimed length. A corrupt frame produces an `Error` frame with `BAD_FRAME` and is never executed. Docker merges every attached client's stdin into one pipe, so two writers can interleave bytes. Resynchronization is what makes that survivable.

A client frame decodes as `ClientFrame`. A launcher frame decodes as `LauncherFrame`.

### Messages

`ClientFrame` carries `session_epoch`, `request_id`, and one of `Hello`, `Launch`, `Inspect`, `Cancel`, `Shutdown`.

`LauncherFrame` carries `launcher_instance_id`, `session_epoch`, `request_id`, and one of `HelloReply`, `LaunchReply`, `InspectReply`, `CancelReply`, `ShutdownReply`, `AttemptEvent`, `Error`.

`request_id` lives on the frame. It is not repeated inside `Launch`. The launch's request id is that frame field.

### Protocol version

`PROTOCOL_VERSION` is 1. `Hello` carries the version the client speaks. Any other version returns `UNSUPPORTED_VERSION` and does not change the session.

### Session epoch

The epoch is a `uint64` issued by the broker. Zero means the epoch is missing.

- There is no session until a `Hello` installs one. Any other command returns `STALE_SESSION` and changes nothing.
- `Hello` with epoch 0 returns `INVALID_REQUEST`.
- `Hello` with an epoch lower than the installed epoch returns `STALE_SESSION` and does not change the installed epoch.
- `Hello` with the installed epoch is idempotent.
- `Hello` with a higher epoch supersedes the installed epoch. Only `Hello` may install or raise the epoch.
- Any other command whose `session_epoch` is not exactly the installed epoch returns `STALE_SESSION` and changes nothing. A higher epoch on a non-`Hello` frame does not supersede.

M1 has no durable epoch source. The spike driver passes the epoch on the command line. The durable epoch is M2 and M4 work. This rule is the FR-22 fencing the launcher can enforce with the evidence it has.

### Launcher instance id

The launcher draws 16 random bytes at process start and prints them as 32 lowercase hex characters. That id is `launcher_instance_id` on every launcher frame.

The id lives as long as the process. A reconnect that observes a different id has lost the previous attempt evidence. The broker records the attempt as unknown and does not send `Launch` again. That is the FR-25 rule for gate 9. The launcher itself cannot remember an attempt across its own restart.

### Launch

`Launch` carries:

| Field | Rule |
| --- | --- |
| `environment_id`, `runtime_generation`, `job_id` | Recorded on the attempt. `environment_id` and `job_id` are non-empty and at most 128 bytes. The broker has already checked them. The launcher stores them and does not interpret them. |
| `attempt_id` | One path segment matching `^[A-Za-z0-9._-]{1,128}$`. It is the log file name. |
| `argv` | At least one element. `argv[0]` is the executable. The launcher does not invoke a shell. |
| `env` | The complete environment of the child, as key/value pairs. A key is non-empty and contains no `=`. The child receives this list and nothing from the launcher's own environment. |
| `working_directory` | Empty means `/`. |
| `uid`, `gid` | The credentials the child runs as. |
| `log_max_bytes` | Required to be greater than 0. There is no default. |

The launcher reserves the single active slot and then creates the process. `LaunchReply` reports whether this call spawned (`duplicate = false`) or found an attempt it already knows (`duplicate = true`). A duplicate returns the recorded observation and does not spawn.

`AttemptEvent` values are observations, not job states:

- `ACCEPTED` means the slot was reserved for a new attempt. It does not mean `exec` succeeded.
- `STARTED` means the child process exists.
- `START_FAILED` means the spawn or the exec failed. The slot becomes the last terminal attempt.
- `EXITED` carries the wait status (`exit_code` or `term_signal`), `group_empty`, and `escaped_pids`.

Mapping those observations onto `SUCCEEDED`, `FAILED`, or `CANCELED` belongs to the M2 state machine. The launcher does not choose those names.

### Events and inspect

Attempt events go into an outgoing queue of `EVENT_QUEUE_CAPACITY` 32. When the queue is full the launcher drops the event, increments `events_dropped`, and keeps running. The next event that is queued carries the current `events_dropped` count. Replies to `Hello`, `Launch`, `Inspect`, `Cancel`, and `Shutdown` are written before queued events and are not dropped.

`Inspect` is the authoritative read. An empty `attempt_id` reports the active slot, or the last terminal attempt when the slot is empty. An unknown `attempt_id` returns `UNKNOWN_ATTEMPT`. `Inspect` does not depend on an event having been delivered.

### Deduplication

For the life of the process the launcher remembers the active slot and the last terminal attempt.

- The same `attempt_id` returns the recorded observation and never starts a second process (FR-25).
- A different `attempt_id` while the slot is held returns `SLOT_BUSY` (FR-13).
- After the active attempt has reached `EXITED` or `START_FAILED`, a new `attempt_id` may take the slot. The previous terminal attempt stays recallable until the next attempt becomes terminal and replaces it.

### Cancel

`Cancel` carries `attempt_id` and `grace_ms`. The launcher does not choose a duration. For environment shutdown, the daemon passes the job-cancellation grace from the configuration recorded in ADR-0002. `grace_ms` of 0 remains a legal frame and sends `SIGKILL` without waiting. The daemon does not send 0 unless the configured grace is 0. The lab value is 10 seconds, supplied as configuration, not as a default in this protocol.

- An unknown attempt returns `UNKNOWN_ATTEMPT`.
- An attempt that is already terminal returns the recorded observation and does not signal again.
- Otherwise the launcher sends `SIGTERM` to the job's process group, then sends `SIGKILL` to that group when `grace_ms` has elapsed. `grace_ms` of 0 sends `SIGKILL` without waiting.
- `CancelReply` confirms termination only after the leader has been reaped and the process group is empty. `group_empty = false` or a non-empty `escaped_pids` is incomplete cleanup. The launcher does not call that observation `CANCELED`.
- An escaped process can hold the job's output pipe open. It does not delay the terminal observation. Once the leader is reaped and the group is empty, the launcher keeps the bytes already in the pipe, up to the pipe capacity, and closes it. Later output from the escaped process is not recorded. Without an escaped process the launcher still reads to end of file first.

Signaling uses the leader's pidfd for the leader and the process-group id for the rest of the group. One pidfd is one process.

### Shutdown

`Shutdown` closes admission. Further `Launch` commands return `ADMISSION_CLOSED`. Duplicate launches for a known attempt still return the recorded observation.

When the slot is empty after `Shutdown`, the launcher writes `ShutdownReply` and exits 0. When a job is still in the slot, the launcher stays up, the job keeps running, and the launcher exits 0 only after that attempt is terminal and its process group is empty.

`SIGTERM` delivered to PID 1, which is what `docker stop` sends, closes admission and sends `SIGTERM` to the job's process group. The launcher exits 0 once that group is empty. It does not invent a grace period for this signal. Docker's own stop timeout is what escalates to `SIGKILL` of the container. Escaped processes that outlive the group keep PID 1 alive until they exit or the container is killed.

### Errors

`Error.code` is one of:

| Code | When |
| --- | --- |
| `STALE_SESSION` | No session yet, or the frame's epoch is not the installed epoch. |
| `SLOT_BUSY` | A different attempt already holds the slot. |
| `ADMISSION_CLOSED` | `Shutdown` or PID 1 `SIGTERM` has closed new launches. |
| `UNKNOWN_ATTEMPT` | `Inspect` or `Cancel` names an attempt the process does not remember. |
| `BAD_FRAME` | The frame magic, length, or protobuf payload is corrupt. |
| `UNSUPPORTED_VERSION` | `Hello.protocol_version` is not 1. |
| `INVALID_REQUEST` | A field breaks a rule in this ADR. |

Error text describes the rule that failed. It does not contain command arguments, environment values, or credentials.

### Logs

Job stdout and stderr are the write end of a pipe. The launcher reads that pipe into `/run/aic-launcher/<attempt_id>.log`. The directory is mode `0700`. Writing stops after `log_max_bytes`. Further bytes are counted in `log_bytes_dropped` and discarded. The read buffer is fixed. A job that writes without bound does not grow the launcher's memory without bound. Reaching `log_max_bytes` does not block the job and does not terminate it.

The log file is how M1 keeps job output off the control stream. M3 reads it back through this protocol while the launcher process can answer. Retrieval after the launcher can no longer answer, while the container that ran the attempt still exists, is ADR-0018. Host-side retention after that container is removed stays open.

### Log read

`ReadLog` names one `attempt_id`, a byte `offset`, and a `max_bytes` greater than 0. There is no default for `log_max_bytes` on `Launch`, and there is no default for `max_bytes` on the read. The launcher returns at most `max_bytes` of the attempt's log, starting at `offset`. Each request carries its own offset. The launcher does not keep a cursor per reader.

The reply reports the bytes, the next offset, whether the attempt will produce no further log bytes, and whether output was discarded because `log_max_bytes` was reached. An unknown attempt uses `UNKNOWN_ATTEMPT`. The read does not change the attempt and does not choose a job state.

`aic job logs -f` repeats this read from the caller's offset. The launcher does not gain a subscription stream for that flag.

`ReadLog` is field 15 of `ClientFrame`. `ReadLogReply` is field 17 of `LauncherFrame`. A reply carries at most `min(max_bytes, frame payload limit minus the reply envelope)`. The frame payload limit is the existing 1 MiB bound.

### What stays open

- Execution-journal durability beyond this process. The in-memory slot is the only M1 evidence. A launcher restart loses it. The broker must not launch the attempt again when it cannot tell whether the attempt ran.
- Heartbeat timing and reconnect backoff.
- Host-side log retention after the container is removed. Retrieval while that container still exists is ADR-0018. The live offset read above is the M3 rule.
- A job running as root with `CAP_SYS_PTRACE`. Channel isolation in M1 applies to a non-root uid and to a root job without that capability. FR-32 is the reason a hostile root job is outside this claim.
- A read is bounded by the caller's `max_bytes` and by the existing 1 MiB frame payload limit minus the reply envelope. No separate retention cap is selected.

## Consequences

**Benefits:** M1 can implement one schema in both languages. Session fencing, attempt dedup, and the separation of `ACCEPTED` from `STARTED` are testable without the database.

**Costs:** the epoch and the attempt record die with the process. Operators can mistake a fresh launcher instance for a launcher that still holds the old attempt. Gate 9 exists to show that the broker treats a new instance id as unknown.

## Follow-up

This ADR is proposed. The M1 launcher, `internal/launcherclient`, and the spike driver implement it. A failed ADR-0006 gate reopens ADR-0006. It does not silently change these bytes. Accepting this ADR waits on that evidence and on review of the schema itself.

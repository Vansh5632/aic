# ADR-0018: Logs from a Stopped Container

- **Status:** Accepted, 2026-12-29. No qualification run is recorded.
- **Date:** 2026-12-29
- **Scope:** Reading a job log after the launcher can no longer answer, while the container that ran the attempt still exists
- **Related:** ADR-0010 (Launcher Protocol v1), ADR-0011, ADR-0012, ADR-0015, FR-08, FR-11, FR-12, FR-18, FR-24, FR-31, FR-32

## How to read this record

| Kind | Meaning |
| --- | --- |
| Approved decision | Chosen by the owner. Implementation follows it. |
| Specification choice | Required to make a decision executable against the current code. A review can reject the choice without reopening the decision. |

The owner design of 2026-12-28 accepted D4: logs stay until the container that holds them is removed by recreate or delete. They are not copied to host storage.

## Context

ADR-0010 records the live offset read. `ReadLog` in `internal/api/runtime.go` loads the job, loads the attempt, then loads `GetLatestRuntime` for the job's environment. If that container is not running, the call returns `FailedPrecondition` with `log reads after the container stops are outside this milestone`. The launcher is the only reader. The log file is `/run/aic-launcher/<attempt_id>.log`, mode `0600`, in a `0700` directory, written by `BoundedLog` in `launcher/src/log.rs`.

On the lab VM, `docker cp` from a stopped container returned that file. This ADR does not treat that observation as a passed gate. The qualification run for this decision has not been written.

These facts about the current code shape the decisions:

- `attempts.runtime_generation` is nullable. The journal's `ensureAttempt` stores the generation of the runtime that is launching. `admission.AuthorizeLaunch` inserts an attempt and leaves `runtime_generation` NULL. The production launch path uses `ensureAttempt`.
- `runtime_instances` is unique on `(environment_id, generation)` and stores `container_id`. There is no query today that loads one runtime by environment and generation. `GetLatestRuntime` is the query `ReadLog` uses.
- Stop keeps the container. Start of that generation starts the same container. Recreate and delete remove it.
- A start of a stopped container runs `/aic-launcher` again. The new process does not remember the old attempt. `BoundedLog::open` is not called until a new `Launch`, and that call truncates only the new attempt's file.
- Live `complete` is true only when the attempt is terminal, the log pipe has reached EOF, and `next_offset` equals the bytes written. Live `truncated` is true only when `log_bytes_dropped` is greater than 0. A file whose size equals `log_max_bytes` is not truncated unless further bytes were discarded.
- `log_bytes_dropped` lives in the launcher process. It is not a column on `attempts` or `jobs`.
- The Docker archive API used by `github.com/moby/moby/client` v0.6.3 is `CopyFromContainer`. It returns a tar stream. It has no offset and no length.
- The public reply is still `ReadLogResponse`: `data`, `next_offset`, `complete`, `truncated`. No proto change is required.
- FR-18 and FR-31 exclude undeclared writable-layer data from the durability guarantee. ADR-0015 leaves container writable layers and container logs out of the export.

`ReadLog` today uses the environment's latest runtime. After a recreate that runtime is a new container. The old attempt is unknown to the new launcher. The live path does not return the new job's log for the old job. It also does not look at the container that actually ran the old attempt. After recreate that old container is gone, so the practical result is a failed read. The lookup is still wrong: a later container must never be searched for an earlier attempt's file name.

## Decision

While the launcher for that attempt can answer, the live read in ADR-0010 stays the source. When that launcher cannot answer, and the container that ran the attempt still exists, the broker copies the log file out of that container and serves the same offset contract. The copy is a read. It creates no operation row.

This extends ADR-0010. It does not replace the live protocol, the frame format, or `aic job logs -f` as a repeated offset read.

### D1 — Which runtime and container

The attempt names the runtime. The lookup uses `attempts.environment_id` and `attempts.runtime_generation`. It loads the `runtime_instances` row with that pair, then uses that row's `container_id`. The attempt id used as the file name comes from the database. The caller supplies only the job id.

The environment's latest runtime is not used for a log read.

When `runtime_generation` is NULL, the platform cannot name the container that ran the attempt. The read returns `FailedPrecondition` with `attempt has no runtime generation`. It does not fall back to the latest runtime. A production attempt created by `ensureAttempt` has a generation. A NULL row is refused.

When the runtime row is missing, `container_id` is empty, or Docker reports the container not found, the read returns `NotFound` with `log no longer available`. Recreate and delete take this path for every attempt of the removed generation.

When the named container exists, the broker inspects it.

- If it is running, `ReadLog` uses the live launcher read, as today, against that container.
- If it is not running, `ReadLog` uses the archive read in D2.
- If the live read fails because the container stopped between the inspect and the attach, `ReadLog` inspects again. A stopped container takes the archive read. A missing container returns `log no longer available`.
- If the container is running and the launcher returns `UNKNOWN_ATTEMPT`, the archive read is used on that same container. A start of a stopped container creates a new launcher process. The old attempt's file remains in that container's filesystem until something replaces or removes it. The new launcher does not delete it. Serving `UNKNOWN_ATTEMPT` while the file is still there would hide a log that the owner design D4 still keeps.

The archive fallback is not used for a different generation. A new container is not searched for an old attempt id.

### D2 — Archive contract

The broker is the only package that opens the Docker client (FR-24). The copy lives in `internal/broker`. The API handler does not extract an archive and does not open Docker.

The source path is `/run/aic-launcher/<attempt_id>.log`. `attempt_id` must match the launcher rule: one path segment of `^[A-Za-z0-9._-]{1,128}$`. Any other value is refused before Docker is called.

The container's content is untrusted. A root process in the container can replace the file, including after the job user is barred from `/run/aic-launcher`. FR-32 still applies: this is not a sandbox claim. The reader still refuses a replacement that is not the expected regular file.

The broker calls `CopyFromContainer` and reads the tar stream in memory. It never extracts to disk. It never follows a link.

The archive is accepted only when all of the following hold:

- There is exactly one member.
- That member's base name is `<attempt_id>.log`.
- The member is a regular file. A directory, a symlink, a hard-link member, a device, a FIFO, or any other type is refused.
- `PathStat` from the copy, when present, also describes a regular file and has an empty `LinkTarget`.
- The member size and the bytes actually read are at most the job's `log_max_bytes`. A larger member is refused. The launcher never writes more than that limit. A larger file is not the launcher's log.
- The tar stream is bounded. The reader consumes at most `log_max_bytes` of file content plus a fixed tar framing allowance of 8192 bytes, then one extra byte to detect overflow. An overflow is refused. Memory stays bounded by that cap.

A missing path is `log no longer available`. A refused archive is `FailedPrecondition` with `log archive refused`. The two errors stay distinct. A Docker failure that is not "not found" stays an internal error.

Specification choice: Docker's `PathStat` has no link count. A hard link whose other name is outside this archive can arrive as a regular-file member. The type-flag check refuses a tar hard-link member. It cannot prove `nlink == 1`. The residual case is recorded here rather than treated as detected.

### D3 — Offset, `max_bytes`, and repeated reads

The archive API has no offset. Each archive read copies the whole accepted file, then returns the same data window the live launcher would return: at most `min(max_bytes, 1048576 - 256)` bytes starting at `offset`. `max_bytes` of 0 is refused. An offset past the end returns empty `data` and leaves `next_offset` equal to `offset`. The `truncated` flag on this path follows D4, not the live dropped-byte count.

No cache is added. A cache would keep writable-layer bytes on the host, which the owner design D4 rejected, and would need a lifetime tied to container removal.

The cost is accepted. A client that pages a log of size `N` with window `W` causes about `ceil(N / W)` full copies of that file. `aic job logs` uses a default window of 64 KiB. `aic job logs -f` on a stopped container finishes after the reader has consumed the file, so it does not keep copying. Concurrent readers each copy. That cost is the price of having no host copy.

The live path is unchanged. While the original launcher can answer, it still seeks in the file and does not copy through Docker.

### D4 — `complete` and `truncated`

The design sentence that `complete` is true on every stopped reply does not match the live reader. Live `complete` means this reader has seen every byte that will ever be written. Setting `complete` true on the first stopped read would make `aic job logs -f` stop after one window, even when more bytes remain.

On the archive path, `truncated` is true when the file has reached `log_max_bytes`, and a log of exactly that size is also reported as truncated.

`write_all_bounded` in `launcher/src/log.rs` increments `dropped` only when `written` has already reached `max`. So `dropped > 0` implies that the file size equals `log_max_bytes`. The archive path cannot see `dropped`. It uses the size:

- size `< log_max_bytes`: nothing was discarded by the limit, so `truncated` is false, and this is certain.
- size `== log_max_bytes`: output may have been discarded, so `truncated` is true. It can over-report for a log that is exactly that size. It never misses a discard by the limit.

An unnecessary warning is acceptable. A missing one is not.

On the archive path, `truncated` means output may have been cut off at the limit. It says nothing about output lost because the launcher was killed.

The archive reply uses these rules:

- `complete` is true when `next_offset` equals the accepted file size. The launcher that wrote the file is gone, or it no longer knows the attempt, so it will write no further bytes to that file. If the launcher was killed before it finished writing, the file may be shorter than the job's output. `complete` still means no further bytes will appear. It does not mean the job's full output was captured.
- `truncated` is true when the accepted file size equals the job's `log_max_bytes`, and false when the size is smaller. A larger file is refused by D2.

The live path is unchanged. While the original launcher can answer, `truncated` still means `log_bytes_dropped > 0`.

### D5 — Races

- **Stop between inspect and live read.** Covered in D1. The archive read is the retry. The old milestone refusal is not returned.
- **Remove during the copy.** Docker not-found becomes `log no longer available`. A partial tar is discarded. Nothing is extracted.
- **Restart during the copy.** The copy may still succeed, because start keeps the same container filesystem. If the copy fails, `ReadLog` inspects again. A running container retries the live read, then the archive fallback if the launcher does not know the attempt. A missing container returns `log no longer available`.
- **Start of the same container.** The container id and generation stay the same. A new launcher starts. The old log file remains unless a later process replaces it. D1 serves that file through the archive fallback when the live launcher does not know the attempt.
- **Recreate.** A new generation and a new container are allocated. The old container is removed. The old attempt still names the old generation. The read returns `log no longer available`. The new container is not opened for that attempt.

### D6 — Errors and `aic job logs -f`

| Condition | Code | Message |
| --- | --- | --- |
| Job has no attempt | `FailedPrecondition` | `job has no attempt` |
| `runtime_generation` is NULL | `FailedPrecondition` | `attempt has no runtime generation` |
| Container removed, path missing, or runtime has no container id | `NotFound` | `log no longer available` |
| Archive is not exactly one expected regular file, or content is oversized | `FailedPrecondition` | `log archive refused` |
| Live launcher or Docker failure that is not one of the rows above | existing mapping | existing text |

`aic job logs -f` already retries only `FailedPrecondition` whose text contains `no attempt`, and only while the job is not terminal. `log no longer available` ends the follow. `log archive refused` ends the follow. After a stop, the archive reply sets `complete` when the reader has consumed the file, so `-f` exits 0.

No CLI change is required for that ending. The current `-f` loop already returns any error other than "no attempt".

### D7 — This is not durable storage

A successful stopped read means the bytes were still in that container when Docker copied them. It does not mean they will still be there later. Recreate, delete, a replaced file, a wiped `/run`, or loss of the container loses them. FR-18 and FR-31 stay in force. Backup does not export the writable layer (ADR-0015).

The owner can be misled if the CLI or the requirement text calls this retention. The requirement text after approval must say the read is best-effort while that container exists, and that FR-18 still excludes the writable layer.

A workload image that mounts a tmpfs on `/run` loses the file when the container stops. The lab image used by the M3 gates is `alpine:latest`. The `docker cp` observation was on that lab VM. This ADR does not claim every image keeps `/run` in the writable layer. The qualification run records the image it used.

## Requirement and ADR sentences that change after approval

ADR-0010 now points here. `REQUIREMENTS.MD` is unchanged until M9 closes. The replacements below are the exact text to apply later. Shared status documents owned by another lane stay unchanged.

**FR-08**, current sentence:

> Job log access in M3 is the live launcher read in ADR-0010. Retention after the launcher is gone, and reads from a stopped container, are not part of that access.

Replacement:

> Job log access is the live launcher read in ADR-0010 while that launcher can answer, and the archive read in ADR-0018 while the container that ran the attempt still exists. The archive read is not durable storage. FR-18 still excludes undeclared writable-layer data.

**FR-11**, current sentences:

> While the launcher for that attempt can answer, the log is the attempt-specific offset read in ADR-0010.

> Long-term retention, and retrieval after the container has stopped, are outside M3.

Replacement:

> While the launcher for that attempt can answer, the log is the attempt-specific offset read in ADR-0010. When that launcher cannot answer and the container that ran the attempt still exists, the log is the archive read in ADR-0018. `log_max_bytes` is required. Output past that limit is discarded and does not block or terminate the job. The archive read does not copy the log to host storage. Recreate or delete of that container ends the read. FR-18 still excludes the writable layer.

**FR-12**, current sentences:

> Log access is a bounded read at a caller-supplied offset. Each reader supplies its own offset. The reply reports completion and truncation. `aic job logs -f` repeats that read. It is not a second log stream.

Replacement: keep those sentences, and add:

> The same reply is used for the archive read in ADR-0018. A missing container is reported as `log no longer available`. `complete` on that path means this reader has consumed the file that remains. `truncated` on that path is true when the file size equals `log_max_bytes`. That means output may have been cut off at the limit. It says nothing about output lost because the launcher was killed.

**Open-items list** in `REQUIREMENTS.MD`, current sentence:

> Log retention after the launcher process is gone, including after environment deletion, and log retrieval from a stopped container. The live offset read is in scope for M3. Retention is not.

Replacement:

> Host-side log retention after the container is removed, including after environment deletion, stays out of scope. Retrieval from a stopped container, while that container still exists, is ADR-0018. The live offset read remains ADR-0010.

**ADR-0010**, after approval, needs a pointer, not a rewrite of the live protocol. The sentences that become historical are:

> Retention after that process is gone, and any read after the container has stopped, are outside M3.

> Log retention after the launcher process is gone, and retrieval from a stopped container. The live offset read above is the M3 rule.

Replacement pointer:

> Retrieval after the launcher can no longer answer, while the container that ran the attempt still exists, is ADR-0018. Host-side retention after that container is removed stays open.

## Alternatives rejected

| Alternative | Reason |
| --- | --- |
| Copy logs to host storage | Owner design D4. Needs quotas, cleanup, and a backup rule. |
| Keep using the environment's latest runtime | After recreate that is a different container. An old attempt id must not be resolved there. |
| Fall back to the latest runtime when `runtime_generation` is NULL | The same wrong-container bug, on a row that cannot name its runtime. |
| Read only while the container is stopped | A start of the same container leaves the file in place and starts a launcher that does not know the old attempt. Owner design D4 keeps the log until the container is removed. |
| `docker exec cat` | The container is stopped, so exec cannot run. |
| Extract the tar to a host directory | Writes untrusted container content onto the host. |
| Follow a symlink or accept a directory | The replacement can point at another file, including a credential path. |
| Report `truncated` false on every archive read | A discard by the limit would be silent. Size equal to `log_max_bytes` can over-report an exact-size log. An unnecessary warning is acceptable. A missing one is not. |
| Set `complete` true on every stopped reply | `aic job logs -f` would stop before the reader had consumed the file. |
| Cache the copied file in `aicd` | Host retention by another name. Owner design D4 rejected that. |
| Persist `log_bytes_dropped` in this change | Needs a migration. This lane has none. |
| Change the launcher protocol | The live path already works. Stopped containers cannot run the launcher. |
| Use Docker's container stdout logs | Those are the launcher's control stream, not the job log. ADR-0010 keeps job output in the attempt file. |

## Consequences

An owner can read a finished job's log after `env stop`, and after a later start of the same container, until recreate or delete removes that container. The cost is a full file copy on every archive read, a truncation warning that can fire for a log that is exactly `log_max_bytes`, and a read that can disappear with the writable layer. The archive `truncated` flag does not report output lost because the launcher was killed.

The live protocol stays. The public `ReadLog` messages stay. No migration is required.

## Follow-up

This ADR is accepted. No qualification run is recorded. The VM gates in `docs/superpowers/plans/2026-12-29-stopped-logs.md` stay unrun until a file under `docs/qualification/` records them.

# Logs from a stopped container

> **For agentic workers:** Do not start this plan until ADR-0018 is accepted. Write the failing test first, see it fail for the expected reason, then implement. Do not edit a file this lane does not own. Report that file instead. Do not run VM gates on the development host. Do not write a qualification record unless the VM run happened.

**Goal:** Serve the existing `ReadLog` offset contract after the launcher can no longer answer, while the container that ran the attempt still exists.

**Architecture:** `ReadLog` looks up the runtime named by the attempt. A running container still uses the live launcher read. A stopped container, or a running container whose launcher does not know the attempt, uses `internal/broker` to copy `/run/aic-launcher/<attempt_id>.log` through Docker's archive API. The tar is checked in memory. Nothing is extracted to disk. No cache. No migration. No proto change.

**Tech stack:** Go, `github.com/moby/moby/client` v0.6.3 `CopyFromContainer`, existing SQLite queries plus one new lookup, `aic job logs`.

**ADR:** `docs/adr/0018-logs-from-stopped-containers.md`

**Do not commit** unless the owner asks.

---

## Ownership

This lane owns `ReadLog` in `internal/api/runtime.go`, a new `internal/broker/logs.go`, ADR-0010, ADR-0018, and `test/qualification/logs/`.

These files are required and are not in that list. Do not edit them until the owner allows it:

| File | Change |
| --- | --- |
| `internal/store/query/query.sql` | Add `GetRuntimeByEnvironmentGeneration`. |
| `internal/store/sqlcgen/*` | Regenerated. Never merged by hand. |
| `internal/api/server.go` | Pass the broker log reader into `RuntimeAPI`. |
| `internal/api/runtime.go` | The `RuntimeAPI` struct lives here. Adding a field is part of `ReadLog`. |
| `cmd/aicd/main.go` | Wiring only: construct the broker client already opened, pass it as the log reader. |
| `REQUIREMENTS.MD` | FR-08, FR-11, FR-12, and the open-items sentence, after rebase on the closed M9 commit. |
| `docs/adr/0010-launcher-protocol-v1.md` | Pointer to ADR-0018, after approval. |
| `ARCHITECTURE.MD`, `AGENTS.md`, `docs/implementation-roadmap.md` | Open-item sentences. Lane C owns these. |

`cmd/aic/runtime.go` needs no change if the error strings in ADR-0018 are used. `-f` already ends on any error other than `no attempt`.

Prefix host tests with `GOFLAGS=-p=4 CARGO_BUILD_JOBS=4`.

---

## Task 1 — Archive parser refuses anything but one regular file

**Files:** `internal/broker/logs.go`, `internal/broker/logs_test.go`

**Functions:** `parseAttemptLog(r io.Reader, attemptID string, logMaxBytes int64) ([]byte, error)`

Write these tests first. Each builds a tar in memory.

1. `TestFR12ParseAttemptLogAcceptsOneRegularFile`  
   One regular member named `abc.log` with body `hello`. Expect `hello`.
2. `TestFR12ParseAttemptLogRefusesSymlink`  
   One symlink member named `abc.log`. Expect `errLogArchiveRefused`.
3. `TestFR12ParseAttemptLogRefusesHardLink`  
   One hard-link member named `abc.log`. Expect `errLogArchiveRefused`.
4. `TestFR12ParseAttemptLogRefusesDirectory`  
   One directory member named `abc.log`. Expect `errLogArchiveRefused`.
5. `TestFR12ParseAttemptLogRefusesExtraEntry`  
   Two regular members. Expect `errLogArchiveRefused`.
6. `TestFR12ParseAttemptLogRefusesWrongName`  
   One regular member named `other.log`. Expect `errLogArchiveRefused`.
7. `TestFR12ParseAttemptLogRefusesOversizedContent`  
   One regular member of `logMaxBytes+1` bytes. Expect `errLogArchiveRefused`.
8. `TestFR12ParseAttemptLogRefusesEmptyArchive`  
   Empty tar. Expect `errLogArchiveRefused`.

The parser never writes a file. Bound the reader as ADR-0018 D2.

```sh
GOFLAGS=-p=4 go test ./internal/broker -count=1 -run 'TestFR12ParseAttemptLog'
```

Expected before the implementation: FAIL, `parseAttemptLog` undefined.

Then implement `parseAttemptLog`, `errLogArchiveRefused`, and `validAttemptID`. Re-run. Expected: PASS.

---

## Task 2 — Copy from a container, still in memory

**Files:** `internal/broker/logs.go`, `internal/broker/logs_test.go`

**Functions:** `(*Client).CopyAttemptLog(ctx, containerID, attemptID string, logMaxBytes int64) ([]byte, error)`

`CopyAttemptLog` calls `CopyFromContainer` with `/run/aic-launcher/<attempt_id>.log`, refuses a non-regular `PathStat` or a non-empty `LinkTarget`, then calls `parseAttemptLog`. Map Docker not-found to `ErrNotFound`. Do not extract to disk.

Unit tests cannot open Docker on this host as a qualification claim. Add:

9. `TestFR12CopyAttemptLogRejectsBadAttemptID`  
   `CopyAttemptLog` with attempt id `../x`. Expect refusal before any Docker call. The test uses a `Client` with a nil inner client only if the id check runs first. If that is awkward, test `validAttemptID` as `TestFR12ValidAttemptIDRejectsPath`.

```sh
GOFLAGS=-p=4 go test ./internal/broker -count=1 -run 'TestFR12'
```

The VM gate later copies from a real stopped container.

---

## Task 3 — Window, complete, and truncated

**Files:** `internal/broker/logs.go`, `internal/broker/logs_test.go`

**Functions:** `sliceArchiveLog(data []byte, offset, maxBytes uint64, logMaxBytes int64) (window []byte, next uint64, complete bool, truncated bool, err error)`

10. `TestFR12SliceArchiveLogHonorsOffsetAndComplete`  
    Data `abcdefghij`, `log_max_bytes` 32, offset 4, max 100. Expect `efghij`, next 10, complete true, truncated false.
11. `TestFR12SliceArchiveLogIncompleteWindow`  
    Same data and limit, offset 0, max 3. Expect `abc`, next 3, complete false, truncated false.
12. `TestFR12SliceArchiveLogExactSizeIsTruncated`  
    Data of length 32, `log_max_bytes` 32. Expect truncated true.
13. `TestFR12SliceArchiveLogBelowLimitIsNotTruncated`  
    Data of length 31, `log_max_bytes` 32. Expect truncated false.
14. `TestFR12SliceArchiveLogRejectsZeroMaxBytes`  
    maxBytes 0. Expect error.
15. `TestFR12SliceArchiveLogCapsAtFrameLimit`  
    maxBytes larger than `1048576-256`. Returned window length is at most `1048576-256`.

```sh
GOFLAGS=-p=4 go test ./internal/api -count=1 -run 'TestFR12SliceArchiveLog'
```

---

## Task 4 — Runtime lookup by attempt generation

**Files:** `internal/store/query/query.sql` (not owned), regenerated sqlc, `internal/api/runtime.go`, `internal/api/runtime_log_test.go`

**Query to add, once allowed:**

```sql
-- name: GetRuntimeByEnvironmentGeneration :one
SELECT id, environment_id, project_id, generation, created_at, container_id, launcher_instance_id,
  sidecar_container_id, sidecar_cert_serial, sidecar_cert_not_after
FROM runtime_instances
WHERE environment_id = ? AND generation = ?;
```

```sh
sqlc generate
```

**Functions:** `(*RuntimeAPI).ReadLog`, helper `runtimeForAttempt`.

16. `TestFR12ReadLogUsesAttemptRuntimeGeneration`  
    Insert two runtime rows for one environment. The attempt names generation 1. Generation 2 is latest and has a different container id. A fake inspector records the container id. Expect generation 1's container id. This test fails today because `ReadLog` calls `GetLatestRuntime`.
17. `TestFR12ReadLogRefusesNullRuntimeGeneration`  
    Attempt with NULL `runtime_generation`. Expect `FailedPrecondition` and `attempt has no runtime generation`.

These API tests need a database. Follow `internal/store` test helpers, or build a small sqlite fixture in `internal/api`. `RuntimeAPI` already uses `r.Admission.DB`.

```sh
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/api -count=1 -run 'TestFR12ReadLog'
```

---

## Task 5 — Stopped container uses the archive read

**Files:** `internal/api/runtime.go`, `internal/api/runtime_log_test.go`

**Functions:** `ReadLog`, new field `Logs` on `RuntimeAPI` with method `CopyAttemptLog`.

18. `TestFR12ReadLogStoppedContainerReturnsFileBytes`  
    Fake inspect reports not running. Fake copy returns `hello-m3`. The job's `log_max_bytes` is larger than that body. Expect those bytes, `complete` true when the window covers the file, `truncated` false.
19. `TestFR08ReadLogRemovedContainerIsGone`  
    Fake inspect or copy returns not found. Expect `NotFound` and `log no longer available`.
20. `TestFR12ReadLogRefusedArchiveIsNotGone`  
    Fake copy returns `errLogArchiveRefused`. Expect `FailedPrecondition` and `log archive refused`.
21. `TestFR18ReadLogStoppedDoesNotClaimDurability`  
    The success path returns bytes. The test name records that this is still a writable-layer read. No extra field is added to the reply.

Live path stays: if inspect reports running, dial the launcher. Do not copy while the live launcher answers.

```sh
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/api -count=1 -run 'TestFR12ReadLog|TestFR08ReadLog|TestFR18ReadLog'
```

---

## Task 6 — Races and a restarted launcher

**Files:** `internal/api/runtime.go`, `internal/api/runtime_log_test.go`

22. `TestFR12ReadLogStopBetweenInspectAndLiveRead`  
    First inspect reports running. Live dial fails. Second inspect reports stopped. Fake copy returns the file. Expect the file bytes.
23. `TestFR12ReadLogUnknownAttemptFallsBackToArchive`  
    Inspect reports running. Live `ReadLog` returns unknown attempt. Fake copy returns the old file. Expect the old file. This is the start-after-stop case.
24. `TestFR12ReadLogDoesNotSearchLatestRuntimeAfterRecreate`  
    Covered by test 16 if the fake copy is keyed by container id. Add an assertion that generation 2's container is never copied.

```sh
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/api -count=1 -run 'TestFR12ReadLog'
```

---

## Task 7 — Wire the broker reader

**Files:** `internal/api/server.go` (not owned), `cmd/aicd/main.go` (wiring only)

`NewGRPCServer` currently builds `RuntimeAPI{Admission, Loop}`. After the owner allows `server.go`, pass the log reader. `main.go` already constructs `broker.Client`. Add only the wiring line.

No new daemon flag.

```sh
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/api ./internal/broker ./cmd/aicd -count=1
```

---

## Task 8 — Host unit bar

```sh
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test
```

Expected: pass. This is not a VM gate.

---

## Task 9 — VM gates

Write `test/qualification/logs/gates.sh` only after the code exists. The runner already finds `test/qualification/<name>/gates.sh`. `SUITES=logs` is the feature suite. This lane does not edit `test/qualification/m9b.sh`.

The script sources `lib.sh`, refuses a host whose name is not `aic-lab`, and prints one `PASS` or `FAIL` line per check. It uses `alpine:latest`, the same image as the M3 gates.

Required PASS lines:

```text
PASS live log read returned the job output
PASS stopped container returned the same bytes as the live read
PASS stopped container honored offset 0
PASS stopped container honored a later offset
PASS stopped container reported complete after the file was consumed
PASS shorter log was not reported truncated after the stop
PASS exact-size log was reported truncated after the stop
PASS overflowed log was reported truncated after the stop
PASS discarded output was reported truncated while the launcher could answer
PASS job logs -f ended after the container stopped
PASS start of the same container still returned the old job log
PASS recreate reported log no longer available
PASS delete reported log no longer available
PASS symlink in place of the log was refused
PASS directory in place of the log was refused
```

Suggested sequence:

1. Create, configure, and start one environment. Run `echo hello-logs`. Read the live log. Stop the environment. Read again. Compare bytes. Read `--offset 0 --max-bytes 5` and a later offset.
2. Run a job that writes fewer than 32 bytes with `--log-max-bytes 32`. Stop. Confirm stderr does not contain `truncated`.
3. Run a job that writes exactly 32 bytes with `--log-max-bytes 32`. Stop. Confirm stderr contains `truncated`.
4. Run `yes` with `--log-max-bytes 32`. Confirm live `truncated`. Stop. Confirm the archive read still reports `truncated`.
5. Start `aic job logs -f` on a running job, stop the environment, and require `-f` to exit 0 with the output.
6. Start the same environment again. Read the old job log. Require the same bytes.
7. Recreate. Read the old job log. Require `log no longer available`.
8. On a stopped container, replace the log with a symlink using a privileged helper only if the gate can do that without granting the job user access. `docker cp` a symlink into the stopped container is enough. Read the log. Require refusal. Repeat with a directory.
9. Delete the environment. Read the log. Require `log no longer available`.

Commands, on the lab VM only, after M9 work is not waiting:

```sh
SUITES=logs M9B_LAB=/home/vansh5632/aic/lab test/qualification/m9b.sh
```

If that runner cannot be used, run `test/qualification/logs/gates.sh` inside the guest with the built binaries beside it, the same way `m3.sh` stages a suite.

Do not write `docs/qualification/` until that run has a real result. A design review does not pass a gate.

Existing suites this feature must not break, after rebase: `m3` and `launcher`.

---

## After approval, documents this lane still does not edit in the ADR phase

ADR-0010 and `REQUIREMENTS.MD` change in the same implementation change as the code, and only after ADR-0018 is accepted. The exact current sentences are listed in ADR-0018.

Lane C owns `ARCHITECTURE.MD`, `AGENTS.md`, and the roadmap. Those open-item sentences stay until that lane, or the owner, updates them:

- `ARCHITECTURE.MD`: `Log retention after the launcher process is gone, and retrieval from a stopped container. The live offset read is recorded in ADR-0010. Heartbeat timing and reconnect backoff for the launcher channel remain open.`
- `AGENTS.md` table: `Log retention, and retrieval from a stopped container` / `Any work that keeps logs after the launcher exits`
- `docs/implementation-roadmap.md` table: the same item
- `docs/implementation-roadmap.md` M3.3: `Long-term retention and reads from a stopped container are outside this milestone.`

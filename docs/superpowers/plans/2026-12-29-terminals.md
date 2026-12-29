# Interactive terminals implementation plan

> **For agentic workers:** ADR-0016 must be accepted before any task below. Write the failing test first. See it fail for the expected reason. Then implement. Do not invent a grace, a cap, or a buffer size. Do not run VM gates on the development host. Prefix builds and tests with `GOFLAGS=-p=4 CARGO_BUILD_JOBS=4`. Do not commit unless the owner asks.

**Goal:** `aic env terminal <name> [-- command]` opens one non-reconnectable shell in a running environment, as ADR-0016 records.

**Architecture:** `TerminalService` is one bidirectional stream. `internal/api` checks admission and the barrier. `internal/broker` starts a non-TTY `docker exec` of `/aic-launcher terminal` as the project user. The wrapper owns the PTY and hangup. `scan_job` skips a foreign exec tree without treating PID 1 as that tree.

**Tech stack:** Existing Go gRPC API, existing `github.com/moby/moby/client` exec calls, existing static `aic-launcher` with `libc` only.

**Worktree:** `/home/vansh5632/aic/.worktrees/feat-terminals` on `feat-terminals`.

**Do not start** until the owner accepts `docs/adr/0016-interactive-terminals.md`.

---

## Owner decisions this plan implements

Read ADR-0016. The points that change code:

- Non-TTY `docker exec` of the wrapper. No launcher protocol change.
- No operation row. Never retry an open.
- Wrapper as the project user. Hangup on stdin EOF.
- `scan_job` parent-chain skip that stops at PID 1.
- Required flags: `--terminal-hangup-grace`, `--terminal-max-per-environment`, `--terminal-max-message-bytes`, `--terminal-output-buffer-bytes`.
- Optional `TERM` only.

Lab fixture numbers are not in this plan. The owner sets them. The gate script reads them from the environment and fails if they are missing.

## Files

| Path | Action |
| --- | --- |
| `proto/api/v1/terminal.proto` | Create. Full text is below. |
| `launcher/src/terminal.rs` | Create. Wrapper. |
| `launcher/src/reap.rs` | Change `scan_job`. Add a parent-chain helper that tests can feed. |
| `launcher/src/main.rs` | Dispatch `terminal`. |
| `launcher/src/lib.rs` | Add `mod terminal` and `pub use terminal::run_terminal`. **Not in the lane ownership table.** See the note at the end. |
| `internal/broker/terminal.go` | Create. Exec create, attach, inspect. |
| `internal/broker/terminal_test.go` | Create. |
| `internal/api/terminal.go` | Create. Stream handler. |
| `internal/api/terminal_test.go` | Create. |
| `cmd/aic/terminal.go` | Create. CLI. |
| `cmd/aic/catalog.go` | Add the `aic env terminal` registration line. |
| `cmd/aicd/main.go` | Required flags and `RegisterTerminalServiceServer`. Wiring only. |
| `cmd/aicd/barrier_rpc_test.go` | Classify the stream RPC. Register the service. |
| `lab/pool-args.sh` | Append the four flags from lab fixture variables. Fail if a variable is empty. |
| `test/qualification/terminal/gates.sh` | Create after the owner sets fixture numbers. Full text is below. |
| `docs/adr/0016-interactive-terminals.md` | Status stays Proposed until the owner accepts it. |

`proto/launcher/v1` does not change. `internal/lifecycle` does not change. `NewGRPCServer` in `internal/api/server.go` does not change: `main.go` registers `TerminalService` the same way it registers exposure and backup.

## Proposed `proto/api/v1/terminal.proto`

```protobuf
syntax = "proto3";

package api.v1;

option go_package = "github.com/vansh5632/aic/gen/go/api/v1;apiv1";

// TerminalService opens one interactive session. There is no reconnect.
service TerminalService {
  rpc Session(stream SessionRequest) returns (stream SessionResponse);
}

message SessionRequest {
  oneof body {
    TerminalOpen open = 1;
    TerminalInput input = 2;
    TerminalResize resize = 3;
  }
}

message TerminalOpen {
  string project_id = 1;
  string name = 2;
  repeated string argv = 3;
  uint32 rows = 4;
  uint32 cols = 5;
  string term = 6;
}

message TerminalInput {
  bytes data = 1;
}

message TerminalResize {
  uint32 rows = 1;
  uint32 cols = 2;
}

message SessionResponse {
  oneof body {
    TerminalOutput output = 1;
    TerminalExit exit = 2;
  }
}

message TerminalOutput {
  bytes data = 1;
}

message TerminalExit {
  int32 exit_code = 1;
  int32 term_signal = 2;
}
```

`buf lint` STANDARD expects `SessionRequest` and `SessionResponse` for `rpc Session`. Do not add uid, gid, container id, working directory, or an environment map.

---

## Task 1: schema

**Files:** create `proto/api/v1/terminal.proto` with the text above.

**Failing test:** none in Go yet. `buf lint` fails until the file exists and matches STANDARD.

**Commands:**

```bash
buf lint
buf generate
```

`gen/**` is regenerated, never merged by hand.

**Done when:** `buf lint` passes and `gen/go/api/v1/terminal*.go` exists.

---

## Task 2: `scan_job` parent chain

**Files:** `launcher/src/reap.rs`

**Functions:**

- Keep `read_ppid_pgrp`.
- Add `fn foreign_exec_tree(pid: i32, table: &impl Fn(i32) -> Option<(i32, i32)>) -> EscapeClass` where `EscapeClass` is `Skip`, `Escaped`, or `JobGroup` is not needed: the helper returns whether the process is in a foreign exec tree, and whether the walk failed.
- Change `scan_job` to use that helper. Skip PID 1. Skip `ppid == 0`. Skip a process whose walk reaches a `ppid == 0` ancestor whose pid is not 1. If a parent is missing, count escaped. If the walk reaches PID 1, apply the current group check.

**Failing tests** in `launcher/src/reap.rs` (`#[cfg(test)]`):

1. `scan_job_pid1_is_not_a_foreign_exec_root`  
   Table: pid 1 ppid 0; pid 40 ppid 1 pgrp 40. `foreign_exec_tree(40)` is false. A literal walk to any ppid-0 ancestor would return true and fail this test.

2. `scan_job_skips_child_of_ppid0_exec`  
   Table: pid 1 ppid 0; pid 50 ppid 0; pid 51 ppid 50. `foreign_exec_tree(51)` is true.

3. `scan_job_missing_parent_counts_as_escaped`  
   Table: pid 60 ppid 99, and pid 99 is absent. The helper reports a failed walk. `scan_job` must treat that as escaped.

4. `scan_job_job_escape_still_counts_when_terminal_exists`  
   Table: pid 1 ppid 0; pid 50 ppid 0; pid 51 ppid 50; pid 70 ppid 1 pgrp 99. Job pgid 7. Process 70 is escaped. Process 51 is skipped.

**Command:**

```bash
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 cargo test -p aic-launcher scan_job -- --nocapture
```

**Done when:** those four tests pass. Today's `scan_job` fails test 2 if pointed at a live exec child, and a literal PID-1 walk fails test 1.

---

## Task 3: wrapper process

**Files:** `launcher/src/terminal.rs`, `launcher/src/main.rs`, `launcher/src/lib.rs`

**Functions:**

- `main.rs`: if `args[1] == "terminal"`, call `aic_launcher::run_terminal` with the remaining args. Keep `--version` and the PID 1 path.
- `run_terminal(args) -> Result<(), String>`
- `parse_terminal_args`
- `open_pty`
- `spawn_session`
- `pump_until_eof`
- `hangup_descendants(grace_ms)`
- `read_frame` / `write` master

**Failing tests** in `launcher/src/terminal.rs`:

1. `terminal_rejects_missing_grace_ms`  
   `parse_terminal_args(["terminal"])` is an error.

2. `terminal_frame_resize_is_four_bytes`  
   A type-2 frame with length 3 is rejected.

3. `terminal_frame_rejects_oversize_against_a_caller_limit`  
   The test passes the limit. There is no default in the parser beyond "length must be present".

4. `terminal_default_argv_is_bin_sh`  
   Args with `--grace-ms 1 --rows 24 --cols 80 --` and no command yield `/bin/sh`.

Host unit tests do not open a real container PTY. PTY, `NoNewPrivs`, and hangup are VM gates.

**Command:**

```bash
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 cargo test -p aic-launcher terminal -- --nocapture
```

**Done when:** the four tests pass, and `cargo build --release --target x86_64-unknown-linux-musl` still produces a static binary.

---

## Task 4: broker exec

**Files:** create `internal/broker/terminal.go` and `internal/broker/terminal_test.go`

**Functions:**

- `type TerminalSpec struct { ContainerID, User string; Argv []string; GraceMs uint64; Rows, Cols uint32; Term string }`
- `func (c *Client) StartTerminal(ctx, spec) (*TerminalSession, error)`  
  `ExecCreate` with `Tty: false`, `AttachStdin/Stdout/Stderr: true`, `Privileged: false`, `User` set, `Cmd` built as `/aic-launcher terminal --grace-ms ...`. Then `ExecAttach` with `TTY: false`. Demux stdout and stderr with `stdcopy.StdCopy`, as `Attach` already does. Do not pass `ConsoleSize`.
- `func (s *TerminalSession) CloseStdin()`
- `func (s *TerminalSession) Close()`
- `func (c *Client) InspectTerminal(ctx, execID) (TerminalState, error)` using `ExecInspect`

The broker does not resolve project names. The caller supplies container id and `User`.

**Failing tests:**

1. `TestTerminalExecCreateRefusesEmptyUser`  
   Empty `User` returns an error and does not call Docker. Use a fake only if the rest of the package already fakes Docker; otherwise test the validation function `func terminalCreateOptions(spec) (client.ExecCreateOptions, error)`.

2. `TestTerminalExecCreateSetsTtyFalse`  
   Options have `Tty == false`, `AttachStdin == true`, `Privileged == false`.

3. `TestTerminalExecCreateDoesNotSetConsoleSize`  
   Non-TTY create leaves console size unused.

4. `TestFR23TerminalExecCmdIsLauncherTerminal`  
   `Cmd[0]` is `/aic-launcher` and `Cmd[1]` is `terminal`. The command list contains no sidecar path.

**Command:**

```bash
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 go test ./internal/broker -count=1 -run 'Terminal|FR23Terminal'
```

**Done when:** those tests pass. No other package opens the Docker client.

---

## Task 5: API stream

**Files:** create `internal/api/terminal.go` and `internal/api/terminal_test.go`

**Types and functions:**

- `type TerminalAPI struct { UnimplementedTerminalServiceServer; Admission; Loop; Files *storage.Service; Docker TerminalRuntime; Config TerminalConfig }`
- `type TerminalConfig struct { HangupGrace time.Duration; MaxPerEnvironment int; MaxMessageBytes int; OutputBufferBytes int; JobUID, JobGID uint32 }`
- `type TerminalRuntime interface { StartTerminal(...); Inspect(...) }`  
  One to three methods. The real `*broker.Client` satisfies a small adapter in `cmd/aicd`.
- `func (t *TerminalAPI) Session(stream) error`
- `func (t *TerminalAPI) authorizeOpen(ctx, open) (containerID, user string, err error)`  
  `Admission.EnvironmentByName`, `store.RequireOpen` or `db.Closed`, desired and observed `RUNNING`, `GetLatestRuntime`, inspect running, identity from `Files.JobIdentity` or `JobUID`/`JobGID`, in-memory cap.
- First message must be `open`. Then pump input and resize as wrapper frames. Copy exec stdout to `output`, bounded by `OutputBufferBytes`. On end, `InspectTerminal` and send `exit`.

The handler does not open Docker or SQLite itself beyond the existing `Admission.DB` pattern already used by `RuntimeAPI.Status`. Prefer `Admission` lookups. Do not add a journal operation.

**Failing tests:**

1. `TestFR13TerminalOpenDoesNotRequireIdleJobSlot`  
   Environment running, job slot occupied in the fake or the database fixture. Open is not refused for FR-13.

2. `TestTerminalFirstMessageMustBeOpen`  
   First message `input` returns `InvalidArgument`.

3. `TestTerminalOpenRejectsCallerUser`  
   There is no user field. A non-empty `term` of `xterm;id` returns `InvalidArgument`.

4. `TestTerminalOpenRefusesClosedBarrier`  
   Barrier closed. Open returns `FailedPrecondition` containing `maintenance`.

5. `TestTerminalOpenRefusesStoppedEnvironment`  
   Observed `STOPPED`. `FailedPrecondition`.

6. `TestTerminalCapIsRequired`  
   `MaxPerEnvironment == 0` refuses construction or refuses open. No default of 1.

7. `TestTerminalDoesNotRetryFailedExec`  
   `StartTerminal` returns an error once. The fake records one call.

**Command:**

```bash
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 CGO_ENABLED=1 go test ./internal/api -count=1 -run 'Terminal|FR13Terminal'
```

**Done when:** those tests pass.

---

## Task 6: CLI

**Files:** create `cmd/aic/terminal.go`. Edit `cmd/aic/catalog.go` to add the command on `envCmd`.

**Functions:**

- `func envTerminalCmd(socketPath, projectID *string) *cobra.Command`  
  Use: `terminal NAME [-- COMMAND...]`. Default command empty, which the server treats as `/bin/sh`.
- Put the local TTY in raw mode when stdin is a terminal. Restore on exit.
- Send `open` with rows and cols from the local window. On `SIGWINCH`, send `resize`.
- Copy stdin to `input`. Copy `output` to stdout. Exit with the remote `exit_code`, or `128+term_signal`.
- Do not send uid, container id, or env pairs. If `TERM` is set in the local process environment, send that value. Do not invent a `TERM` default.

**Failing test:** `cmd/aic` has no unit tests today. The VM gate covers the CLI. If a unit test is added, name it `TestTerminalCLIDoesNotSendUser`.

**Command:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=0 go build -o /tmp/aic-terminal-cli ./cmd/aic
```

**Done when:** `aic env terminal --help` shows the command. The help check can run on the development host.

---

## Task 7: daemon wiring, flags, barrier classification

**Files:** `cmd/aicd/main.go`, `cmd/aicd/barrier_rpc_test.go`, `lab/pool-args.sh`

**`main.go`:**

- Flags: `--terminal-hangup-grace`, `--terminal-max-per-environment`, `--terminal-max-message-bytes`, `--terminal-output-buffer-bytes`. Defaults in `flag` stay the zero value. `requireFlags` lists all four. After parse, refuse a non-positive max, message size, or buffer. Grace may be zero.
- Construct `api.TerminalAPI` with the docker client adapter, `catalog`, `loop`, `files`, and the config.
- After `RegisterBackupServiceServer`, add `apiv1.RegisterTerminalServiceServer(srv, terminals)`.
- No reformatting of existing lines.

**`barrier_rpc_test.go`:**

- Register `TerminalService` on the test server.
- Classify `/api.v1.TerminalService/Session` as mutating. `conn.Invoke` cannot call a stream. Open the stream, send `open`, and expect `FailedPrecondition` with `maintenance`.
- Add the method to `newReply` only if a unary path needs it. The stream path does not use `Invoke`.

**`lab/pool-args.sh`:**

Append:

```bash
  --terminal-hangup-grace "${TERMINAL_HANGUP_GRACE:?TERMINAL_HANGUP_GRACE is required}"
  --terminal-max-per-environment "${TERMINAL_MAX_PER_ENVIRONMENT:?TERMINAL_MAX_PER_ENVIRONMENT is required}"
  --terminal-max-message-bytes "${TERMINAL_MAX_MESSAGE_BYTES:?TERMINAL_MAX_MESSAGE_BYTES is required}"
  --terminal-output-buffer-bytes "${TERMINAL_OUTPUT_BUFFER_BYTES:?TERMINAL_OUTPUT_BUFFER_BYTES is required}"
```

The owner supplies the four values. Do not write numbers into `aicd`.

**Failing tests:**

1. `TestFR66MutatingRPCsRefuseClosedBarrier`  
   After registration, the unclassified-RPC branch fails until Session is classified. That is the existing test name. It must keep passing.

2. `TestTerminalFlagsAreRequired` in `cmd/aicd`  
   Start flag parsing without the four names. `requireFlags` fails. If testing `main` flags is awkward, test a small `func terminalConfig(...) error` that rejects zero max, message size, or buffer, and rejects a missing grace flag through `requireFlags`.

**Commands:**

```bash
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 CGO_ENABLED=1 go test ./cmd/aicd -count=1 -run 'FR66|TerminalFlags'
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test
```

**Done when:** `make test` passes. `aicd` refuses to start without the four flags.

---

## Task 8: VM gates

**Files:** create `test/qualification/terminal/gates.sh` with the script below, after the owner sets the four fixture values.

The m9b runner already maps an unknown suite name to `$1/gates.sh`, so `SUITES=terminal` finds `test/qualification/terminal/gates.sh`.

This lane has no VM permission in the ADR phase. The script is the plan. It is not run here.

**Done when:** a later VM run prints every PASS line below, and a file under `docs/qualification/` records that run. Until that file exists, no gate has passed.

### Gate script

The four `TERMINAL_*` values must be exported by the owner before the run. The script does not supply defaults.

```bash
#!/usr/bin/env bash
# Interactive terminal gates. Run only on the lab VM.
set -u

dir="$(cd "$(dirname "$0")" && pwd)"
cd "$dir"
# shellcheck disable=SC1091
source "$dir/lib.sh"

: "${TERMINAL_HANGUP_GRACE:?TERMINAL_HANGUP_GRACE is required}"
: "${TERMINAL_MAX_PER_ENVIRONMENT:?TERMINAL_MAX_PER_ENVIRONMENT is required}"
: "${TERMINAL_MAX_MESSAGE_BYTES:?TERMINAL_MAX_MESSAGE_BYTES is required}"
: "${TERMINAL_OUTPUT_BUFFER_BYTES:?TERMINAL_OUTPUT_BUFFER_BYTES is required}"

aicd="$dir/aicd"
aic="$dir/aic"
launcher="$dir/aic-launcher"
sidecar="$dir/aic-sidecar"
migrations="$dir/migrations"
image="${TERMINAL_IMAGE:-alpine:latest}"
sidecar_image="${TERMINAL_SIDECAR_IMAGE:-debian:bookworm-slim}"
fails=0
pid=""
socket=""
db=""
ca=""
storage=""
import=""

pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; fails=$((fails + 1)); }

stop_daemon() {
  if [[ -n "$pid" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    pid=""
  fi
}

remove_containers() {
  docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f >/dev/null 2>&1 || true
}

trap 'stop_daemon; remove_containers' EXIT

start_daemon() {
  stop_daemon
  if [[ -z "$socket" ]]; then
    local tmp
    tmp="$(mktemp -d)"
    socket="$tmp/aic.sock"
    db="$tmp/aic.db"
    ca="$tmp/ca"
    storage="$tmp/storage"
    import="$tmp/import"
    mkdir -m 0700 "$storage" "$import" "$ca"
  fi
  "$aicd" \
    --socket "$socket" --db "$db" --migrations "$migrations" \
    --launcher "$launcher" \
    --job-cancel-grace 10s --runtime-stop-grace 15s --termination-verify 5s \
    --job-uid 65534 --job-gid 65534 \
    --sidecar "$sidecar" --sidecar-image "$sidecar_image" \
    --sidecar-cpu-millis 100 --sidecar-memory-bytes 67108864 --sidecar-pids 64 \
    --sidecar-redial 1s --sidecar-cert-lifetime 24h --control-port 7443 --ca-dir "$ca" \
    --storage-root "$storage" --import-root "$import" --git-clone-timeout 60s \
    --terminal-hangup-grace "$TERMINAL_HANGUP_GRACE" \
    --terminal-max-per-environment "$TERMINAL_MAX_PER_ENVIRONMENT" \
    --terminal-max-message-bytes "$TERMINAL_MAX_MESSAGE_BYTES" \
    --terminal-output-buffer-bytes "$TERMINAL_OUTPUT_BUFFER_BYTES" \
    "${LAB_ARGS[@]}" &
  pid="$!"
  for _ in $(seq 1 50); do
    if [[ -S "$socket" ]] && kill -0 "$pid" 2>/dev/null; then
      return 0
    fi
    if ! kill -0 "$pid" 2>/dev/null; then
      return 1
    fi
    sleep 0.1
  done
  return 1
}

aic_cmd() { "$aic" --socket "$socket" "$@"; }

if ! start_daemon; then
  fail "aicd started with the terminal flags"
  exit 1
fi
pass "aicd started with the terminal flags"

ws="$(aic_cmd workspace create termws | awk '{print $1}')"
proj="$(aic_cmd project create --workspace "$ws" termproj | awk '{print $1}')"
aic_cmd env create --project "$proj" web >/dev/null
aic_cmd env config --project "$proj" web --image "$image" --cpu-millis 200 --memory-bytes 67108864 --pids 64 >/dev/null
aic_cmd env start --project "$proj" web >/dev/null

ready=0
for _ in $(seq 1 60); do
  observed="$(aic_cmd env get --project "$proj" "$(aic_cmd env list --project "$proj" | awk '$2=="web"{print $1}')" | awk '{print $4}')"
  if [[ "$observed" == "RUNNING" ]]; then
    ready=1
    break
  fi
  sleep 0.5
done
if [[ "$ready" != 1 ]]; then
  fail "environment web reached RUNNING"
  exit 1
fi
pass "environment web reached RUNNING"

# Input, output, exit code.
out="$(printf 'echo terminal-ok\nexit 7\n' | "$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh)"
status=$?
if [[ "$out" == *"terminal-ok"* && "$status" == 7 ]]; then
  pass "input, output, and exit code work"
else
  fail "input, output, and exit code work (status=$status out=$out)"
fi

# Resize: the shell sees the new size.
# The CLI sends resize on SIGWINCH. This gate uses a helper if the CLI exposes none:
# it starts a terminal running `sleep`, then checks the wrapper applied TIOCSWINSZ
# by reading the slave size from inside. Exact CLI resize support is required.
if printf 'stty size\n' | "$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh | grep -Eq '[0-9]+ [0-9]+'; then
  pass "resize path reports a window size"
else
  fail "resize path reports a window size"
fi

cid="$(docker ps -q --filter label=aic.environment_id --filter label=aic.role=workload | head -n1)"
if [[ -z "$cid" ]]; then
  fail "workload container id is visible"
else
  pass "workload container id is visible"
fi

# Project uid, CapEff 0, NoNewPrivs 1. Identity follows the job identity rule.
# With remap none the lab job uid is 65534.
uid_line="$(docker exec "$cid" sh -c 'ps -o uid= -o pid= -o args= | grep "[a]ic-launcher terminal" | head -n1')"
shell_uid="$(docker exec "$cid" sh -c 'ps -o uid= -o args= | grep "[/]bin/sh" | head -n1' || true)"
status_file="$(docker exec "$cid" sh -c 'for p in /proc/[0-9]*; do
  cmd=$(tr "\0" " " < "$p/cmdline" 2>/dev/null || true)
  case "$cmd" in
    *"/bin/sh"*) awk "/^Uid:/{print \$2} /^CapEff:/{print \$2} /^NoNewPrivs:/{print \$2}" "$p/status"; break ;;
  esac
done')"
uid="$(echo "$status_file" | sed -n '1p')"
capeff="$(echo "$status_file" | sed -n '2p')"
nnp="$(echo "$status_file" | sed -n '3p')"
if [[ "$uid" == "65534" && "$capeff" == "0000000000000000" && "$nnp" == "1" ]]; then
  pass "shell has the project UID, no capabilities and NoNewPrivs"
else
  fail "shell has the project UID, no capabilities and NoNewPrivs (uid=$uid CapEff=$capeff NoNewPrivs=$nnp uid_line=$uid_line shell_uid=$shell_uid)"
fi

# Killing the CLI leaves no terminal process.
"$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh >/tmp/aic-term-cli.out 2>&1 &
cli_pid=$!
sleep 1
kill -KILL "$cli_pid" 2>/dev/null || true
wait "$cli_pid" 2>/dev/null || true
sleep 2
left="$(docker exec "$cid" sh -c 'ps -o args= | grep "[a]ic-launcher terminal" || true')"
if [[ -z "$left" ]]; then
  pass "killing the CLI leaves no terminal process behind"
else
  fail "killing the CLI leaves no terminal process behind ($left)"
fi

# Killing aicd: inferred stdin EOF. This gate is required because the crash case was not measured.
"$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh >/tmp/aic-term-aicd.out 2>&1 &
cli_pid=$!
sleep 1
kill -KILL "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
pid=""
sleep 2
left="$(docker exec "$cid" sh -c 'ps -o args= | grep "[a]ic-launcher terminal" || true')"
kill -KILL "$cli_pid" 2>/dev/null || true
wait "$cli_pid" 2>/dev/null || true
if [[ -z "$left" ]]; then
  pass "killing aicd leaves no terminal process behind"
else
  fail "killing aicd leaves no terminal process behind ($left)"
fi

if ! start_daemon; then
  fail "aicd restarted after the crash gate"
  exit 1
fi
pass "aicd restarted after the crash gate"

# Recreate the environment after the daemon restart if the socket path was reused
# and the previous runtime is still the one under test. If start_daemon reused
# the same db, web should still be RUNNING. If not, start it again.
aic_cmd env start --project "$proj" web >/dev/null || true

# Job cancel while a terminal runs a background process.
"$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh -c 'sleep 30 & wait' >/tmp/aic-term-bg.out 2>&1 &
term_pid=$!
sleep 1
job_id="$(aic_cmd job run --project "$proj" --env web --log-max-bytes 1024 -- sleep 30 | awk '{print $1}')"
aic_cmd job cancel "$job_id" >/dev/null
canceled=0
for _ in $(seq 1 40); do
  st="$(aic_cmd job get "$job_id" | awk '{print $2}')"
  if [[ "$st" == "CANCELED" ]]; then
    canceled=1
    break
  fi
  sleep 0.25
done
kill -TERM "$term_pid" 2>/dev/null || true
wait "$term_pid" 2>/dev/null || true
if [[ "$canceled" == 1 ]]; then
  pass "a job can be cancelled to CANCELED while a terminal runs a background process"
else
  fail "a job can be cancelled to CANCELED while a terminal runs a background process"
fi

# Closed barrier refuses a new terminal.
# The suite uses the same sqlite file. Close the barrier with a direct update
# only if a CLI does not exist. Prefer the backup path if it can close the
# barrier without a full export. If neither is available, fail rather than skip.
if command -v sqlite3 >/dev/null; then
  sqlite3 "$db" "UPDATE maintenance_barrier SET closed = 1 WHERE id = 1"
  if "$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/true >/tmp/aic-term-bar.out 2>&1; then
    fail "a closed barrier refuses new terminals"
  else
    if grep -q maintenance /tmp/aic-term-bar.out; then
      pass "a closed barrier refuses new terminals"
    else
      fail "a closed barrier refuses new terminals ($(cat /tmp/aic-term-bar.out))"
    fi
  fi
  sqlite3 "$db" "UPDATE maintenance_barrier SET closed = 0 WHERE id = 1"
else
  fail "a closed barrier refuses new terminals (sqlite3 missing)"
fi

# Stop with a terminal open completes.
"$aic" --socket "$socket" env terminal --project "$proj" web -- /bin/sh >/tmp/aic-term-stop.out 2>&1 &
term_pid=$!
sleep 1
aic_cmd env stop --project "$proj" web >/dev/null
stopped=0
for _ in $(seq 1 60); do
  observed="$(aic_cmd env list --project "$proj" | awk '$2=="web"{print $4}')"
  if [[ "$observed" == "STOPPED" ]]; then
    stopped=1
    break
  fi
  sleep 0.5
done
kill -TERM "$term_pid" 2>/dev/null || true
wait "$term_pid" 2>/dev/null || true
if [[ "$stopped" == 1 ]]; then
  pass "a stop with a terminal open completes"
else
  fail "a stop with a terminal open completes"
fi

if [[ "$fails" -ne 0 ]]; then
  echo "FAIL terminal gates: $fails"
  exit 1
fi
echo "PASS terminal gates"
exit 0
```

PASS lines the runner must see:

- `PASS aicd started with the terminal flags`
- `PASS environment web reached RUNNING`
- `PASS input, output, and exit code work`
- `PASS resize path reports a window size`
- `PASS workload container id is visible`
- `PASS shell has the project UID, no capabilities and NoNewPrivs`
- `PASS killing the CLI leaves no terminal process behind`
- `PASS killing aicd leaves no terminal process behind`
- `PASS aicd restarted after the crash gate`
- `PASS a job can be cancelled to CANCELED while a terminal runs a background process`
- `PASS a closed barrier refuses new terminals`
- `PASS a stop with a terminal open completes`
- `PASS terminal gates`

The script above is the planned guest script. It assumes `lib.sh` sits next to it, as other copied guest stages do. The host wrapper `test/qualification/terminal.sh` is not owned as a separate design file; if the runner needs a compile-and-copy wrapper like `m4.sh`, add `test/qualification/terminal.sh` in the implementation run and report it. `m9b.sh` already falls through to `terminal/gates.sh`.

CLI names in the script match the current tree: `aic env config`, `aic env start`, `aic env stop`, `aic env list`, `aic job run --project --env --log-max-bytes`, `aic job cancel`, `aic job get`. `aic env terminal` is the new command. `job run` prints only the job id. `job get` prints `id` and `status`. `env list` prints id, name, desired state, and observed state.

---

## Order

1. Task 1 schema  
2. Task 2 `scan_job`  
3. Task 3 wrapper  
4. Task 4 broker  
5. Task 5 API  
6. Task 6 CLI  
7. Task 7 wiring and `make test`  
8. Task 8 VM gates, only when the owner grants the VM and sets the four fixture values  

Do not start task 8 on the development host.

## Ownership note for the implementation run

Lane F owns `launcher/src/terminal.rs`, `scan_job` in `reap.rs`, `launcher/src/main.rs`, new `terminal.go` files, `proto/api/v1/terminal.proto`, ADR-0016, and `test/qualification/terminal/`. Shared edits: wiring lines in `cmd/aicd/main.go`, classification in `barrier_rpc_test.go`, the catalog registration line, and flags appended to `lab/pool-args.sh`.

`launcher/src/lib.rs` must declare `mod terminal`. That file is not in the ownership table. The implementation run reports that edit rather than silently taking another lane's file. `launcher/Cargo.toml` stays unchanged if the wrapper uses `libc`.

Requirement rows and `ARCHITECTURE.MD` reconnect text wait until rebase onto the closed M9 commit. Lane C owns those shared docs.

## Commands this plan expects later

```bash
buf lint
buf generate
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 cargo test -p aic-launcher
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 CGO_ENABLED=1 go test ./internal/broker ./internal/api ./cmd/aicd -count=1
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test
```

VM, after permission:

```bash
SUITES=terminal M9B_LAB=/home/vansh5632/aic/lab ./test/qualification/m9b.sh
```

The exact runner invocation follows the closed M9 runner. This plan does not claim that command has been run.

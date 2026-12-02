# Launcher agent guide

`launcher/` is the restricted workload launcher. It is effective PID 1 inside the workload image. The root `AGENTS.md` still applies. This file adds the rules that belong only here.

The binary stays a static `x86_64-unknown-linux-musl` build. The code stays synchronous and uses no async runtime. It does not link the Docker client, and it does not receive supervisor credentials or the runtime administrative socket.

The protocol is proposed in ADR-0010. `proto/launcher/v1` is its only schema, shared with the Go broker. Generated Rust types come from `prost` via `build.rs`. System calls go through `rustix`. `libc` is used only where `rustix` has no wrapper.

The launcher remembers the active attempt and the last terminal attempt for the life of the process. A repeated `attempt_id` must not spawn again. Job output goes to the bounded log file under `/run/aic-launcher/`. It does not ride the control stream. ADR-0010 records the M3 offset read. `ClientFrame.read_log` is field 15 and `LauncherFrame.read_log_reply` is field 17. Retention after this process, and reads after the container stops, stay outside M3. Reaching `log_max_bytes` discards further output and does not stop the job.

Failpoints compile only with the `failpoints` cargo feature. The default release binary does not include them.

ADR-0006 gates 1 through 9 passed on the lab VM. The record is `docs/qualification/m1-2026-11-27.md`. The two gate 5 windows that need the execution journal were not run. ADR-0010 stays proposed.

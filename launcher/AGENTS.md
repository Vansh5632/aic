# Launcher agent guide

`launcher/` is the restricted workload launcher. It is effective PID 1 inside the workload image. The root `AGENTS.md` still applies. This file adds the rules that belong only here.

The binary stays a static `x86_64-unknown-linux-musl` build. The code stays synchronous and uses no async runtime. It does not link the Docker client, and it does not receive supervisor credentials or the runtime administrative socket.

When the launcher protocol exists, `proto/launcher/v1` is its only schema, shared with the Go broker. System calls go through `rustix` once process control is implemented.

`src/main.rs` currently prints the crate version. Process supervision waits until the M1 launcher message schema is a design decision. That schema is still open in `ARCHITECTURE.MD` and blocks M1 in `docs/implementation-roadmap.md`.

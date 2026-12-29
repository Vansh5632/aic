# Install and upgrade implementation plan

> **For agentic workers:** Implement ADR-0019 only after the owner accepts it. Write the failing test first. Do not run an install script on the development host. Do not apply nftables, systemd units, or slices on the development host. VM gates run only on a lab VM, and only when this lane is resumed with VM permission.

**Goal:** A production install on a fresh VM, an upgrade from M9C that keeps project data, and a rollback that restores that data, as ADR-0019 records.

**Architecture:** `install/` holds the installer, wrappers, empty configuration templates, and units. `internal/store.Open` refuses a database that records a migration the binary does not have. Upgrade stops environments, leaves stopped containers, backs up, replaces files only when no labelled container is running, starts, and verifies. Rollback removes every labelled container and restores the backup with the previous binaries onto a cleaned installation.

**Tech stack:** bash installer, systemd units, the existing `aicd` flags, `internal/store`, `aicd restore`.

**Do not commit** unless the owner asks.

This plan does not mark any gate passed. A gate is passed only when a file under `docs/qualification/` records the run.

---

## File map

Lane G owns these paths after ADR-0019 is accepted:

| Path | Role |
| --- | --- |
| `install/` | Production installer, wrappers, templates, units |
| `docs/install.md` | Operator commands |
| `internal/store/open.go` | Unknown-migration check |
| `internal/store/store_test.go` | Failing test for that check |
| `test/qualification/install/gates.sh` | VM gate |
| `docs/adr/0019-install-and-upgrade.md` | Accepted 2026-12-29. No qualification run is recorded. |

Do not edit `lab/systemd/`. Do not edit `cmd/aicd/main.go` unless a later review requires a flag change. Do not copy lab numbers into `install/`.

`test/qualification/m9b.sh` is not owned by this lane. The runner already falls through to `test/qualification/<name>/gates.sh`. Adding `install` to `all_suites` is a change for the owner of that file.

---

## Task 1 — Unknown-migration check

**Files:** `internal/store/open.go`, `internal/store/store_test.go`

**Failing test:** `TestOpenRefusesUnknownMigration`

The test opens a database with the real migrations directory, inserts a `schema_migrations` row named `999_future.sql`, closes it, and calls `Open` again with the same directory. Today `Open` succeeds. The test must fail until the check exists. After the check, `Open` returns an error that names `999_future.sql`, and `schema_migrations` is unchanged.

Also add `TestOpenAppliesKnownMigrations`, which opens a fresh database and confirms the recorded names equal the `*.sql` files. That test already matches current behaviour and should pass before the check.

**Implement:** In `migrate`, after the directory listing is sorted and before the apply loop, read `SELECT version FROM schema_migrations`. If a recorded name is not in the listing, return an error that names it. Apply nothing.

**Commands:**

```text
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/store/ -count=1 -run 'TestOpenRefusesUnknownMigration|TestOpenAppliesKnownMigrations'
```

Expected before the check: `TestOpenRefusesUnknownMigration` fails because `Open` returned nil.
Expected after the check: both tests pass.

This check does not protect M9C. Do not claim that it does.

---

## Task 2 — Empty configuration templates

**Files:**

- `install/aicd.env`
- `install/gateway.env`

**Check:** every required key from ADR-0019 D2 is present. Every required value is empty. No lab number appears: not `10s`, `15s`, `5s`, `20000`, `29999`, `17452`, `65534`, `10.210.0.0/16`, or `debian:bookworm-slim`.

**Commands:**

```text
# After the files exist. Run on the development host. These commands only read files.
grep -E '^(JOB_CANCEL_GRACE|RUNTIME_STOP_GRACE|TERMINATION_VERIFY|SIDECAR_IMAGE|NETWORK_POOL|EXPOSURE_PORT_MIN|EXPOSURE_DRAIN_DEADLINE)=' install/aicd.env
grep -E '10s|15s|5s|20000|29999|17452|65534|10\.210|debian:bookworm' install/aicd.env install/gateway.env && echo 'FAIL lab value in template' || echo 'PASS templates have no lab values'
```

Expected: required keys print with empty values. The second command prints `PASS templates have no lab values`.

---

## Task 3 — Start wrappers

**Files:**

- `install/aicd-start`
- `install/aic-gateway-start`

**Check:** with a copy of the empty template, each wrapper exits non-zero and names an empty required key. It does not `exec` the program.

A second check: a template with every required key filled, using values that are not taken from the lab files as defaults in the wrapper itself, reaches `exec`. The development host must not start `aicd` as a service. This check may run the wrapper with `AIC_START_DRY_RUN=1` so it prints the argument list and exits 0 without `exec`.

**Commands:**

```text
# Development host. Wrappers must refuse empty config. They must not install units.
tmpdir="$(mktemp -d)"
cp install/aicd.env "$tmpdir/aicd.env"
AIC_CONFIG="$tmpdir/aicd.env" AIC_START_DRY_RUN=1 install/aicd-start; echo "exit $?"
cp install/gateway.env "$tmpdir/gateway.env"
AIC_CONFIG="$tmpdir/gateway.env" AIC_START_DRY_RUN=1 install/aic-gateway-start; echo "exit $?"
rm -rf "$tmpdir"
```

Expected: both wrappers exit non-zero and print a required key name. Neither starts a daemon.

The wrappers fill layout flags from ADR-0019 D1 when those keys are empty in a fresh template? No. The installer writes the layout paths into the file at install time. Required operator values stay empty. The wrapper refuses empty operator values. Layout paths written by the installer are non-empty after install.

---

## Task 4 — Host check

**Files:** `install/check-host.sh`

**Check:** the script reuses the `lab/check.sh` mechanism checks named in ADR-0019 D3. It does not pin the Docker version. It does not require hostname `aic-lab`. It refuses a missing cgroup v2 mount, a Docker driver other than `systemd`, iptables that is not `nf_tables`, and a `/var/lib/aic` that is not XFS with project quotas.

On the development host the script must refuse, because that host is not a prepared AIC machine, or because `/var/lib/aic` is not the required filesystem. Do not "fix" the development host to make the check pass.

**Commands:**

```text
# Development host. Expect refusal. Do not use sudo. Do not change the host.
bash install/check-host.sh; echo "exit $?"
```

Expected: non-zero exit and a named failed check. Record the real output when this task is run.

---

## Task 5 — Units

**Files:**

- `install/systemd/aicd.service`
- `install/systemd/aic-gateway.service`
- `install/systemd/aic-fw.service`
- `install/systemd/aicd.service.d/10-platform-slice.conf`
- `install/systemd/docker.service.d/10-aic-fw.conf`

**Check:** read the files. `aicd.service` has `Requires=docker.service`, `After=docker.service aic-fw.service`, `Before=aic-gateway.service`, `RequiresMountsFor=/var/lib/aic`, and `ExecStart=/usr/lib/aic/aicd-start`. It has no lab flag values. `aic-gateway.service` has `User=aic-gateway`, `ExecStart=/usr/lib/aic/aic-gateway-start`, and no lab timeouts. `aic-fw.service` matches the order in `lab/provision.sh`: `Before=docker.service`, `After=local-fs.target`, oneshot, no `ExecStop`. The Docker drop-in requires `aic-fw.service`. The slice drop-in sets `Slice=platform-control.slice`.

Do not install these units on the development host.

**Commands:**

```text
grep -n 'ExecStart\|Requires=\|After=\|Before=\|User=\|10s\|20000' install/systemd/aicd.service install/systemd/aic-gateway.service install/systemd/aic-fw.service
```

Expected: production `ExecStart` paths, lab order, no lab timeouts or ports.

---

## Task 6 — Install, enable, upgrade, rollback, uninstall scripts

**Files:**

- `install/install.sh`
- `install/enable.sh`
- `install/upgrade.sh`
- `install/rollback.sh`
- `install/uninstall.sh`

**Behaviour, from ADR-0019:**

- `install.sh RELEASE_DIR` refuses unless `check-host.sh` passes. It installs programs, wrappers, migrations, units, and empty configuration if `/etc/aic/aicd.env` does not exist. It does not enable `aicd`. It does not overwrite an existing configuration file. It does not delete `/var/lib/aic/platform/storage`.
- `enable.sh` refuses an empty required key, renders `boot.nft` with `aic-fw boot`, installs the boot guard, enables units, and starts them.
- `upgrade.sh RELEASE_DIR` requires stopped environments and an `AVAILABLE` backup, copies the live release to `/usr/lib/aic/previous/`, stops gateway then `aicd`, refuses if any labelled AIC container is running, leaves stopped containers in place, replaces files by rename, starts, and checks `aic version`. It does not require labelled containers to be removed.
- `rollback.sh EXPORT_DIR` follows ADR-0019 D6. It removes every container labelled `aic.environment_id`, including stopped ones, with `docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f`. It refuses a live database, a storage `resources` directory, a CA, or a listening socket. It runs the previous `aicd restore`. It does not restore in place.
- `uninstall.sh` removes programs and the `aicd` and gateway units. It leaves storage, the database, `/etc/aic`, `aic-fw`, and `boot.nft`.

**Check on the development host:** each script refuses to run when hostname is not a prepared install VM, or add an explicit refusal when `/var/lib/aic` is not the required filesystem. The development host must never complete an install.

**Commands:**

```text
# Development host. Expect refusal. Never sudo. Never complete an install.
bash install/install.sh /tmp/no-such-release; echo "exit $?"
bash install/upgrade.sh /tmp/no-such-release; echo "exit $?"
bash install/rollback.sh /tmp/no-such-export; echo "exit $?"
bash install/uninstall.sh; echo "exit $?"
```

Expected: each command exits non-zero and changes nothing under `/usr/lib/aic`, `/etc/aic`, or `/var/lib/aic`.

---

## Task 7 — Operator document

**Files:** `docs/install.md`

**Check:** the document gives the host preparation commands, the install and enable commands, the list of values the operator must set, labelled lab examples, the upgrade order, the compatibility rule and recreate, the rollback steps, the labelled-container removal command, the writable-layer and in-container log loss, the data-loss window, and the uninstall rule that project storage stays. It does not present a lab number as a default. It states that the unknown-migration check does not protect M9C. It does not say that upgrade requires labelled containers to be removed.

**Commands:**

```text
grep -n 'lab example\|not a default\|M9C\|project storage\|export-root\|aic.environment_id\|recreate\|writable layer' docs/install.md
```

Expected: those phrases, or equivalent plain sentences, are present.

---

## Task 8 — Unit-test bar

**Commands:**

```text
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test
```

Expected: `buf lint`, `go test ./...`, `cargo test`, and the static-link checks pass. This is not a VM gate.

---

## Task 9 — VM gate script

**Files:** `test/qualification/install/gates.sh`

The script runs only on the lab VM, as root, hostname `aic-lab`. It never runs on the development host.

The fresh-VM run needs a provisioned guest that has Docker, XFS, and the `aic-gateway` user. `lab/provision.sh` currently also installs the lab units. The gate disables `aicd.service` and `aic-gateway.service` before the production install, then installs from `install/`.

Upgrade from M9C needs an M9C release directory. If that directory is missing, the upgrade and rollback cases print `NOT_RUN` and the suite fails. A missing case is not a pass.

### Gate script outline

The implementation writes this script. PASS lines below are the contract.

```bash
#!/usr/bin/env bash
# Install, upgrade, and rollback gates. Lab VM only.
set -u
# refuse unless hostname is aic-lab and uid is 0
# PASS install host check accepted the guest
# install current release with empty config
# PASS install left required operator values empty
# PASS install aicd refuses to start with empty configuration
# fill configuration from the lab fixture files, labelled as fixture, not as defaults
# enable
# PASS install aicd answers version
# PASS install client and daemon versions match
# create a project and a DATA resource, write a marker file
# PASS install project data is readable
# start an environment, write a marker into the container writable layer, stop the environment
# record the workload and sidecar container ids
# PASS upgrade stopped environment kept its containers
# with that environment still stopped, start a second environment and leave it running
# attempt upgrade
# PASS upgrade refused a running labelled container before any file change
# stop the second environment
# set export root on a different filesystem, backup
# PASS upgrade backup is AVAILABLE
# upgrade with the stopped environments and their stopped containers still present
# PASS upgrade with a stopped environment succeeded
# PASS upgrade kept the project data
# PASS upgrade version matches the new release
# start the first environment
# PASS upgrade started the same container ids
# PASS upgrade start ran the new launcher and sidecar
# PASS upgrade start still had the project data
# PASS upgrade start still had the writable-layer marker
# rollback: remove every container labelled aic.environment_id, clean the target, restore the pre-upgrade backup with /usr/lib/aic/previous
# PASS rollback restored the project data
# PASS rollback environments are stopped
# PASS rollback removed the writable-layer marker with the container
# uninstall
# PASS uninstall left project storage in place
# start an older Open against a database with an extra schema_migrations row
# PASS store refused a database with an unknown migration
```

The running-container refusal records checksums of `/usr/lib/aic/aicd`, `aic-launcher`, and `aic-sidecar` before the refused upgrade and confirms they are unchanged after it.

The same-container check compares the workload and sidecar ids recorded before upgrade with the ids after the later start.

The new-binary check compares the checksum of `/usr/lib/aic/aic-launcher` and `/usr/lib/aic/aic-sidecar` with the new release, and confirms `docker inspect` still names those host paths as the bind sources. `aic-launcher --version` prints the crate version, not the git stamp, so it is not the upgrade check. A start whose bind source is missing or whose host file does not match the new release is a failure.

### PASS lines

```text
PASS install host check accepted the guest
PASS install left required operator values empty
PASS install aicd refuses to start with empty configuration
PASS install aicd answers version
PASS install client and daemon versions match
PASS install project data is readable
PASS upgrade stopped environment kept its containers
PASS upgrade refused a running labelled container before any file change
PASS upgrade backup is AVAILABLE
PASS upgrade with a stopped environment succeeded
PASS upgrade kept the project data
PASS upgrade version matches the new release
PASS upgrade started the same container ids
PASS upgrade start ran the new launcher and sidecar
PASS upgrade start still had the project data
PASS upgrade start still had the writable-layer marker
PASS rollback restored the project data
PASS rollback environments are stopped
PASS rollback removed the writable-layer marker with the container
PASS uninstall left project storage in place
PASS store refused a database with an unknown migration
```

### Commands, when VM permission exists

These commands are for the later implementation run. They are not run in the ADR phase. They are not run on the development host.

```text
# On the development host, compile only:
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make build

# Copy the release and the gate to the lab VM, then on the guest as root:
sudo bash /var/tmp/aic-install/gates.sh
```

The suite also runs `m9` and `reboot` after rebase on M9C, as the design requires. Those suites are not rewritten here.

A qualification record is written only after a real VM run. This plan is not that record.

---

## Task 10 — Rebase and shared docs

After M9C exists:

1. Rebase this branch on M9C.
2. Run `GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test`.
3. Edit the requirement rows this ADR changes, and only after that rebase. Lane C owns the shared status documents. This lane reports the exact sentences those files need.

---

## Done when

- ADR-0019 is accepted.
- The unknown-migration test failed, then passed.
- `make test` passes.
- The VM gate printed every PASS line above on a fresh VM, including upgrade from M9C with a stopped environment, refusal of a running container, start of the same containers on the new binaries, and rollback.
- A file under `docs/qualification/` records that run.

Until that record exists, the install and upgrade path is not qualified.

# ADR-0019: Install and Upgrade

- **Status:** Accepted, 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
- **Date:** 2026-12-29
- **Scope:** Production host install, configuration, upgrade, rollback, and uninstall for one Linux host
- **Related:** ADR-0002, ADR-0008, ADR-0011, ADR-0013, ADR-0014, ADR-0015, FR-07, FR-21, FR-28, FR-29, FR-33, FR-63, FR-64, FR-65, FR-85, FR-89, FR-94, FR-109

## How to read this record

| Kind | Meaning |
| --- | --- |
| Accepted decision | Chosen by the owner on 2026-12-29. Implementation follows it. |
| Specification choice | Added to make an accepted decision executable against the current code. A review can reject the choice without reopening the decision. |
| Lab example | A number or name the lab VM uses. It is not a platform default and is not written into the installed configuration. |

The qualification run is `docs/qualification/features-2026-12-29.md`. Accepting this ADR did not itself pass a qualification gate.

## Context

Before this record, the only installer in the tree was `lab/systemd/install.sh`. It copies the lab wrapper `lab/systemd/aicd-lab`, the lab fixtures `lab/pool-args.sh`, `lab/m6-pools.env`, and `lab/m7-network.env`, and the lab units. `aicd-lab` hard-codes lab paths, the three ADR-0002 durations, sidecar limits, and the project id range, then sources the lab pool arguments. `lab/systemd/aic-gateway.service` hard-codes the lab gateway timeouts. Those files are a lab fixture. They are not a production install.

`aicd` already takes every required value as a flag. `requireFlags` in `cmd/aicd/main.go` refuses startup when a required flag was not passed. Later checks refuse a zero duration, an empty path, a pool that does not fit the host, and a missing exposure value. `--socket`, `--db`, and `--migrations` have compiled path defaults. `--export-root` may be empty: `aicd` starts and refuses exports. `--probe-cgroup-level` may be omitted: level 0 emits no probe accept. `--exposure-approved-ports` may be empty. `--gateway-unit` may be empty at startup. `--exposure-bridge-output-identity` defaults to false.

Before this record, `internal/store.Open` created `schema_migrations` if needed, read `*.sql` from the migrations directory, and applied any file whose name was not already recorded. It never read recorded names that the directory did not contain. An older binary therefore opened a newer database and ran against a schema it did not know. Restore already refused an unknown migration, in `internal/backup/restore.go`. Daemon start did not. `Open` now refuses a recorded migration that the directory lacks.

ADR-0015 restore accepts only a clean target: no database at `--db`, no resources under `--storage-root`, no `ca.crt` in `--ca-dir`, and no daemon answering on the socket. The first start after restore refuses to clear `restore pending` while any labelled AIC container is present. FR-65 also names a fully fenced installation. The current restore code implements the clean-target check.

A workload container bind-mounts the host launcher read-only at `/aic-launcher`. A sidecar bind-mounts the host sidecar binary read-only at `/aic-sidecar`. `env stop` keeps both containers. A later start of the same generation calls Docker start on those same container ids. Create-time entrypoint, command arguments, and bind paths stay on the container. ADR-0015 D2 lets a stopped container remain during an export. Only a running labelled container blocks the export. The first start after restore is the path that refuses while any labelled container is still present, including a stopped one.

The design asks for this order: back up, stop `aicd`, replace the binaries, start `aicd` and let it migrate, then check the version. Rollback restores the backup with the previous binaries. An older binary must refuse a database with migrations it does not know. That check protects a rollback to a version that includes it. It does not protect a rollback to M9C.

## D1 — Source directory and installed paths

The production installer lives in a new top-level directory `install/`.

`lab/` is the pinned VM fixture. Its installer hard-codes lab values. `scripts/` holds milestone demos. `cmd/` holds programs. Production host install is a different job from lab provisioning: it must leave every required operator value empty, and it must not copy `lab/m6-pools.env` or `lab/m7-network.env`. A new top-level directory is required for that reason. The repository layout in `AGENTS.md` gains `install/`. That shared document is updated after M9 closes. The exact line is in "Text for shared documents".

Installed paths follow the lab service where those paths already exist, so a production host and the reboot suite talk about the same files.

| What | Path | Owner and mode |
| --- | --- | --- |
| Programs | `/usr/lib/aic/aicd`, `aic`, `aic-fw`, `aic-sidecar`, `aic-gateway`, `aic-launcher` | root, `0755` |
| Start wrappers | `/usr/lib/aic/aicd-start`, `/usr/lib/aic/aic-gateway-start` | root, `0755` |
| Migrations | `/usr/lib/aic/migrations/*.sql` | root, `0644` |
| Release identity | `/usr/lib/aic/release` | root, `0644` |
| Previous release, for rollback | `/usr/lib/aic/previous/` | root, same modes as the live files |
| CLI on `PATH` | `/usr/bin/aic` | root, `0755` |
| Configuration directory | `/etc/aic` | root:`aic-gateway`, `0750` |
| Daemon configuration | `/etc/aic/aicd.env` | root, `0600` |
| Gateway configuration | `/etc/aic/gateway.env` | root:`aic-gateway`, `0640` |
| Units | `/etc/systemd/system/aicd.service`, `aic-gateway.service`, `aic-fw.service` | root, `0644` |
| `aicd` slice drop-in | `/etc/systemd/system/aicd.service.d/10-platform-slice.conf` | root, `0644` |
| Docker boot-guard drop-in | `/etc/systemd/system/docker.service.d/10-aic-fw.conf` | root, `0644` |
| State mount | `/var/lib/aic` | root, `0755`. XFS with `prjquota`. |
| Database | `/var/lib/aic/platform/aic.db` | created by `aicd` as root |
| Storage root | `/var/lib/aic/platform/storage` | root, `0700` |
| Import root | `/var/lib/aic/platform/import` | root, `0700` |
| Certificate authority | `/var/lib/aic/platform/ca` | root, `0700` |
| Firewall directory | `/var/lib/aic/fw` | root, `0700` |
| Boot policy | `/var/lib/aic/fw/boot.nft` | root, `0600` |
| Runtime directory | `/run/aic` | root:`aic-gateway`, `0750` |
| API socket | `/run/aic/aicd.sock` | `aicd` sets `0660` |
| Gateway socket | `/run/aic/gateway.sock` | created by `aicd` |
| Export root | operator path, not under `/var/lib/aic` | daemon user, `0700`, different filesystem from the storage root |

`aicd` runs as root, as the lab unit already does. The storage root must be owned by the daemon uid. `aic-fw` requires a root-owned policy file. The gateway runs as `aic-gateway`:`aic-gateway`, must not be root, and must not join the `docker` group.

The compiled `aicd` defaults `--db /var/lib/aic/aic.db` and `--migrations migrations` stay as they are. The production wrapper always passes the installed paths, so those defaults are unused on an installed host.

Export root is not created at `/var/lib/aic`. ADR-0015 requires a different filesystem from the storage root. The operator creates that directory. Until `--export-root` is set, `aicd` starts and refuses exports. Upgrade refuses to start without it, because upgrade takes a backup first.

Specification choice: `/usr/bin/aic` is a copy of `/usr/lib/aic/aic`, so `aic --socket /run/aic/aicd.sock` works without editing `PATH`.

## D2 — Configuration format

Configuration is a systemd `EnvironmentFile` of `KEY=VALUE` lines. A start wrapper reads that file and `exec`s the program with flags. `aicd` keeps its current flags. There is no new config-file parser.

Reasons:

- `aicd` already refuses a missing required flag. A parser would repeat every flag and every refusal.
- The lab service already starts `aicd` through a wrapper. Production uses the same shape, with empty values instead of lab values.
- systemd `EnvironmentFile` does not turn keys into flags by itself. The wrapper is the smallest piece that connects the file to the flags.

The installer writes `/etc/aic/aicd.env` and `/etc/aic/gateway.env` with every required key present and every required value empty. It does not write a lab number, a lab path inside the lab fixtures, or a lab timeout. Filling an empty key keeps the file owner, group, and mode. An existing file is left unchanged on upgrade. `install.sh` refuses when `aicd` is already installed and points to `upgrade.sh`. A reinstall after `uninstall.sh` is allowed.

The wrapper refuses to `exec` when a required key is missing or empty, and names the key. After `exec`, `aicd` and `aic-gateway` still apply their own checks. A legal zero, such as workload swap `0`, is a set value. An empty swap key is unset and is refused.

`--socket`, `--db`, `--migrations`, `--launcher`, `--sidecar`, `--ca-dir`, `--storage-root`, `--import-root`, `--firewall-helper`, `--firewall-dir`, `--gateway-socket`, `--gateway-uid`, and `--gateway-gid` are filled by the installer from D1 and from the `aic-gateway` user. The operator may change a path. The operator must set every other required value.

### Values the operator must set

Layout paths the installer fills, and that must stay non-empty:

- `SOCKET`, `DB`, `MIGRATIONS`, `LAUNCHER`, `SIDECAR`, `CA_DIR`, `STORAGE_ROOT`, `IMPORT_ROOT`, `FIREWALL_HELPER`, `FIREWALL_DIR`, `GATEWAY_SOCKET`, `GATEWAY_UID`, `GATEWAY_GID`

Daemon values with no compiled default:

- `JOB_CANCEL_GRACE`, `RUNTIME_STOP_GRACE`, `TERMINATION_VERIFY`
- `JOB_UID`, `JOB_GID`
- `SIDECAR_IMAGE`, `SIDECAR_CPU_MILLIS`, `SIDECAR_MEMORY_BYTES`, `SIDECAR_PIDS`, `SIDECAR_REDIAL`, `SIDECAR_CERT_LIFETIME`, `SIDECAR_CERT_RENEW_BEFORE`, `CONTROL_PORT`
- `TERMINAL_HANGUP_GRACE`, `TERMINAL_MAX_PER_ENVIRONMENT`, `TERMINAL_MAX_MESSAGE_BYTES`
- `GIT_CLONE_TIMEOUT`
- `REMAP_USER` (`none`, or a subordinate user name), `PROJECT_UID_BASE`, `PROJECT_GID_BASE`, `PROJECT_ID_COUNT`
- `WORKLOAD_CPU_MILLIS`, `WORKLOAD_MEMORY_BYTES`, `WORKLOAD_PIDS`, `WORKLOAD_SWAP_BYTES`
- `CONTROL_CPU_MILLIS`, `CONTROL_MEMORY_BYTES`, `CONTROL_PIDS`, `CONTROL_SWAP_BYTES`
- `HEADROOM_MEMORY_BYTES`, `CONTROL_MEMORY_LOW_BYTES`, `CPU_WEIGHT`
- `CPU_OVERCOMMIT_NUMERATOR`, `CPU_OVERCOMMIT_DENOMINATOR`
- `STORAGE_BYTE_POOL`, `STORAGE_INODE_POOL`
- `PSI_CPU_HIGH`, `PSI_CPU_LOW`, `PSI_MEMORY_HIGH`, `PSI_MEMORY_LOW`, `PSI_IO_HIGH`, `PSI_IO_LOW`
- `PSI_SAMPLE`, `PSI_SUSTAIN`, `PSI_RECOVERY`
- `NETWORK_POOL`, `NETWORK_PREFIX`, `FW_BRIDGE_PREFIX`
- `PROBE_INTERVAL`, `PROBE_TIMEOUT`, `PROBE_SUCCESS_THRESHOLD`, `PROBE_FAILURE_THRESHOLD`, `PROBE_FRESHNESS`, `PROBE_CONCURRENCY`, `PROBE_BODY_LIMIT`, `PROBE_IDENTITY`, `PROBE_CGROUP`
- `RECONCILE_PERIOD`, `APPROVED_RESOLVER`
- `FW_INET_TABLE`, `FW_INET_CHAIN`, `FW_INET_PRIORITY`
- `FW_BRIDGE_TABLE`, `FW_BRIDGE_CHAIN`, `FW_BRIDGE_PRIORITY`
- `FW_BOOT_INET_TABLE`, `FW_BOOT_BRIDGE_TABLE`, `FW_BOOT_PRIORITY`
- `FW_QUARANTINE_INET_TABLE`, `FW_QUARANTINE_BRIDGE_TABLE`, `FW_QUARANTINE_PRIORITY`
- `DRIFT_INTERVAL`, `DRIFT_TIMEOUT`, `DRIFT_STALE_LIMIT`
- `NETWORK_REMOVE_TIMEOUT`
- `EXPOSURE_PORT_MIN`, `EXPOSURE_PORT_MAX`, `EXPOSURE_DRAIN_DEADLINE`
- `EXPOSURE_CONNECT_TIMEOUT`, `EXPOSURE_IDLE_TIMEOUT`, `EXPOSURE_GRANT_LEASE`, `EXPOSURE_BUFFER_BYTES`
- `GATEWAY_UNIT`

Gateway file, which must carry the same connect timeout, idle timeout, and buffer size as the daemon file:

- `CONTROL_SOCKET`, `CONNECT_TIMEOUT`, `IDLE_TIMEOUT`, `BUFFER_BYTES`

Optional keys, left empty unless the operator sets them:

- `EXPORT_ROOT`. Empty means exports are refused. Upgrade requires it.
- `PROBE_CGROUP_LEVEL`. Empty means the flag is omitted and no probe accept is emitted. The lab fixture level is an example, not a default. The measured match is still unrun.
- `EXPOSURE_APPROVED_PORTS`. Empty means only the port pool is approved.
- `EXPOSURE_BRIDGE_OUTPUT_IDENTITY`. Empty means the flag is omitted.

Lab examples, labelled as such, may appear in `docs/install.md`. They are not written into the installed files. Examples include the lab ADR-0002 durations `10s`, `15s`, and `5s`, the lab port pool `20000` through `29999`, and the lab drain deadline `10s`.

`PROBE_CGROUP` on the lab service is `/platform.slice/platform-control.slice/aicd.service`, because the lab drop-in places `aicd` in `platform-control.slice`. Production uses the same drop-in. The operator still sets the path.

How an unset value is refused:

1. The wrapper exits before `exec` and names the empty key.
2. If a flag is omitted, `aicd` `requireFlags` exits with `<name> is required`.
3. If a flag is present and empty or zero, the existing `aicd`, pool, network, probe, drift, and exposure checks refuse startup.
4. `aic-gateway` refuses a missing socket, a non-positive timeout, or a non-positive buffer, and refuses to run as root.

The three gateway numbers in the two files must match. The enable step refuses a mismatch. `aicd` does not read the gateway file.

## D3 — Host prerequisites

The installer checks the host and refuses. It does not install Docker, format a disk, or write `/etc/docker/daemon.json`. Those steps stay operator work, documented in `docs/install.md`.

Checks reused from existing lab scripts, without the lab pins:

From `lab/check.sh`:

- Docker answers.
- Docker cgroup driver is `systemd`.
- Docker cgroup version is `2`.
- `iptables --version` reports `nf_tables`.
- The filesystem of `/var/lib/aic` is XFS with `prjquota` or `pquota`.
- `xfs_quota` reports project accounting on and enforcement on.

From `lab/provision.sh`:

- `/sys/fs/cgroup/cgroup.controllers` exists.
- `nft` exists.
- `aic-gateway` group and user exist, or the installer creates them as `provision.sh` does.
- `/run/aic` is `0750` root:`aic-gateway`.

From `internal/systemd.Check` and `aicd` startup, which remain the runtime authority:

- cgroup v2 and the systemd driver. A failed check keeps new capacity admission closed. The installer still refuses, so a host that cannot admit work is not presented as ready.

Not reused:

- The Docker server version pin in `lab/versions.env`. That pin is for the lab VM.
- The launcher `docker run` check in `lab/check.sh`. That check belongs to the build.
- `lab/host-setup.sh`. That script prepares the build machine.
- Hostname `aic-lab`. Production hosts are not the lab VM. The qualification suite still refuses any other hostname, as the other suites do.

The sidecar image must already be present locally. The platform does not pull it. The installer does not pull it.

User-namespace remapping stays an operator choice. `userns-remap` is unrun as a qualification claim. If Docker reports remapping, the operator sets `REMAP_USER` to the subordinate user. If not, the operator sets `none`. The installer does not turn remapping on.

## D4 — Service users, startup order, and boot firewall

Taken from the lab units and from `lab/provision.sh`.

Users:

- `aicd` and `aic-fw` run as root.
- `aic-gateway` runs as `aic-gateway`, with `NoNewPrivileges=yes`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, and `InaccessiblePaths=/var/lib/aic`.

Order:

1. `aic-fw.service` is `oneshot`, `RemainAfterExit=yes`, `DefaultDependencies=no`, `After=local-fs.target`, `Before=docker.service`. It applies `/var/lib/aic/fw/boot.nft` and checks that the boot forward chain exists. A missing or invalid file fails the unit. There is no `ExecStop`, so stopping the unit does not flush host rules.
2. `docker.service` requires `aic-fw.service` and runs the same boot-guard command as `ExecStartPre`. Docker re-checks the guard on its next start.
3. `aicd.service` requires `docker.service`, starts after `docker.service` and `aic-fw.service`, starts before `aic-gateway.service`, and requires the `/var/lib/aic` mount. The drop-in places it in `platform-control.slice`.
4. `aic-gateway.service` starts after `network.target` and joins `platform-control.slice`.

On each start, `aicd` rebuilds operational policy and removes the boot guard last, as ADR-0008 records. If that step fails, the guard stays.

The installer renders `boot.nft` with `aic-fw boot`, using the operator's boot table names, boot priority, and bridge prefix. It does not copy `lab/boot.nft`, which hard-codes the lab names.

Specification choice: `aic-fw.service` runs `/usr/lib/aic/aic-fw-boot`. That helper applies `boot.nft` and checks the boot forward chain. The lab unit hard-codes the lab boot table name. Production cannot hard-code that name, because the operator sets it.

The installer does not enable `aicd` or the gateway until the configuration is complete and `boot.nft` has been rendered. `lab/provision.sh` leaves those two units disabled. Production enable is an explicit step after the operator fills the files.

`install.sh` does not install the Docker drop-in and does not enable `aic-fw.service`. A Docker restart between install and enable must still start Docker. `enable.sh` renders `boot.nft`, loads it, and only then installs the Docker drop-in and enables `aic-fw.service`. It prints "enable complete" only after `aic version` answers, with the wait described in D5.

The gateway unit runs as `aic-gateway`. `aic-gateway-start` does not require root. It reads only `/etc/aic/gateway.env`. `/etc/aic/aicd.env` stays unreadable to the gateway user.

## D5 — Upgrade

Documented upgrade requires a quiet platform. ADR-0015 D2 refuses an export while any environment is not observed `STOPPED` or `ABSENT`, while a job is `STARTING`, `RUNNING`, or `CANCELING`, or while a labelled container is running. A stopped container may remain. The export does not stop an environment. The operator stops every environment first. `aic env stop` keeps the workload container, the sidecar container, the environment configuration, and the container writable layer.

Upgrade refuses to replace files while any labelled AIC container is running. It does not require those containers to be removed. Removing them is a rollback rule, because the first start after restore refuses while any labelled container is present.

Order:

1. Confirm `--export-root` is set and valid. If it is empty, upgrade refuses.
2. Stop every environment. Leave the stopped containers in place.
3. Create a backup with `aic backup create`. Wait until `aic backup get` reports `AVAILABLE`. If the export fails, stop. Nothing is replaced.
4. Copy the live programs, wrappers, migrations, and `release` file to `/usr/lib/aic/previous/`.
5. Stop `aic-gateway.service`, then `aicd.service`. Do not stop Docker. Do not stop `aic-fw.service`. If any labelled AIC container is still running, upgrade refuses before replacing files. A stopped labelled container does not refuse the upgrade.
6. Validate the new release before stopping any service: every program, every wrapper, at least one migration, and `SHA256SUMS`. `sha256sum -c` checks only listed files, so every program, wrapper, and migration must be listed. Then install the new programs, wrappers, and `/usr/bin/aic` by writing a new file and renaming it onto the live path. The replacement runs as a separate `bash -e` process. Its status is checked outside a condition, so a failed `install`, `mv`, or migration copy cannot be ignored. The live migrations directory becomes exactly the release set. Leave `/etc/aic/*.env` unchanged, except to add a new key with an empty value when the new release requires one. A failure during replacement removes temporary `*.new` files from this run, copies `/usr/lib/aic/previous/` back, and prints that the previous files were restored only after the live set matches `previous/`.
7. Start `aicd`. `store.Open` applies migrations the new binary knows and the database does not. Then start the gateway.
8. Wait until `aic version` answers, for as long as `aicd.service` stays active and has not restarted. Print that wait. Fail as soon as the unit is failed, inactive, or restarted. There is no compiled wait timeout. Check that the client and daemon versions match, that `/usr/lib/aic/release` names that version, and that an existing project can be read. If the wait fails, stop `aicd` and use the rollback in D6.
9. The operator may start a stopped environment. That start uses the same generation and the same container ids.

What stopping `aicd` does to workloads:

- `aicd` handles `SIGTERM` by stopping its gRPC servers. It does not stop workload or sidecar containers.
- FR-28 and FR-29: loss of the control connection does not by itself stop a workload or fail a job that is still running, and it does not authorize a new attempt.
- Documented upgrade refuses to replace files while a labelled container is still running. If an operator stops `aicd` while a container is running, that container keeps running with the binaries it already mounted.

What a stopped container does on the next start, from the current code:

- `internal/journal/converge.go` `stop` stops the sidecar and the workload. It does not remove them.
- A later start of the same generation finds the existing workload. `Loop.start` calls `Runtime.Start` on the stored container id. It does not create a new container.
- `ensureSidecar` returns at once when `SidecarContainerID` is already set. `startSidecar` inspects that id and, if it is not running, calls sidecar `Start` on the same id.
- Workload create in `internal/broker/runtime.go` fixes the entrypoint `/aic-launcher`, the bind `LauncherPath:/aic-launcher:ro`, the image, the resource limits, the cgroup parent, the storage mounts, the network, and the approved resolver.
- Sidecar create in `internal/broker/control.go` fixes the entrypoint `/aic-sidecar`, the binds of the sidecar binary and the certificate directory, and the command arguments `--endpoint`, `--certs`, `--environment-id`, `--runtime-id`, `--generation`, and `--redial`.
- Docker start remounts those recorded bind paths. After upgrade, the files now at `/usr/lib/aic/aic-launcher` and `/usr/lib/aic/aic-sidecar` are the new binaries, so the next start runs the new programs with the old create-time arguments.
- `requireResolver` still checks the existing container DNS against the current `--approved-resolver`. A changed resolver already holds that start and asks for a recreate. Upgrade does not change that rule.

Compatibility rule for a new launcher or sidecar:

- The new launcher must still run as the container entrypoint `/aic-launcher` with no extra required arguments, and it must still speak launcher protocol version 1. `Hello` refuses any other version.
- The new sidecar must still accept `--endpoint`, `--certs`, `--environment-id`, `--runtime-id`, `--generation`, and `--redial` with the same meanings, and it must still speak supervisor protocol version 1.
- A container created by the old version keeps those old arguments. A release that needs a new required argument, a different entrypoint, or a new protocol version cannot start that stopped container.
- When a release breaks this rule, the operator recreates the environment. Recreate allocates a new generation and creates new containers. Project storage stays. The old container writable layer and job logs that exist only in that container do not survive recreate (FR-18, FR-31).

What replacing the bind-mounted binaries does:

- A running container keeps the inode it mounted. A rename onto the host path does not change the bytes that running process sees.
- A stopped container is started later with Docker start on the same id. Docker mounts the recorded host path again, so that start sees the file now at that path.
- Documented upgrade stops environments, leaves the stopped containers, and refuses only a running labelled container. The next start after upgrade mounts the new binaries, if the compatibility rule holds.
- Versioned live install directories are not required. The broker binds one host path. Changing that path would be a broker change this lane does not own. The previous release is kept under `/usr/lib/aic/previous/` for rollback, not as a second live bind path.
- Upgrade must keep `--launcher` and `--sidecar` on the same host paths the existing containers already bind. Changing those paths would leave a stopped container bound to the old path.

Which binaries must match:

- `aicd`, `aic`, `aic-fw`, `aic-sidecar`, `aic-gateway`, `aic-launcher`, and the migrations directory come from one release.
- `aic version` checks the client and the daemon. The other programs are checked by the `release` file and by comparing the installed files with that release.

If a step fails:

- Backup failure: stop. Services stay as they were. Stopped containers stay.
- Stop of `aicd` or the gateway fails, or a labelled container is still running: do not replace files.
- Replace failure: copy `/usr/lib/aic/previous/` back onto the live paths. Leave `aicd` stopped. The operator starts the previous release.
- Start or migrate failure: leave `aicd` stopped. Do not start the previous binary on a database that may already have new migrations. Use the rollback in D6.
- Verify failure after a successful start: same as start failure. The database may already be migrated.
- A later environment start fails because the new launcher or sidecar broke the compatibility rule: recreate that environment.

Upgrade does not change project storage. FR-07 and FR-33 stay in force. Stopped containers, their writable layers, and job logs that still exist in those containers stay through a successful upgrade.

## D6 — Rollback

The design's rollback is restore the backup with the previous binaries. That is possible only as an offline restore onto a cleaned installation. It is not possible as an in-place restore over the live database and storage.

ADR-0015 and the current `targetClean` check refuse restore when the database, the storage resources, the certificate authority, or a listening daemon is present. Putting the previous binaries back and starting them is not a rollback after a successful migrate: the older binary would open a newer schema, and M9C has no unknown-migration check.

Usage: `rollback.sh EXPORT_DIR ASIDE_DIR`. `ASIDE_DIR` must not already exist. It must be on a different filesystem from the storage root, and that filesystem must have enough free space. Moving the old storage aside inside `/var/lib/aic` would leave XFS project quotas in place, and restore would refuse those project ids.

Real steps:

1. Before stopping any service, check the tools, the complete previous release, the devices, the free space, and the export. Validate the export with the installed `aicd verify-backup --from DIR`. That command calls `backup.Verify`. It checks the manifest, the format version, the database checksum, SQLite integrity and foreign keys, the resource directories, each file-list checksum, and each listed payload file checksum. It does not check inventory against a live database, migrations known to the restoring binary, remap, project-id range, or a clean target. Those checks stay in restore. A missing or corrupt export refuses here. So does an export inside the storage root or the CA directory, and a storage root that is itself a mount point. Nothing is stopped.
2. Stop `aic-gateway` and `aicd`. Confirm both units are `inactive` or `failed`. `unknown` is accepted only when the unit is not installed. An empty answer, a failed `systemctl`, `deactivating`, `active`, and `activating` refuse.
3. Refuse if a labelled AIC container is running. A failed `docker ps` is a refusal. A stopped labelled container may remain until restore succeeds.
4. Copy the live database, including `-wal` and `-shm`, the storage root, and the CA directory to `ASIDE_DIR`, with metadata. Compare every copied file: content, type, symlink target, owner, mode, size, and hard-link count. Any difference refuses and leaves the originals in place. Also save the installed programs there. Then write a `complete` marker, and only then remove the originals. Do not delete the export. Do not overwrite an existing aside directory.
5. Read the project ids from `resources/` and `staging/` before that removal. Skip id 0. Save each id, block limit, and inode limit in the aside directory. After removal, clear those limits on the mount point of `STORAGE_ROOT`, not on `/var/lib/aic` by assumption. `xfs_quota` can exit 0 after a failed clear, so read every id back and refuse if usage or limits remain. If a project id or a quota report cannot be read, refuse.
6. Confirm the database path is absent, the storage root has no `resources`, and `ca.crt` is absent.
7. Run the previous `aicd restore` with the previous migrations directory, against the backup taken before the upgrade.
8. If restore fails, or if any later step fails after the first removal, start nothing. Print `bash rollback-undo.sh ASIDE_DIR`. That script refuses an aside directory without the `complete` marker, and refuses while a labelled container runs. It removes what the failed restore created, sets each recorded project id on an empty directory so that copied entries inherit it, copies the aside database, wal, shm, storage, and CA back, verifies the copy, sets the recorded limits and reads them back, and puts the saved programs back. It starts nothing.
9. After restore succeeds and the previous programs are in place, remove every labelled AIC container, including stopped ones. The first start after restore refuses while any remains. The command is limited to AIC's own label:

```text
docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f
```

10. Install the previous programs, wrappers, and migrations from `/usr/lib/aic/previous/`. The live migrations directory becomes exactly that set.
11. Start `aicd`. The first start creates a new certificate authority, fences old runtime state, and leaves environments stopped. Then start the gateway, and wait until `aic version` answers, as in D5.
12. Check that project files match the backup.

The operator loses the container writable layer, and job logs that exist only in the container. Those are not in the backup (FR-18, FR-31). Project storage is restored from the backup.

Data-loss window: every change after the backup. ADR-0015 has no recovery-point target. Restore rewrites desired `RUNNING` to `STOPPED`. A `PENDING` job in the backup is canceled on the first start. The authority key is not in the export. The operator protects the export as they protect the host (FR-63, ADR-0015 D7).

If the backup is missing or not `AVAILABLE`, this rollback cannot run.

A rollback that only copies previous binaries back is allowed only when migrate never started, which is the replace-failure path in D5.

## D7 — Unknown migrations

`Open` now refuses a recorded migration that the migrations directory does not contain. Before this change, an older binary opened a newer database.

The check belongs in `internal/store`, inside `Open`, after `schema_migrations` exists and the directory listing is read, and before any migration is applied. `Open` is the path `aicd` start and `aicd restore` both use. Restore already refuses an unknown name in the manifest and in the copied database. The `Open` check is what makes a later daemon refuse a newer live database.

The check compares recorded `schema_migrations.version` values with the `*.sql` names in the migrations directory. A recorded name that is not in the directory refuses `Open` and names that migration. It applies nothing.

This check does not protect a rollback to M9C. M9C binaries do not contain it. Rollback to M9C, or to any release without the check, is the D6 restore onto a cleaned installation, using the previous binaries and the pre-upgrade backup.

## D8 — Uninstall

Uninstall is in scope. An installer that leaves units and programs behind is incomplete. Uninstall never deletes project storage.

Uninstall:

- Stops and disables `aicd.service` and `aic-gateway.service`.
- Removes `aicd`, `aic`, `aic-sidecar`, `aic-gateway`, `aic-launcher`, the daemon and gateway wrappers, migrations, `/usr/bin/aic`, and the `aicd` and gateway units.
- Leaves `/var/lib/aic/platform`, including storage, the database, and the CA.
- Leaves `/etc/aic`.
- Leaves `aic-fw.service`, the Docker drop-in, `aic-fw`, `aic-fw-boot`, `common.sh`, `/etc/aic/aicd.env`, and `boot.nft`, so a later Docker start still loads the boot guard.
- Confirms `aicd` and the gateway are inactive before removing programs.
- Does not flush Docker rules.
- Does not remove labelled containers. The operator stops and deletes environments before uninstall if they want those containers gone.

A later install on the same host finds the existing database and storage and does not create an empty replacement.

## D9 — Release artifacts

A release is a directory built on the build machine:

- `make build`, which stamps `internal/buildinfo.Version` from `git describe --tags --always --dirty` and `Commit` from `git rev-parse --short=12 HEAD`.
- `CGO_ENABLED=1` for `aicd`. `CGO_ENABLED=0` for `aic`, `aic-fw`, `aic-sidecar`, and `aic-gateway`.
- Static `aic-launcher` for `x86_64-unknown-linux-musl`.
- A copy of `migrations/`.
- A `release` file with the version and commit.
- `SHA256SUMS` of the programs, wrappers, `release` file, and migration files.

No package repository, no signing, and no auto-update. The operator copies the directory to the host. Qualification records the commit. A dirty tree is not a release.

The lab `Makefile` `VERSION` and `COMMIT` rules stay the stamp. This ADR does not add a second version scheme.

## Alternatives rejected

| Alternative | Reason |
| --- | --- |
| Keep the production installer in `lab/` | Lab install hard-codes lab values. Production must not. |
| Put the installer in `scripts/` | Those files are milestone demos. |
| A new `aicd` config-file parser | Repeats every flag and every refusal. The wrapper is smaller. |
| systemd `Environment=` lines in the unit | Required values would sit in the unit. An empty template belongs in `/etc/aic`. |
| Compile lab numbers as defaults | Forbidden. A missing value must refuse startup. |
| Run `aicd` as a non-root user | The lab service is root. Storage ownership, the Docker socket, systemd, and `aic-fw` currently assume that. Changing it is a separate decision. |
| Versioned live directories for launcher and sidecar | Documented upgrade leaves stopped containers and refuses only a running one. The next start remounts the same host path. The broker binds one path. Previous files stay in `/usr/lib/aic/previous/`. |
| Require every labelled container to be removed before upgrade | `env stop` keeps the container. ADR-0015 lets a stopped container remain during export. That removal rule belongs to restore first start. |
| In-place restore over a live install | Restore refuses a target that is not clean. |
| Binary-only rollback after migrate | The older schema would open a newer database. M9C has no unknown-migration check. |
| Unknown-migration check only in restore | Daemon start is the path an older binary uses on a live database. |
| Uninstall deletes `/var/lib/aic` | That would delete project storage. FR-07 and FR-33 forbid it. |
| Package repository, signing, or auto-update | Not required for a single-host operator install. |
| Installer formats XFS or installs Docker | Host preparation is operator work. The installer checks and refuses. |

## Not decided here

- Encryption of a backup, already open in ADR-0015.
- A fully fenced restore that is not a clean target. FR-65 names it. The current code checks a clean target.
- An upgrade while a labelled container is still running. Documented upgrade refuses that case.
- Changing `aicd` to run as a non-root user.
- A package format, signatures, or automatic updates.
- The still-open probe match level. The operator sets `PROBE_CGROUP_LEVEL`. This ADR does not pick a number.

## Text for shared documents

These sentences are applied after M9 closes. This lane does not edit those files now.

`AGENTS.md` repository layout, after `lab/`:

```text
install/          production installer, units, and configuration templates
```

`AGENTS.md` read-before-editing ADR list, after `0015-backup-and-restore.md`:

```text
docs/adr/0019-install-and-upgrade.md
```

`ARCHITECTURE.MD` related records, after ADR-0015:

```text
- [ADR-0019](docs/adr/0019-install-and-upgrade.md) — production install, upgrade, and restore-based rollback. Accepted 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
```

## Consequences

An operator can install, upgrade, and roll back one host without using the lab fixtures as defaults. The cost is a quiet platform for backup, stopped environments whose containers stay through upgrade, a cleaned installation for rollback, and a configuration file the operator must fill before the service will start.

Upgrade keeps a stopped environment's configuration, container, and writable layer. The next start runs the new launcher and sidecar only when those programs still accept the arguments fixed at create. A breaking release needs a recreate.

Rollback removes every labelled container before restore first start. The operator loses the writable layer and job logs that exist only in the container.

The unknown-migration check makes a later downgrade refuse a newer database. It does not make M9C safe to start on a migrated database. That rollback stays a restore.

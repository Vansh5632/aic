# Install and upgrade

This document is the operator path for one Linux host. Lab numbers below are examples. They are not defaults. A missing required value refuses startup.

The qualification run for this path is `docs/qualification/features-2026-12-29.md`.

## Host preparation

The installer checks the host. It does not install Docker, format a disk, or write `/etc/docker/daemon.json`.

The host needs:

- Linux with systemd and cgroup v2
- Docker with the systemd cgroup driver
- iptables using `nf_tables`
- `nft`
- XFS with `prjquota` mounted at `/var/lib/aic`
- project quota accounting and enforcement on that mount
- `xfs_io` and `xfs_quota` for rollback of quota-backed resources

The sidecar image must already be present locally. The platform does not pull it.

If Docker reports user-namespace remapping, set `REMAP_USER` to the subordinate user. If it does not, set `none`. `userns-remap` is not a recorded qualification claim.

## Install

Build a release directory on the build machine:

```text
make release
```

Copy that directory to the host. Then, as root:

```text
bash install/install.sh /path/to/release
```

`install.sh` writes `/etc/aic/aicd.env` as root `0600` and `/etc/aic/gateway.env` as root:`aic-gateway` `0640`. `/etc/aic` is `0750` root:`aic-gateway`. The gateway user can read the gateway file. It cannot read `aicd.env`. Required keys are empty, except the layout paths the installer fills. Filling an empty key keeps the file owner, group, and mode. `install.sh` does not install the Docker drop-in and does not enable `aicd`. An existing configuration file is left unchanged. If `aicd` is already installed, `install.sh` refuses and points to `upgrade.sh`. After `uninstall.sh`, `install.sh` can run again.

Fill every empty required key. Do not copy a lab number unless you have chosen that value for this host.

Lab examples, not defaults:

- ADR-0002 durations `10s`, `15s`, and `5s`
- exposure port pool `20000` through `29999`
- exposure drain deadline `10s`
- `--sidecar-cert-renew-before` `1h`, shorter than the certificate lifetime
- terminal hangup grace `5s`, at most 4 terminals on one environment, and a 65536-byte message

`EXPORT_ROOT` may stay empty. Exports are then refused. Upgrade requires `EXPORT_ROOT` on a different filesystem from the storage root.

Then:

```text
bash install/enable.sh
```

`enable.sh` refuses an empty required key, renders and loads `/var/lib/aic/fw/boot.nft`, then installs the Docker drop-in and starts the services. It reports success only after `aicd` answers.

## Upgrade

1. Stop every environment. `aic env stop` keeps the containers.
2. Create a backup and wait until it is `AVAILABLE`.
3. Run `bash install/upgrade.sh /path/to/new-release`.

Upgrade validates the release checksums before it stops a service. Every program, wrapper, and migration must be listed in `SHA256SUMS`. It refuses before any file change if a labelled AIC container is running, or if `docker ps` fails. A stopped labelled container may remain. Environments keep their configuration, their containers, and the writable layer. If the new release requires a key the configuration file does not have, upgrade adds that key empty and refuses until it is filled. Fill those keys before upgrade.

The live migrations directory is replaced with exactly the new release set. A failed replacement puts the previous programs, wrappers, migrations, and `/usr/bin/aic` back, and says they were restored only after that set matches `previous/`. After start, upgrade waits for `aic version` while `aicd.service` stays active and has not restarted. It prints that wait. If the unit fails or restarts, or the version check fails, it stops `aicd` and the operator uses rollback.

The next start of a stopped environment reuses the same container ids. Docker start mounts the current files at the recorded host paths. The new launcher must still run as `/aic-launcher` with no extra required arguments and must still speak launcher protocol version 1. The new sidecar must still accept `--endpoint`, `--certs`, `--environment-id`, `--runtime-id`, `--generation`, and `--redial`, and must still speak supervisor protocol version 1. If a release breaks that rule, recreate the environment.

## Rollback

Rollback restores the backup with the previous binaries onto a cleaned installation. It is not an in-place restore.

```text
bash install/rollback.sh /path/to/export /path/to/new-aside-dir
```

`ASIDE_DIR` must not already exist. It must be on a different filesystem from the storage root. Before any service is stopped, rollback checks the tools, the complete previous release, free space, and the export. The installed `aicd verify-backup --from DIR` checks the export checksums, SQLite integrity, and listed payload files. It does not replace restore's inventory, migration, remap, or clean-target checks.

The script copies the live database, including `-wal` and `-shm`, storage, and CA there, compares every copied file, then removes the originals. It reads project ids from `resources/` and `staging/`, skips id 0, and clears their limits on the mount that holds `STORAGE_ROOT`. `STORAGE_ROOT` cannot itself be a mount point. It reads those ids back and refuses if usage or limits remain. Restore then runs with the previous `aicd`.

Stopped labelled containers stay until restore succeeds. After restore succeeds, the script removes every container labelled `aic.environment_id`:

```text
docker ps -aq --filter label=aic.environment_id | xargs -r docker rm -f
```

If restore fails, or if any step fails after the originals are removed, nothing is started, the containers remain, and the script prints:

```text
bash install/rollback-undo.sh /path/to/aside-dir
```

That script refuses an aside directory that rollback did not finish writing, and it refuses while a labelled container runs. It stops the services, removes what the failed restore created, sets the recorded project ids, copies the aside state back, verifies it, sets the recorded limits again, and puts back the programs that were installed before the rollback. It starts nothing. A container that rollback already removed is not recreated.

The operator loses the container writable layer, and job logs that exist only in the container. Project storage is restored from the backup. Every change after the backup is lost. Environments come back stopped.

The unknown-migration check in this release does not protect a rollback to M9C. M9C binaries do not contain that check. Rollback to M9C is this restore, with the M9C binaries and the pre-upgrade backup.

## Uninstall

```text
bash install/uninstall.sh
```

Uninstall confirms `aicd` and the gateway are inactive, then removes those programs and units. It leaves `/var/lib/aic`, including project storage, `/etc/aic`, `aic-fw`, `aic-fw-boot`, `common.sh`, `aic-fw.service`, the Docker drop-in, and `boot.nft`.

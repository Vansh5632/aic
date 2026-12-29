use std::io;
use std::os::fd::OwnedFd;

use rustix::process::{pidfd_open, Pid, PidfdFlags, Signal, WaitOptions, WaitStatus};

pub struct Reaped {
    pub pid: i32,
    pub exit_code: Option<i32>,
    pub term_signal: Option<i32>,
}

pub fn reap_children() -> io::Result<Vec<Reaped>> {
    let mut out = Vec::new();
    loop {
        match rustix::process::wait(WaitOptions::NOHANG) {
            Ok(Some((pid, status))) => out.push(reaped(pid, status)),
            Ok(None) => break,
            Err(err) if err == rustix::io::Errno::CHILD => break,
            Err(err) if err == rustix::io::Errno::INTR => continue,
            Err(err) => return Err(io::Error::from(err)),
        }
    }
    Ok(out)
}

fn reaped(pid: Pid, status: WaitStatus) -> Reaped {
    Reaped {
        pid: pid.as_raw_nonzero().get(),
        exit_code: status.exit_status().map(|code| code as i32),
        term_signal: status.terminating_signal().map(|sig| sig as i32),
    }
}

pub fn signal_group(pgid: i32, sig: Signal) {
    let Some(pid) = Pid::from_raw(pgid) else {
        return;
    };
    let _ = rustix::process::kill_process_group(pid, sig);
}

pub fn signal_pidfd(pidfd: &OwnedFd, sig: Signal) {
    let _ = rustix::process::pidfd_send_signal(pidfd, sig);
}

pub fn open_pidfd(pid: i32) -> io::Result<OwnedFd> {
    let Some(pid) = Pid::from_raw(pid) else {
        return Err(io::Error::new(io::ErrorKind::InvalidInput, "pid is zero"));
    };
    pidfd_open(pid, PidfdFlags::NONBLOCK).map_err(io::Error::from)
}

/// Processes other than the launcher. `ppid == 0` is a process whose parent
/// lives outside this PID namespace, which is how `docker exec` appears.
/// PID 1 also has `ppid == 0` and is not a foreign exec root.
pub fn scan_job(job_pgid: i32) -> io::Result<(bool, Vec<i32>)> {
    let self_pid = std::process::id() as i32;
    let snap = snapshot_proc()?;
    Ok(classify_snapshot(job_pgid, self_pid, &snap))
}

fn snapshot_proc() -> io::Result<std::collections::HashMap<i32, (i32, i32)>> {
    let mut snap = std::collections::HashMap::new();
    for entry in std::fs::read_dir("/proc")? {
        let entry = entry?;
        let name = entry.file_name();
        let Some(name) = name.to_str() else {
            continue;
        };
        let Ok(pid) = name.parse::<i32>() else {
            continue;
        };
        if let Some(row) = read_ppid_pgrp(pid) {
            snap.insert(pid, row);
        }
    }
    Ok(snap)
}

fn classify_snapshot(
    job_pgid: i32,
    self_pid: i32,
    snap: &std::collections::HashMap<i32, (i32, i32)>,
) -> (bool, Vec<i32>) {
    let mut group_empty = true;
    let mut escaped = Vec::new();
    for (&pid, &(_ppid, pgrp)) in snap {
        if pid == self_pid || pid == 1 {
            continue;
        }
        if pgrp == job_pgid {
            group_empty = false;
            continue;
        }
        match walk_exec_tree(pid, self_pid, snap) {
            Walk::Foreign => continue,
            Walk::Broken | Walk::JobTree => escaped.push(pid),
        }
    }
    escaped.sort_unstable();
    (group_empty, escaped)
}

enum Walk {
    Foreign,
    JobTree,
    Broken,
}

fn walk_exec_tree(
    pid: i32,
    self_pid: i32,
    snap: &std::collections::HashMap<i32, (i32, i32)>,
) -> Walk {
    let Some(&(mut ppid, _)) = snap.get(&pid) else {
        return Walk::Broken;
    };
    if ppid == 0 {
        return if pid == 1 { Walk::JobTree } else { Walk::Foreign };
    }
    let mut seen = std::collections::HashSet::new();
    seen.insert(pid);
    loop {
        if ppid == 1 || ppid == self_pid {
            return Walk::JobTree;
        }
        if !seen.insert(ppid) {
            return Walk::Broken;
        }
        let Some(&(parent, _)) = snap.get(&ppid) else {
            return Walk::Broken;
        };
        if parent == 0 {
            return if ppid == 1 { Walk::JobTree } else { Walk::Foreign };
        }
        ppid = parent;
    }
}

fn read_ppid_pgrp(pid: i32) -> Option<(i32, i32)> {
    let data = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let end = data.rfind(')')?;
    let rest = data.get(end + 2..)?.trim_start();
    let mut fields = rest.split_whitespace();
    let _state = fields.next()?;
    let ppid = fields.next()?.parse().ok()?;
    let pgrp = fields.next()?.parse().ok()?;
    Some((ppid, pgrp))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;

    fn table(rows: &[(i32, i32, i32)]) -> HashMap<i32, (i32, i32)> {
        rows.iter().copied().map(|(pid, ppid, pgrp)| (pid, (ppid, pgrp))).collect()
    }

    #[test]
    fn scan_job_pid1_is_not_a_foreign_exec_root() {
        let snap = table(&[(1, 0, 1), (40, 1, 40)]);
        let (group_empty, escaped) = classify_snapshot(7, 1, &snap);
        assert!(group_empty);
        assert_eq!(escaped, vec![40]);
    }

    #[test]
    fn scan_job_skips_child_of_ppid0_exec() {
        let snap = table(&[(1, 0, 1), (50, 0, 50), (51, 50, 50)]);
        let (_group_empty, escaped) = classify_snapshot(7, 1, &snap);
        assert!(!escaped.contains(&50));
        assert!(!escaped.contains(&51));
    }

    #[test]
    fn scan_job_missing_parent_counts_as_escaped() {
        let snap = table(&[(1, 0, 1), (60, 99, 60)]);
        let (_group_empty, escaped) = classify_snapshot(7, 1, &snap);
        assert_eq!(escaped, vec![60]);
    }

    #[test]
    fn scan_job_job_escape_still_counts_when_terminal_exists() {
        let snap = table(&[
            (1, 0, 1),
            (50, 0, 50),
            (51, 50, 50),
            (70, 1, 99),
        ]);
        let (_group_empty, escaped) = classify_snapshot(7, 1, &snap);
        assert_eq!(escaped, vec![70]);
    }

    #[test]
    fn scan_job_group_member_with_missing_parent_is_not_escaped() {
        let snap = table(&[(1, 0, 1), (80, 99, 7)]);
        let (group_empty, escaped) = classify_snapshot(7, 1, &snap);
        assert!(!group_empty, "job group member must keep the group occupied");
        assert!(!escaped.contains(&80), "job group member was reported escaped");
    }

    #[test]
    fn scan_job_finds_escaped_job_process() {
        let mut child = std::process::Command::new("sleep")
            .arg("30")
            .spawn()
            .expect("sleep");
        let pid = child.id() as i32;
        let (_group_empty, escaped) = scan_job(1).expect("scan");
        let found = escaped.contains(&pid);
        let _ = child.kill();
        let _ = child.wait();
        assert!(found, "escaped job process {pid} was not found");
    }
}

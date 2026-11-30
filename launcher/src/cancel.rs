use std::io;
use std::os::fd::AsFd;

use rustix::time::{Itimerspec, TimerfdTimerFlags, Timespec};

use crate::reap::{signal_group, signal_pidfd};

pub struct CancelWait {
    pub request_id: String,
    pub escalated: bool,
}

pub fn arm_grace(timerfd: impl AsFd, grace_ms: u64) -> io::Result<()> {
    let spec = Itimerspec {
        it_interval: Timespec {
            tv_sec: 0,
            tv_nsec: 0,
        },
        it_value: Timespec {
            tv_sec: (grace_ms / 1000) as _,
            tv_nsec: ((grace_ms % 1000) * 1_000_000) as _,
        },
    };
    rustix::time::timerfd_settime(timerfd, TimerfdTimerFlags::empty(), &spec)
        .map_err(io::Error::from)?;
    Ok(())
}

pub fn disarm(timerfd: impl AsFd) -> io::Result<()> {
    arm_grace(timerfd, 0)
}

/// A cancel reply is due when the leader has been reaped and nobody remains
/// in the job process group. Escaped processes are reported on that observation.
pub fn ready(leader_alive: bool, group_empty: bool) -> bool {
    !leader_alive && group_empty
}

pub fn signal_job(pgid: i32, pidfd: Option<&std::os::fd::OwnedFd>, sig: rustix::process::Signal) {
    signal_group(pgid, sig);
    if let Some(pidfd) = pidfd {
        signal_pidfd(pidfd, sig);
    }
}

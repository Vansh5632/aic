use std::ffi::{CString, OsStr};
use std::io;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::ffi::OsStrExt;

use crate::instance_id::InstanceId;
use crate::proto::Launch;

pub struct Spawned {
    pub pid: i32,
    pub pidfd: OwnedFd,
    pub log_read: OwnedFd,
}

pub fn spawn_job(launch: &Launch, close_fds: &[i32]) -> io::Result<Spawned> {
    let program = resolve_program(&launch.argv[0])?;
    let argv = c_strings(&launch.argv)?;
    let env = env_strings(launch)?;
    let workdir = if launch.working_directory.is_empty() {
        CString::new("/")
            .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "exec failed: 22"))?
    } else {
        CString::new(launch.working_directory.as_str())
            .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "exec failed: 22"))?
    };

    let (log_read, log_write) = rustix::pipe::pipe().map_err(io::Error::from)?;
    let devnull = std::fs::File::open("/dev/null")?;
    let mut err_fds = [0; 2];
    if unsafe { libc::pipe2(err_fds.as_mut_ptr(), libc::O_CLOEXEC) } != 0 {
        return Err(io::Error::last_os_error());
    }
    let err_read = unsafe { OwnedFd::from_raw_fd(err_fds[0]) };
    let err_write = unsafe { OwnedFd::from_raw_fd(err_fds[1]) };

    let argv_ptrs = c_ptrs(&argv);
    let env_ptrs = c_ptrs(&env);
    let uid = launch.uid;
    let gid = launch.gid;
    let log_write_fd = log_write.as_raw_fd();
    let devnull_fd = devnull.as_raw_fd();
    let err_read_fd = err_read.as_raw_fd();
    let err_write_fd = err_write.as_raw_fd();

    let pid = unsafe { libc::fork() };
    if pid < 0 {
        return Err(io::Error::last_os_error());
    }
    if pid == 0 {
        // Command::pre_exec runs before Rust dups its exec-error pipe onto a
        // descriptor without close-on-exec, so that pipe survived exec.
        // Fork here and exec with every fd above stderr marked close-on-exec.
        child_exec(
            &program,
            &argv_ptrs,
            &env_ptrs,
            &workdir,
            devnull_fd,
            log_write_fd,
            err_read_fd,
            err_write_fd,
            close_fds,
            uid,
            gid,
        );
    }

    drop(devnull);
    drop(log_write);
    drop(err_write);
    match read_exec_errno(&err_read) {
        Some(code) => {
            let mut status = 0;
            unsafe { libc::waitpid(pid, &mut status, 0) };
            Err(io::Error::new(
                io::Error::from_raw_os_error(code).kind(),
                format!("exec failed: {code}"),
            ))
        }
        None => {
            let pidfd = crate::reap::open_pidfd(pid)?;
            Ok(Spawned {
                pid,
                pidfd,
                log_read,
            })
        }
    }
}

fn child_exec(
    program: &CString,
    argv: &[*const libc::c_char],
    env: &[*const libc::c_char],
    workdir: &CString,
    devnull: i32,
    log_write: i32,
    err_read: i32,
    err_write: i32,
    close_fds: &[i32],
    uid: u32,
    gid: u32,
) -> ! {
    unsafe {
        libc::setpgid(0, 0);
        if libc::dup2(devnull, 0) < 0
            || libc::dup2(log_write, 1) < 0
            || libc::dup2(log_write, 2) < 0
        {
            fail_child(err_write);
        }
        for fd in [devnull, log_write, err_read] {
            if fd > 2 {
                libc::close(fd);
            }
        }
        for fd in close_fds {
            if *fd > 2 && *fd != err_write {
                libc::close(*fd);
            }
        }
        if libc::syscall(
            libc::SYS_close_range,
            3u32,
            u32::MAX,
            libc::CLOSE_RANGE_CLOEXEC,
        ) != 0
        {
            fail_child(err_write);
        }
        if libc::chdir(workdir.as_ptr()) != 0 {
            fail_child(err_write);
        }
        let empty = 0 as libc::gid_t;
        if libc::setgroups(0, &empty) != 0 {
            fail_child(err_write);
        }
        if uid == 0 {
            for cap in 0..64 {
                libc::prctl(libc::PR_CAPBSET_DROP, cap, 0, 0, 0);
            }
        }
        if libc::setgid(gid) != 0 || libc::setuid(uid) != 0 {
            fail_child(err_write);
        }
        if libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0 {
            fail_child(err_write);
        }
        let mut unblock = std::mem::zeroed::<libc::sigset_t>();
        if libc::sigemptyset(&mut unblock) != 0
            || libc::sigprocmask(libc::SIG_SETMASK, &unblock, std::ptr::null_mut()) != 0
        {
            fail_child(err_write);
        }
        libc::signal(libc::SIGPIPE, libc::SIG_DFL);
        libc::execve(program.as_ptr(), argv.as_ptr(), env.as_ptr());
        fail_child(err_write);
    }
}

fn fail_child(err_write: i32) -> ! {
    let code = std::io::Error::last_os_error().raw_os_error().unwrap_or(1);
    let bytes = code.to_ne_bytes();
    unsafe {
        libc::write(err_write, bytes.as_ptr().cast(), bytes.len());
        libc::_exit(127);
    }
}

fn read_exec_errno(fd: &OwnedFd) -> Option<i32> {
    let mut buf = [0u8; 4];
    let mut got = 0;
    while got < buf.len() {
        let n = unsafe {
            libc::read(
                fd.as_raw_fd(),
                buf[got..].as_mut_ptr().cast(),
                buf.len() - got,
            )
        };
        if n == 0 {
            return if got == 0 { None } else { Some(1) };
        }
        if n < 0 {
            let err = io::Error::last_os_error();
            if err.kind() == io::ErrorKind::Interrupted {
                continue;
            }
            return Some(err.raw_os_error().unwrap_or(1));
        }
        got += n as usize;
    }
    Some(i32::from_ne_bytes(buf))
}

fn resolve_program(argv0: &str) -> io::Result<CString> {
    if argv0.is_empty() || argv0.contains('\0') {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "exec failed: 22",
        ));
    }
    if argv0.contains('/') {
        return c_path(OsStr::new(argv0));
    }
    let path = std::env::var_os("PATH").unwrap_or_default();
    for dir in std::env::split_paths(&path) {
        if dir.as_os_str().is_empty() {
            continue;
        }
        let candidate = dir.join(argv0);
        if candidate.is_file() {
            return c_path(candidate.as_os_str());
        }
    }
    Err(io::Error::new(io::ErrorKind::NotFound, "exec failed: 2"))
}

fn c_path(path: &OsStr) -> io::Result<CString> {
    CString::new(path.as_bytes())
        .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "exec failed: 22"))
}

fn c_strings(values: &[String]) -> io::Result<Vec<CString>> {
    values
        .iter()
        .map(|value| {
            CString::new(value.as_str())
                .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "exec failed: 22"))
        })
        .collect()
}

fn env_strings(launch: &Launch) -> io::Result<Vec<CString>> {
    launch
        .env
        .iter()
        .map(|item| {
            CString::new(format!("{}={}", item.key, item.value))
                .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "exec failed: 22"))
        })
        .collect()
}

fn c_ptrs(values: &[CString]) -> Vec<*const libc::c_char> {
    let mut ptrs: Vec<*const libc::c_char> = values.iter().map(|value| value.as_ptr()).collect();
    ptrs.push(std::ptr::null());
    ptrs
}

pub fn failpoint(name: &str) -> bool {
    #[cfg(feature = "failpoints")]
    {
        matches!(std::env::var("AIC_FAILPOINT"), Ok(value) if value == name)
    }
    #[cfg(not(feature = "failpoints"))]
    {
        let _ = name;
        false
    }
}

pub fn instance_id() -> io::Result<InstanceId> {
    let mut bytes = [0u8; 16];
    rustix::rand::getrandom(&mut bytes, rustix::rand::GetRandomFlags::empty())
        .map_err(io::Error::from)?;
    Ok(InstanceId::new(bytes))
}

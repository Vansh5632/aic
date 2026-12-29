//! Interactive terminal wrapper. Not the PID 1 control loop.

use std::collections::HashMap;
use std::ffi::{CString, OsString};
use std::io;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd, RawFd};
use std::os::unix::ffi::OsStringExt;
use std::time::{Duration, Instant};

const TYPE_INPUT: u8 = 1;
const TYPE_RESIZE: u8 = 2;
const TYPE_INPUT_END: u8 = 3;

#[derive(Debug)]
pub struct TerminalArgs {
    pub grace_ms: u64,
    pub max_message_bytes: u32,
    pub rows: u16,
    pub cols: u16,
    pub term: Option<String>,
    pub argv: Vec<String>,
}

#[derive(Debug)]
enum Frame {
    Input(Vec<u8>),
    Resize { rows: u16, cols: u16 },
    InputEnd,
}

pub fn run_terminal(args: &[String]) -> Result<(), String> {
    let parsed = parse_terminal_args(args)?;
    run_parsed(parsed).map_err(|err| err.to_string())
}

pub fn parse_terminal_args(args: &[String]) -> Result<TerminalArgs, String> {
    let mut grace_ms = None;
    let mut max_message_bytes = None;
    let mut rows = None;
    let mut cols = None;
    let mut term = None;
    let mut argv = Vec::new();
    let mut i = 0;
    if args.get(i).map(String::as_str) == Some("aic-launcher")
        || args.first().is_some_and(|a| a.ends_with("aic-launcher"))
    {
        i += 1;
    }
    if args.get(i).map(String::as_str) == Some("terminal") {
        i += 1;
    }
    while i < args.len() {
        match args[i].as_str() {
            "--" => {
                argv.extend(args[i + 1..].iter().cloned());
                break;
            }
            "--grace-ms" => {
                i += 1;
                grace_ms = Some(parse_u64(args.get(i), "grace-ms")?);
            }
            "--max-message-bytes" => {
                i += 1;
                max_message_bytes = Some(parse_u32(args.get(i), "max-message-bytes")?);
            }
            "--rows" => {
                i += 1;
                rows = Some(parse_u16(args.get(i), "rows")?);
            }
            "--cols" => {
                i += 1;
                cols = Some(parse_u16(args.get(i), "cols")?);
            }
            "--term" => {
                i += 1;
                let value = args.get(i).ok_or_else(|| "term is required".to_string())?;
                if !valid_term(value) {
                    return Err("term is invalid".into());
                }
                term = Some(value.clone());
            }
            other => return Err(format!("unknown argument {other}")),
        }
        i += 1;
    }
    let grace_ms = grace_ms.ok_or_else(|| "grace-ms is required".to_string())?;
    let max_message_bytes =
        max_message_bytes.ok_or_else(|| "max-message-bytes is required".to_string())?;
    if max_message_bytes == 0 {
        return Err("max-message-bytes is required".into());
    }
    let rows = rows.ok_or_else(|| "rows is required".to_string())?;
    let cols = cols.ok_or_else(|| "cols is required".to_string())?;
    if rows == 0 || cols == 0 {
        return Err("rows and cols are required".into());
    }
    if argv.is_empty() {
        argv.push("/bin/sh".into());
    }
    Ok(TerminalArgs {
        grace_ms,
        max_message_bytes,
        rows,
        cols,
        term,
        argv,
    })
}

fn parse_u64(value: Option<&String>, name: &str) -> Result<u64, String> {
    value
        .ok_or_else(|| format!("{name} is required"))?
        .parse()
        .map_err(|_| format!("{name} is invalid"))
}

fn parse_u32(value: Option<&String>, name: &str) -> Result<u32, String> {
    value
        .ok_or_else(|| format!("{name} is required"))?
        .parse()
        .map_err(|_| format!("{name} is invalid"))
}

fn parse_u16(value: Option<&String>, name: &str) -> Result<u16, String> {
    value
        .ok_or_else(|| format!("{name} is required"))?
        .parse()
        .map_err(|_| format!("{name} is invalid"))
}

fn valid_term(value: &str) -> bool {
    let bytes = value.as_bytes();
    if bytes.is_empty() || bytes.len() > 64 {
        return false;
    }
    bytes.iter().all(|b| {
        matches!(b, b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'.' | b'_' | b'+' | b'-')
    })
}

fn decode_frame(buf: &[u8], max: u32) -> Result<Frame, String> {
    if buf.len() < 5 {
        return Err("short frame".into());
    }
    let kind = buf[0];
    let len = u32::from_be_bytes(buf[1..5].try_into().unwrap());
    if len > max {
        return Err("frame exceeds maximum message size".into());
    }
    if buf.len() < 5 + len as usize {
        return Err("short frame".into());
    }
    let payload = &buf[5..5 + len as usize];
    match kind {
        TYPE_INPUT => Ok(Frame::Input(payload.to_vec())),
        TYPE_RESIZE => {
            if payload.len() != 4 {
                return Err("resize payload must be four bytes".into());
            }
            let rows = u16::from_be_bytes(payload[0..2].try_into().unwrap());
            let cols = u16::from_be_bytes(payload[2..4].try_into().unwrap());
            Ok(Frame::Resize { rows, cols })
        }
        TYPE_INPUT_END if payload.is_empty() => Ok(Frame::InputEnd),
        TYPE_INPUT_END => Err("input end carries no payload".into()),
        _ => Err("unknown frame type".into()),
    }
}

fn run_parsed(args: TerminalArgs) -> io::Result<()> {
    unsafe {
        libc::signal(libc::SIGPIPE, libc::SIG_IGN);
        if libc::prctl(libc::PR_SET_DUMPABLE, 0, 0, 0, 0) != 0 {
            return Err(io::Error::last_os_error());
        }
        if libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != 0 {
            return Err(io::Error::last_os_error());
        }
    }
    set_nonblock(0)?;
    set_nonblock(1)?;
    let master = open_pty(args.rows, args.cols)?;
    set_nonblock(master.as_raw_fd())?;
    let child = spawn_session(&master, &args)?;
    pump(master.as_raw_fd(), child, args.grace_ms, args.max_message_bytes)
}

fn open_pty(rows: u16, cols: u16) -> io::Result<OwnedFd> {
    let fd = unsafe { libc::posix_openpt(libc::O_RDWR | libc::O_NOCTTY | libc::O_CLOEXEC) };
    if fd < 0 {
        return Err(io::Error::last_os_error());
    }
    let master = unsafe { OwnedFd::from_raw_fd(fd) };
    if unsafe { libc::grantpt(fd) } != 0 || unsafe { libc::unlockpt(fd) } != 0 {
        return Err(io::Error::last_os_error());
    }
    set_winsize(fd, rows, cols)?;
    Ok(master)
}

fn set_winsize(fd: RawFd, rows: u16, cols: u16) -> io::Result<()> {
    let ws = libc::winsize {
        ws_row: rows,
        ws_col: cols,
        ws_xpixel: 0,
        ws_ypixel: 0,
    };
    if unsafe { libc::ioctl(fd, libc::TIOCSWINSZ, &ws) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

fn slave_path(master: RawFd) -> io::Result<CString> {
    let mut buf = [0 as libc::c_char; 128];
    if unsafe { libc::ptsname_r(master, buf.as_mut_ptr(), buf.len()) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(unsafe { CString::from_vec_unchecked(buf.iter().take_while(|c| **c != 0).map(|c| *c as u8).collect()) })
}

fn open_slave(master: RawFd) -> io::Result<OwnedFd> {
    let name = slave_path(master)?;
    let fd = unsafe { libc::open(name.as_ptr(), libc::O_RDWR | libc::O_NOCTTY | libc::O_CLOEXEC) };
    if fd < 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(unsafe { OwnedFd::from_raw_fd(fd) })
}

fn spawn_session(master: &OwnedFd, args: &TerminalArgs) -> io::Result<i32> {
    // Opened before the fork, so the PTY is never seen without a slave.
    let slave = open_slave(master.as_raw_fd())?;
    let program = resolve_program(&args.argv[0])?;
    let argv = c_strings(&args.argv)?;
    let env = child_env(args)?;
    let argv_ptrs = c_ptrs(&argv);
    let env_ptrs = c_ptrs(&env);
    let pid = unsafe { libc::fork() };
    if pid < 0 {
        return Err(io::Error::last_os_error());
    }
    if pid == 0 {
        child_exec(master.as_raw_fd(), slave.as_raw_fd(), &program, &argv_ptrs, &env_ptrs);
    }
    Ok(pid)
}

fn child_exec(
    master: RawFd,
    slave: RawFd,
    program: &CString,
    argv: &[*const libc::c_char],
    env: &[*const libc::c_char],
) -> ! {
    unsafe {
        libc::close(master);
        if libc::setsid() < 0 {
            libc::_exit(127);
        }
        if libc::ioctl(slave, libc::TIOCSCTTY, 0) != 0 {
            libc::_exit(127);
        }
        if libc::dup2(slave, 0) < 0 || libc::dup2(slave, 1) < 0 || libc::dup2(slave, 2) < 0 {
            libc::_exit(127);
        }
        if slave > 2 {
            libc::close(slave);
        }
        libc::syscall(libc::SYS_close_range, 3u32, u32::MAX, libc::CLOSE_RANGE_CLOEXEC);
        libc::signal(libc::SIGPIPE, libc::SIG_DFL);
        let mut mask = std::mem::zeroed::<libc::sigset_t>();
        libc::sigemptyset(&mut mask);
        libc::sigprocmask(libc::SIG_SETMASK, &mask, std::ptr::null_mut());
        libc::execve(program.as_ptr(), argv.as_ptr(), env.as_ptr());
        libc::_exit(127);
    }
}

fn child_env(args: &TerminalArgs) -> io::Result<Vec<CString>> {
    let uid = unsafe { libc::getuid() };
    let mut pairs = vec![
        "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin".to_string(),
        "HOME=/".to_string(),
        format!("USER={uid}"),
        format!("LOGNAME={uid}"),
    ];
    if let Some(term) = &args.term {
        pairs.push(format!("TERM={term}"));
    }
    pairs
        .into_iter()
        .map(|item| CString::new(item).map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "env")))
        .collect()
}

const PENDING_CAP: usize = 65536;

fn pump(master: RawFd, child: i32, grace_ms: u64, max_message: u32) -> io::Result<()> {
    let mut stdin_buf = Vec::new();
    let mut input_pending = Vec::new();
    let mut stdout_pending = Vec::new();
    let mut stdin_eof = false;
    let mut input_ended = false;
    let mut master_eof = false;
    let mut kill_at: Option<Instant> = None;
    let mut child_status: Option<i32> = None;
    loop {
        let none_left = reap_into(&mut child_status, child);
        if kill_at.is_none() && (child_status.is_some() || stdin_eof) {
            kill_at = Some(start_hangup(child, child_status.is_none(), grace_ms));
        }
        if none_left && (stdin_eof || (master_eof && stdout_pending.is_empty())) {
            break;
        }
        if !none_left && kill_at.is_some_and(|when| Instant::now() >= when) {
            signal_descendants(libc::SIGKILL);
        }

        if input_ended && input_pending.is_empty() && !master_eof && child_status.is_none() {
            send_end_of_file(master);
        }

        let mut fds = Vec::new();
        let mut stdin_idx = None;
        let mut master_idx = None;
        if !stdin_eof {
            stdin_idx = Some(fds.len());
            let events = if input_pending.len() < PENDING_CAP {
                libc::POLLIN
            } else {
                0
            };
            fds.push(pollfd(0, events));
        }
        let mut master_events = 0;
        if !master_eof && stdout_pending.len() < PENDING_CAP {
            master_events |= libc::POLLIN;
        }
        if !input_pending.is_empty() {
            master_events |= libc::POLLOUT;
        }
        if master_events != 0 {
            master_idx = Some(fds.len());
            fds.push(pollfd(master, master_events));
        }
        if !stdout_pending.is_empty() && !stdin_eof {
            fds.push(pollfd(1, libc::POLLOUT));
        }
        let timeout = if kill_at.is_some() || input_ended { 20 } else { 200 };
        let rc = unsafe { libc::poll(fds.as_mut_ptr(), fds.len() as libc::nfds_t, timeout) };
        if rc < 0 {
            let err = io::Error::last_os_error();
            if err.kind() == io::ErrorKind::Interrupted {
                continue;
            }
            return Err(err);
        }

        if master_idx.is_some_and(|idx| fds[idx].revents != 0) {
            flush_master(master, &mut input_pending);
            read_master(master, &mut stdout_pending, &mut master_eof);
            if master_eof {
                input_pending.clear();
            }
        }
        if let Some(idx) = stdin_idx {
            let revents = fds[idx].revents;
            if revents & libc::POLLIN != 0 {
                match read_some(0) {
                    Ok(None) => {}
                    Ok(Some(bytes)) if !bytes.is_empty() => {
                        stdin_buf.extend_from_slice(&bytes);
                        stdin_eof = consume_frames(
                            &mut stdin_buf,
                            &mut input_pending,
                            &mut input_ended,
                            master,
                            max_message,
                        )
                        .is_err();
                    }
                    _ => stdin_eof = true,
                }
            } else if revents != 0 {
                stdin_eof = true;
            }
        }
        flush_stdout(&mut stdout_pending)?;
    }
    // Best effort after stdin EOF. The loop already sent everything otherwise.
    read_master(master, &mut stdout_pending, &mut master_eof);
    let _ = flush_stdout(&mut stdout_pending);
    exit_from_status(child_status);
}

/// Reads until the PTY is empty or the pending output reaches its cap.
fn read_master(master: RawFd, pending: &mut Vec<u8>, eof: &mut bool) {
    while !*eof && pending.len() < PENDING_CAP {
        match read_some(master) {
            Ok(None) => return,
            Ok(Some(bytes)) if !bytes.is_empty() => pending.extend_from_slice(&bytes),
            _ => *eof = true,
        }
    }
}

/// Writes the terminal's end-of-file character when the command has read all of
/// its input. The caller repeats it: like a closed pipe, the end stays the end,
/// and one character can be lost while a shell changes the terminal mode.
fn send_end_of_file(master: RawFd) {
    let Ok(slave) = open_slave(master) else {
        return;
    };
    let mut fd = pollfd(slave.as_raw_fd(), libc::POLLIN);
    let mut tio = unsafe { std::mem::zeroed::<libc::termios>() };
    unsafe {
        if libc::poll(&mut fd, 1, 0) != 0 || libc::tcgetattr(master, &mut tio) != 0 {
            return;
        }
        let eof = tio.c_cc[libc::VEOF];
        if eof != 0 {
            libc::write(master, (&raw const eof).cast(), 1);
        }
    }
}

fn consume_frames(
    buf: &mut Vec<u8>,
    input_pending: &mut Vec<u8>,
    input_ended: &mut bool,
    master: RawFd,
    max: u32,
) -> Result<(), ()> {
    loop {
        if buf.len() < 5 {
            return Ok(());
        }
        let len = u32::from_be_bytes(buf[1..5].try_into().unwrap());
        if len > max {
            return Err(());
        }
        if buf.len() < 5 + len as usize {
            return Ok(());
        }
        let frame = decode_frame(&buf[..5 + len as usize], max).map_err(|_| ())?;
        buf.drain(..5 + len as usize);
        match frame {
            Frame::Input(data) => {
                input_pending.extend_from_slice(&data);
                flush_master(master, input_pending);
            }
            Frame::Resize { rows, cols } => {
                let _ = set_winsize(master, rows, cols);
            }
            Frame::InputEnd => *input_ended = true,
        }
    }
}

/// Sends SIGHUP and returns when the grace ends. A child that is already reaped
/// is not signalled; what it left behind is.
fn start_hangup(child: i32, child_running: bool, grace_ms: u64) -> Instant {
    if child_running {
        unsafe {
            libc::kill(-child, libc::SIGHUP);
            libc::kill(child, libc::SIGHUP);
        }
    } else {
        signal_descendants(libc::SIGHUP);
    }
    Instant::now() + Duration::from_millis(grace_ms)
}

fn signal_descendants(signal: i32) {
    let self_pid = std::process::id() as i32;
    let Ok(snap) = snapshot_parents() else {
        return;
    };
    for &pid in snap.keys() {
        if pid != self_pid && is_descendant(pid, self_pid, &snap) {
            unsafe {
                libc::kill(pid, signal);
            }
        }
    }
}

fn is_descendant(pid: i32, ancestor: i32, snap: &HashMap<i32, i32>) -> bool {
    let mut current = pid;
    let mut seen = std::collections::HashSet::new();
    loop {
        if !seen.insert(current) {
            return false;
        }
        let Some(&ppid) = snap.get(&current) else {
            return false;
        };
        if ppid == ancestor {
            return true;
        }
        if ppid <= 1 {
            return false;
        }
        current = ppid;
    }
}

fn snapshot_parents() -> io::Result<HashMap<i32, i32>> {
    let mut snap = HashMap::new();
    for entry in std::fs::read_dir("/proc")? {
        let entry = entry?;
        let Some(name) = entry.file_name().to_str().map(str::to_string) else {
            continue;
        };
        let Ok(pid) = name.parse::<i32>() else {
            continue;
        };
        if let Some(ppid) = read_ppid(pid) {
            snap.insert(pid, ppid);
        }
    }
    Ok(snap)
}

fn read_ppid(pid: i32) -> Option<i32> {
    let data = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let end = data.rfind(')')?;
    let rest = data.get(end + 2..)?.trim_start();
    let mut fields = rest.split_whitespace();
    let _state = fields.next()?;
    fields.next()?.parse().ok()
}

/// Reaps what has exited. Returns true when nothing is left: the wrapper is a
/// subreaper, so no children means no descendants.
fn reap_into(status_out: &mut Option<i32>, child: i32) -> bool {
    loop {
        let mut status = 0;
        let pid = unsafe { libc::waitpid(-1, &mut status, libc::WNOHANG) };
        if pid < 0 {
            return io::Error::last_os_error().raw_os_error() == Some(libc::ECHILD);
        }
        if pid == 0 {
            return false;
        }
        if pid == child {
            *status_out = Some(status);
        }
    }
}

fn exit_from_status(status: Option<i32>) -> ! {
    let code = match status {
        Some(status) if libc::WIFEXITED(status) => libc::WEXITSTATUS(status),
        Some(status) if libc::WIFSIGNALED(status) => 128 + libc::WTERMSIG(status),
        _ => 1,
    };
    std::process::exit(code);
}

fn flush_stdout(pending: &mut Vec<u8>) -> io::Result<()> {
    while !pending.is_empty() {
        let n = unsafe { libc::write(1, pending.as_ptr().cast(), pending.len()) };
        if n > 0 {
            pending.drain(..n as usize);
            continue;
        }
        if n < 0 {
            let err = io::Error::last_os_error();
            if err.kind() == io::ErrorKind::WouldBlock || err.kind() == io::ErrorKind::Interrupted {
                return Ok(());
            }
            if err.raw_os_error() == Some(libc::EPIPE) {
                pending.clear();
                return Ok(());
            }
            return Err(err);
        }
        return Ok(());
    }
    Ok(())
}

fn flush_master(fd: RawFd, pending: &mut Vec<u8>) {
    while !pending.is_empty() {
        let n = unsafe { libc::write(fd, pending.as_ptr().cast(), pending.len()) };
        if n > 0 {
            pending.drain(..n as usize);
            continue;
        }
        if n < 0 {
            let err = io::Error::last_os_error();
            if err.kind() == io::ErrorKind::Interrupted {
                continue;
            }
        }
        break;
    }
}

fn read_some(fd: RawFd) -> io::Result<Option<Vec<u8>>> {
    let mut buf = [0u8; 4096];
    let n = unsafe { libc::read(fd, buf.as_mut_ptr().cast(), buf.len()) };
    if n > 0 {
        return Ok(Some(buf[..n as usize].to_vec()));
    }
    if n == 0 {
        return Ok(Some(Vec::new()));
    }
    let err = io::Error::last_os_error();
    if err.kind() == io::ErrorKind::WouldBlock {
        return Ok(None);
    }
    Err(err)
}

fn pollfd(fd: RawFd, events: i16) -> libc::pollfd {
    libc::pollfd {
        fd,
        events,
        revents: 0,
    }
}

fn set_nonblock(fd: RawFd) -> io::Result<()> {
    let flags = unsafe { libc::fcntl(fd, libc::F_GETFL) };
    if flags < 0 {
        return Err(io::Error::last_os_error());
    }
    if unsafe { libc::fcntl(fd, libc::F_SETFL, flags | libc::O_NONBLOCK) } != 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

fn resolve_program(argv0: &str) -> io::Result<CString> {
    if argv0.contains('/') {
        return CString::new(argv0).map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "argv"));
    }
    let path = std::env::var_os("PATH").unwrap_or_else(|| OsString::from("/usr/bin:/bin"));
    for dir in std::env::split_paths(&path) {
        let candidate = dir.join(argv0);
        if candidate.is_file() {
            return CString::new(candidate.into_os_string().into_vec())
                .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "argv"));
        }
    }
    CString::new(argv0).map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "argv"))
}

fn c_strings(values: &[String]) -> io::Result<Vec<CString>> {
    values
        .iter()
        .map(|value| CString::new(value.as_str()).map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "argv")))
        .collect()
}

fn c_ptrs(values: &[CString]) -> Vec<*const libc::c_char> {
    let mut ptrs: Vec<*const libc::c_char> = values.iter().map(|value| value.as_ptr()).collect();
    ptrs.push(std::ptr::null());
    ptrs
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn terminal_rejects_missing_grace_ms() {
        let err = parse_terminal_args(&["aic-launcher".into(), "terminal".into()]).unwrap_err();
        assert!(err.contains("grace-ms"), "{err}");
    }

    #[test]
    fn terminal_frame_resize_is_four_bytes() {
        let frame = vec![2, 0, 0, 0, 3, 1, 2, 3];
        let err = decode_frame(&frame, 65536).unwrap_err();
        assert!(err.contains("resize"), "{err}");
    }

    #[test]
    fn terminal_frame_rejects_oversize_against_a_caller_limit() {
        let mut frame = vec![1, 0, 0, 0, 9];
        frame.extend_from_slice(&[0; 9]);
        let err = decode_frame(&frame, 8).unwrap_err();
        assert!(err.contains("maximum"), "{err}");
    }

    #[test]
    fn terminal_default_argv_is_bin_sh() {
        let parsed = parse_terminal_args(&[
            "aic-launcher".into(),
            "terminal".into(),
            "--grace-ms".into(),
            "1".into(),
            "--max-message-bytes".into(),
            "64".into(),
            "--rows".into(),
            "24".into(),
            "--cols".into(),
            "80".into(),
            "--".into(),
        ])
        .unwrap();
        assert_eq!(parsed.argv, vec!["/bin/sh".to_string()]);
    }
}

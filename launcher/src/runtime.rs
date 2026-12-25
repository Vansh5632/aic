use rustix::event::{PollFd, PollFlags};
use rustix::io::Errno;
use rustix::process::Signal;
use std::collections::VecDeque;
use std::io;
use std::os::fd::{AsFd, AsRawFd, FromRawFd, OwnedFd};
use std::path::Path;

use crate::cancel::{self, CancelWait};
use crate::frame::{self, FrameDecoder, FrameItem};
use crate::instance_id::InstanceId;
use crate::log::BoundedLog;
use crate::notes::NoteLine;
use crate::proto::attempt_observation::Exit;
use crate::proto::client_frame::Body as ClientBody;
use crate::proto::launcher_frame::Body as LauncherBody;
use crate::proto::{
    AttemptEvent, AttemptObservation, AttemptPhase, CancelReply, ClientFrame, Error, ErrorCode,
    HelloReply, InspectReply, LaunchReply, LauncherFrame, ReadLogReply, ShutdownReply,
};
use crate::reap::{self, Reaped};
use crate::session::{self, HelloOutcome, Session};
use crate::slot::{self, LaunchDecision, Slot};
use crate::spawn;
use crate::EVENT_QUEUE_CAPACITY;

const LOG_DIR: &str = "/run/aic-launcher";
const READ_SIZE: usize = 8192;

struct Active {
    obs: AttemptObservation,
    leader_pid: i32,
    pgid: i32,
    pidfd: Option<OwnedFd>,
    leader_alive: bool,
    cancel: Option<CancelWait>,
    log_read: Option<OwnedFd>,
    log: BoundedLog,
}

struct Runtime {
    instance_id: InstanceId,
    session: Session,
    slot: Slot,
    decoder: FrameDecoder,
    priority: VecDeque<u8>,
    notes: NoteLine,
    stdin_eof: bool,
    stdout_dead: bool,
    wait_for_escapes: bool,
    signalfd: OwnedFd,
    timerfd: OwnedFd,
    active: Option<Active>,
    exit_when_clear: bool,
}

pub fn run() -> Result<(), String> {
    let mut runtime = Runtime::start().map_err(|err| err.to_string())?;
    runtime.loop_forever().map_err(|err| err.to_string())
}

impl Runtime {
    fn start() -> io::Result<Self> {
        unsafe {
            libc::signal(libc::SIGPIPE, libc::SIG_IGN);
            if libc::prctl(libc::PR_SET_DUMPABLE, 0, 0, 0, 0) != 0 {
                return Err(io::Error::last_os_error());
            }
        }
        set_nonblock(std::io::stdin())?;
        set_nonblock(std::io::stdout())?;
        Ok(Self {
            instance_id: spawn::instance_id()?,
            session: Session::default(),
            slot: Slot::new(),
            decoder: FrameDecoder::default(),
            priority: VecDeque::new(),
            notes: NoteLine::new(EVENT_QUEUE_CAPACITY),
            stdin_eof: false,
            stdout_dead: false,
            wait_for_escapes: false,
            signalfd: open_signalfd()?,
            timerfd: rustix::time::timerfd_create(
                rustix::time::TimerfdClockId::Monotonic,
                rustix::time::TimerfdFlags::NONBLOCK | rustix::time::TimerfdFlags::CLOEXEC,
            )
            .map_err(io::Error::from)?,
            active: None,
            exit_when_clear: false,
        })
    }

    fn loop_forever(&mut self) -> io::Result<()> {
        let mut scratch = [0u8; READ_SIZE];
        loop {
            self.write_pending()?;
            if self.exit_when_clear
                && self.active.is_none()
                && self.priority.is_empty()
                && self.notes.is_empty()
            {
                return Ok(());
            }
            self.poll_once(&mut scratch)?;
        }
    }

    fn poll_once(&mut self, scratch: &mut [u8]) -> io::Result<()> {
        let stdin = std::io::stdin();
        let stdout = std::io::stdout();
        let timeout = if self.stdin_eof { 200 } else { -1 };
        let want_out = !self.priority.is_empty() || !self.notes.is_empty();
        let watch_stdin = !self.stdin_eof;
        let mut fds = Vec::new();
        let stdin_idx = if watch_stdin {
            let idx = fds.len();
            fds.push(PollFd::new(&stdin, PollFlags::IN));
            Some(idx)
        } else {
            None
        };
        let stdout_idx = fds.len();
        let mut out_flags = PollFlags::empty();
        if want_out {
            out_flags |= PollFlags::OUT;
        }
        fds.push(PollFd::new(&stdout, out_flags));
        let sig_idx = fds.len();
        fds.push(PollFd::new(&self.signalfd, PollFlags::IN));
        let timer_idx = fds.len();
        fds.push(PollFd::new(&self.timerfd, PollFlags::IN));
        let log_idx = self
            .active
            .as_ref()
            .and_then(|active| active.log_read.as_ref())
            .map(|fd| {
                let idx = fds.len();
                fds.push(PollFd::new(fd, PollFlags::IN));
                idx
            });
        let pid_idx = self
            .active
            .as_ref()
            .and_then(|active| active.pidfd.as_ref())
            .map(|fd| {
                let idx = fds.len();
                fds.push(PollFd::new(fd, PollFlags::IN));
                idx
            });

        match rustix::event::poll(&mut fds, timeout) {
            Ok(_) => {}
            Err(Errno::INTR) => return Ok(()),
            Err(err) => return Err(io::Error::from(err)),
        }

        let sig_ready = fds[sig_idx].revents().intersects(PollFlags::IN);
        let timer_ready = fds[timer_idx].revents().intersects(PollFlags::IN);
        let log_ready = log_idx
            .map(|idx| {
                fds[idx]
                    .revents()
                    .intersects(PollFlags::IN | PollFlags::HUP)
            })
            .unwrap_or(false);
        let pid_ready = pid_idx
            .map(|idx| {
                fds[idx]
                    .revents()
                    .intersects(PollFlags::IN | PollFlags::HUP)
            })
            .unwrap_or(false);
        let stdin_ready = stdin_idx
            .map(|idx| {
                fds[idx]
                    .revents()
                    .intersects(PollFlags::IN | PollFlags::HUP)
            })
            .unwrap_or(false);
        let stdout_hup = fds[stdout_idx]
            .revents()
            .intersects(PollFlags::ERR | PollFlags::HUP);
        drop(fds);

        if sig_ready {
            self.drain_signalfd()?;
        }
        if timer_ready {
            self.on_timer()?;
        }
        if log_ready {
            self.drain_log(scratch)?;
        }
        if pid_ready {
            self.on_children()?;
        } else {
            // The leader may already have been reaped. The log pipe can
            // reach EOF on a later wake, and that wake has no pidfd event.
            self.finish_if_ready()?;
        }
        if stdin_ready || self.stdin_eof {
            self.read_stdin(scratch)?;
        }
        if stdout_hup && want_out {
            self.stdout_dead = true;
        }
        Ok(())
    }

    fn read_stdin(&mut self, scratch: &mut [u8]) -> io::Result<()> {
        loop {
            match rustix::io::read(std::io::stdin(), scratch) {
                Ok(0) => {
                    self.stdin_eof = true;
                    return Ok(());
                }
                Ok(n) => {
                    self.stdin_eof = false;
                    let items = self.decoder.push(&scratch[..n]);
                    for item in items {
                        self.on_frame(item);
                    }
                }
                Err(Errno::AGAIN) => return Ok(()),
                Err(Errno::INTR) => continue,
                Err(err) => return Err(io::Error::from(err)),
            }
        }
    }

    fn on_frame(&mut self, item: FrameItem) {
        match item {
            FrameItem::Bad => self.send_error("", ErrorCode::BadFrame as i32, "frame is corrupt"),
            FrameItem::Payload(payload) => match frame::decode_client(&payload) {
                Err(()) => self.send_error("", ErrorCode::BadFrame as i32, "frame is corrupt"),
                Ok(frame) => self.on_client(frame),
            },
        }
    }

    fn on_client(&mut self, frame: ClientFrame) {
        let request_id = frame.request_id;
        if request_id.is_empty() {
            self.send_error("", ErrorCode::InvalidRequest as i32, "request_id is empty");
            return;
        }
        let Some(body) = frame.body else {
            self.send_error(
                &request_id,
                ErrorCode::InvalidRequest as i32,
                "frame has no command",
            );
            return;
        };
        if let ClientBody::Hello(hello) = body {
            self.on_hello(&request_id, hello.protocol_version, frame.session_epoch);
            return;
        }
        if let Err((code, message)) = session::check_command(&self.session, frame.session_epoch) {
            self.send_error(&request_id, code, &message);
            return;
        }
        match body {
            ClientBody::Hello(_) => {}
            ClientBody::Launch(launch) => self.on_launch(&request_id, launch),
            ClientBody::Inspect(inspect) => self.on_inspect(&request_id, &inspect.attempt_id),
            ClientBody::Cancel(cancel) => {
                self.on_cancel(&request_id, cancel.attempt_id, cancel.grace_ms)
            }
            ClientBody::Shutdown(_) => self.on_shutdown(&request_id),
            ClientBody::ReadLog(read) => {
                self.on_read_log(&request_id, read.attempt_id, read.offset, read.max_bytes)
            }
        }
    }

    fn on_hello(&mut self, request_id: &str, version: u32, epoch: u64) {
        match session::apply_hello(&mut self.session, version, epoch) {
            HelloOutcome::Reject { code, message } => self.send_error(request_id, code, &message),
            HelloOutcome::Ok { previous, current } => {
                self.send(
                    LauncherBody::HelloReply(HelloReply {
                        protocol_version: crate::PROTOCOL_VERSION,
                        previous_epoch: previous,
                        current_epoch: current,
                    }),
                    request_id,
                );
            }
        }
    }

    fn on_launch(&mut self, request_id: &str, launch: crate::proto::Launch) {
        match self.slot.decide_launch(&launch) {
            Err((code, message)) => self.send_error(request_id, code, &message),
            Ok(LaunchDecision::Duplicate(obs)) => {
                self.send(
                    LauncherBody::LaunchReply(LaunchReply {
                        duplicate: true,
                        observation: Some(obs),
                    }),
                    request_id,
                );
            }
            Ok(LaunchDecision::Spawn) => self.spawn_attempt(request_id, launch),
        }
    }

    fn spawn_attempt(&mut self, request_id: &str, launch: crate::proto::Launch) {
        let mut obs = blank_obs(&launch);
        obs.phase = AttemptPhase::Accepted as i32;
        self.note_event(obs.clone());
        let close_fds = [self.signalfd.as_raw_fd(), self.timerfd.as_raw_fd()];
        let log =
            match BoundedLog::open(Path::new(LOG_DIR), &launch.attempt_id, launch.log_max_bytes) {
                Ok(log) => log,
                Err(err) => {
                    self.fail_start(request_id, obs, &format!("log open failed: {}", err.kind()));
                    return;
                }
            };
        let close_fds = [close_fds[0], close_fds[1], log.file().as_raw_fd()];
        match spawn::spawn_job(&launch, &close_fds) {
            Err(err) => self.fail_start(request_id, obs, &err.to_string()),
            Ok(spawned) => {
                if spawn::failpoint("after_spawn_before_started") {
                    std::process::exit(77);
                }
                obs.phase = AttemptPhase::Running as i32;
                obs.group_empty = false;
                self.note_event(obs.clone());
                self.slot.active = Some(obs.clone());
                let _ = set_nonblock(&spawned.log_read);
                self.active = Some(Active {
                    obs: obs.clone(),
                    leader_pid: spawned.pid,
                    pgid: spawned.pid,
                    pidfd: Some(spawned.pidfd),
                    leader_alive: true,
                    cancel: None,
                    log_read: Some(spawned.log_read),
                    log,
                });
                self.send(
                    LauncherBody::LaunchReply(LaunchReply {
                        duplicate: false,
                        observation: Some(obs),
                    }),
                    request_id,
                );
            }
        }
    }

    fn fail_start(&mut self, request_id: &str, mut obs: AttemptObservation, message: &str) {
        obs.phase = AttemptPhase::StartFailed as i32;
        obs.start_error = message.into();
        obs.group_empty = true;
        self.note_event(obs.clone());
        self.slot.active = None;
        self.slot.last_terminal = Some(obs.clone());
        self.send(
            LauncherBody::LaunchReply(LaunchReply {
                duplicate: false,
                observation: Some(obs),
            }),
            request_id,
        );
    }

    fn on_inspect(&mut self, request_id: &str, attempt_id: &str) {
        self.refresh_active();
        match self.slot.inspect(attempt_id) {
            Err((code, message)) => self.send_error(request_id, code, &message),
            Ok(obs) => self.send(
                LauncherBody::InspectReply(InspectReply {
                    present: obs.is_some(),
                    observation: obs,
                }),
                request_id,
            ),
        }
    }

    fn on_cancel(&mut self, request_id: &str, attempt_id: String, grace_ms: u64) {
        self.refresh_active();
        let known = match self.slot.remember(&attempt_id) {
            Some(obs) => obs.clone(),
            None => {
                self.send_error(
                    request_id,
                    ErrorCode::UnknownAttempt as i32,
                    "attempt is not known to this launcher",
                );
                return;
            }
        };
        if slot::phase_is_terminal(known.phase)
            && self.active.as_ref().map(|a| a.obs.attempt_id.as_str()) != Some(attempt_id.as_str())
        {
            self.send(
                LauncherBody::CancelReply(CancelReply {
                    observation: Some(known),
                }),
                request_id,
            );
            return;
        }
        let arm = {
            let Some(active) = self.active.as_mut() else {
                self.send(
                    LauncherBody::CancelReply(CancelReply {
                        observation: Some(known),
                    }),
                    request_id,
                );
                return;
            };
            if active.obs.attempt_id != attempt_id {
                self.send_error(
                    request_id,
                    ErrorCode::UnknownAttempt as i32,
                    "attempt is not the active job",
                );
                return;
            }
            if let Some(cancel) = active.cancel.as_mut() {
                cancel.request_id = request_id.to_string();
                return;
            }
            active.cancel = Some(CancelWait {
                request_id: request_id.to_string(),
                escalated: grace_ms == 0,
            });
            let sig = if grace_ms == 0 {
                Signal::Kill
            } else {
                Signal::Term
            };
            cancel::signal_job(active.pgid, active.pidfd.as_ref(), sig);
            grace_ms != 0
        };
        if arm {
            if let Err(err) = cancel::arm_grace(&self.timerfd, grace_ms) {
                eprintln!("aic-launcher: arm cancel timer: {err}");
            }
        }
        self.on_children().ok();
    }

    fn on_read_log(&mut self, request_id: &str, attempt_id: String, offset: u64, max_bytes: u64) {
        self.refresh_active();
        let Some(obs) = self.slot.remember(&attempt_id).cloned() else {
            self.send_error(
                request_id,
                ErrorCode::UnknownAttempt as i32,
                "attempt is not known to this launcher",
            );
            return;
        };
        let pipe_eof = match &self.active {
            Some(active) if active.obs.attempt_id == attempt_id => active.log_read.is_none(),
            _ => true,
        };
        let path = Path::new(LOG_DIR).join(format!("{attempt_id}.log"));
        match crate::log::read_file(
            &path,
            offset,
            max_bytes,
            obs.log_bytes_written,
            obs.log_bytes_dropped,
            slot::phase_is_terminal(obs.phase),
            pipe_eof,
        ) {
            Ok(window) => self.send(
                LauncherBody::ReadLogReply(ReadLogReply {
                    data: window.data,
                    next_offset: window.next_offset,
                    complete: window.complete,
                    truncated: window.truncated,
                }),
                request_id,
            ),
            Err(_) => self.send_error(
                request_id,
                ErrorCode::InvalidRequest as i32,
                "log read failed",
            ),
        }
    }

    fn on_shutdown(&mut self, request_id: &str) {
        self.slot.admission_open = false;
        self.exit_when_clear = true;
        let slot_empty = self.active.is_none();
        let escaped = self
            .active
            .as_ref()
            .map(|a| a.obs.escaped_pids.clone())
            .unwrap_or_default();
        self.send(
            LauncherBody::ShutdownReply(ShutdownReply {
                admission_closed: true,
                slot_empty,
                escaped_pids: escaped,
            }),
            request_id,
        );
    }

    fn on_timer(&mut self) -> io::Result<()> {
        let mut buf = [0u8; 8];
        loop {
            match rustix::io::read(&self.timerfd, &mut buf) {
                Ok(_) => {}
                Err(Errno::AGAIN) => break,
                Err(Errno::INTR) => continue,
                Err(err) => return Err(io::Error::from(err)),
            }
        }
        if let Some(active) = self.active.as_mut() {
            if active.cancel.is_some() {
                active.cancel.as_mut().unwrap().escalated = true;
                let pgid = active.pgid;
                cancel::signal_job(pgid, active.pidfd.as_ref(), Signal::Kill);
            }
        }
        let _ = cancel::disarm(&self.timerfd);
        self.on_children()
    }

    fn drain_signalfd(&mut self) -> io::Result<()> {
        let mut info = [0u8; 128];
        loop {
            match rustix::io::read(&self.signalfd, &mut info) {
                Ok(0) => break,
                Ok(n) if n >= 8 => {
                    let signo = i32::from_ne_bytes(info[0..4].try_into().unwrap());
                    if signo == libc::SIGTERM {
                        self.on_pid1_sigterm();
                    }
                    if signo == libc::SIGCHLD {
                        self.on_children()?;
                    }
                }
                Ok(_) => {}
                Err(Errno::AGAIN) => break,
                Err(Errno::INTR) => continue,
                Err(err) => return Err(io::Error::from(err)),
            }
        }
        Ok(())
    }

    fn on_pid1_sigterm(&mut self) {
        self.slot.admission_open = false;
        self.exit_when_clear = true;
        self.wait_for_escapes = true;
        if let Some(active) = self.active.as_mut() {
            let pgid = active.pgid;
            cancel::signal_job(pgid, active.pidfd.as_ref(), Signal::Term);
        }
    }

    fn on_children(&mut self) -> io::Result<()> {
        let reaped = reap::reap_children()?;
        self.apply_reaped(&reaped);
        self.finish_if_ready()
    }

    fn apply_reaped(&mut self, reaped: &[Reaped]) {
        let Some(active) = self.active.as_mut() else {
            return;
        };
        for child in reaped {
            if child.pid == active.leader_pid {
                active.leader_alive = false;
                active.pidfd = None;
                active.obs.phase = AttemptPhase::Exited as i32;
                active.obs.exit = match (child.exit_code, child.term_signal) {
                    (_, Some(sig)) => Some(Exit::TermSignal(sig)),
                    (Some(code), None) => Some(Exit::ExitCode(code)),
                    (None, None) => None,
                };
            }
        }
    }

    fn finish_if_ready(&mut self) -> io::Result<()> {
        self.refresh_active();
        let wait_for_escapes = self.wait_for_escapes;
        if !wait_for_escapes {
            self.release_escaped_log()?;
        }
        let ready = self.active.as_ref().is_some_and(|active| {
            let hold = wait_for_escapes && !active.obs.escaped_pids.is_empty();
            // The pipe can still hold bytes after the leader is reaped.
            // Retiring the attempt first drops those bytes and tells a
            // reader the log is complete.
            let log_open = active.log_read.is_some();
            !active.leader_alive && active.obs.group_empty && !hold && !log_open
        });
        if !ready {
            return Ok(());
        }
        let active = self.active.take().expect("ready");
        let request = active.cancel.map(|cancel| cancel.request_id);
        self.slot.active = None;
        self.slot.last_terminal = Some(active.obs.clone());
        self.note_event(active.obs.clone());
        if let Some(request_id) = request {
            self.send(
                LauncherBody::CancelReply(CancelReply {
                    observation: Some(active.obs),
                }),
                &request_id,
            );
        }
        let _ = cancel::disarm(&self.timerfd);
        Ok(())
    }

    /// An escaped process can hold the log pipe open for as long as it lives.
    /// The job is over once the leader is reaped and its group is empty, so keep
    /// what the pipe holds now and stop reading. The read is bounded by the pipe
    /// capacity, because the escaped process may still be writing.
    fn release_escaped_log(&mut self) -> io::Result<()> {
        let Some(active) = self.active.as_mut() else {
            return Ok(());
        };
        if active.leader_alive || !active.obs.group_empty || active.obs.escaped_pids.is_empty() {
            return Ok(());
        }
        let Some(fd) = active.log_read.take() else {
            return Ok(());
        };
        let mut left = rustix::pipe::fcntl_getpipe_size(&fd).map_err(io::Error::from)?;
        let mut buf = [0u8; 4096];
        while left > 0 {
            let want = left.min(buf.len());
            match rustix::io::read(&fd, &mut buf[..want]) {
                Ok(0) | Err(Errno::AGAIN) => break,
                Ok(n) => {
                    active.log.write_all_bounded(&buf[..n])?;
                    left -= n;
                }
                Err(Errno::INTR) => continue,
                Err(err) => return Err(io::Error::from(err)),
            }
        }
        self.refresh_active();
        Ok(())
    }

    fn refresh_active(&mut self) {
        let Some(active) = self.active.as_mut() else {
            return;
        };
        if let Ok((group_empty, escaped)) = reap::scan_job(active.pgid) {
            active.obs.group_empty = group_empty;
            active.obs.escaped_pids = escaped;
        }
        let (written, dropped) = active.log.counts();
        active.obs.log_bytes_written = written;
        active.obs.log_bytes_dropped = dropped;
        active.obs.events_dropped = self.notes.dropped();
        if active.leader_alive {
            active.obs.phase = if active.obs.phase == AttemptPhase::Accepted as i32 {
                AttemptPhase::Accepted as i32
            } else {
                AttemptPhase::Running as i32
            };
        }
        self.slot.active = Some(active.obs.clone());
    }

    fn drain_log(&mut self, scratch: &mut [u8]) -> io::Result<()> {
        // One read per poll wake. Draining until EAGAIN would starve stdin
        // and the cancel timer while a job writes faster than this loop.
        loop {
            enum Step {
                Eof,
                Data(Vec<u8>),
                Wait,
            }
            let step = {
                let Some(active) = self.active.as_mut() else {
                    return Ok(());
                };
                let Some(fd) = active.log_read.as_ref() else {
                    return Ok(());
                };
                match rustix::io::read(fd, scratch) {
                    Ok(0) => Step::Eof,
                    Ok(n) => Step::Data(scratch[..n].to_vec()),
                    Err(Errno::AGAIN) => Step::Wait,
                    Err(Errno::INTR) => continue,
                    Err(err) => return Err(io::Error::from(err)),
                }
            };
            let Some(active) = self.active.as_mut() else {
                return Ok(());
            };
            match step {
                Step::Eof => active.log_read = None,
                Step::Data(chunk) => active.log.write_all_bounded(&chunk)?,
                Step::Wait => {}
            }
            return Ok(());
        }
    }

    fn note_event(&mut self, mut obs: AttemptObservation) {
        self.notes.stamp(&mut obs);
        let frame = self.frame(
            LauncherBody::AttemptEvent(AttemptEvent {
                observation: Some(obs),
            }),
            "",
        );
        self.notes.push(frame::encode_launcher(&frame));
    }

    fn send(&mut self, body: LauncherBody, request_id: &str) {
        let frame = self.frame(body, request_id);
        self.priority.extend(frame::encode_launcher(&frame));
    }

    fn send_error(&mut self, request_id: &str, code: i32, message: &str) {
        self.send(
            LauncherBody::Error(Error {
                code,
                message: message.into(),
            }),
            request_id,
        );
    }

    fn frame(&self, body: LauncherBody, request_id: &str) -> LauncherFrame {
        LauncherFrame {
            launcher_instance_id: self.instance_id.to_string(),
            session_epoch: self.session.epoch,
            request_id: request_id.into(),
            body: Some(body),
        }
    }

    fn write_pending(&mut self) -> io::Result<()> {
        let mut dead = self.stdout_dead;
        write_bytes(&mut dead, &mut self.priority)?;
        if dead {
            self.notes.clear();
        } else {
            write_notes(&mut dead, &mut self.notes)?;
        }
        self.stdout_dead = dead;
        Ok(())
    }
}

fn write_notes(stdout_dead: &mut bool, notes: &mut NoteLine) -> io::Result<()> {
    if *stdout_dead {
        notes.clear();
        return Ok(());
    }
    loop {
        let pending = notes.next_bytes();
        if pending.is_empty() {
            return Ok(());
        }
        match rustix::io::write(std::io::stdout(), &pending) {
            Ok(0) => return Ok(()),
            Ok(n) => notes.consume(n),
            Err(Errno::AGAIN) => return Ok(()),
            Err(Errno::INTR) => continue,
            Err(Errno::PIPE) => {
                *stdout_dead = true;
                notes.clear();
                return Ok(());
            }
            Err(err) => return Err(io::Error::from(err)),
        }
    }
}

fn blank_obs(launch: &crate::proto::Launch) -> AttemptObservation {
    AttemptObservation {
        attempt_id: launch.attempt_id.clone(),
        environment_id: launch.environment_id.clone(),
        runtime_generation: launch.runtime_generation,
        job_id: launch.job_id.clone(),
        phase: AttemptPhase::Accepted as i32,
        group_empty: true,
        escaped_pids: Vec::new(),
        log_bytes_written: 0,
        log_bytes_dropped: 0,
        events_dropped: 0,
        start_error: String::new(),
        exit: None,
    }
}

fn set_nonblock(fd: impl AsFd) -> io::Result<()> {
    let flags = rustix::fs::fcntl_getfl(&fd).map_err(io::Error::from)?;
    rustix::fs::fcntl_setfl(&fd, flags | rustix::fs::OFlags::NONBLOCK).map_err(io::Error::from)?;
    Ok(())
}

fn open_signalfd() -> io::Result<OwnedFd> {
    unsafe {
        let mut mask = std::mem::zeroed::<libc::sigset_t>();
        if libc::sigemptyset(&mut mask) != 0 {
            return Err(io::Error::last_os_error());
        }
        if libc::sigaddset(&mut mask, libc::SIGCHLD) != 0
            || libc::sigaddset(&mut mask, libc::SIGTERM) != 0
        {
            return Err(io::Error::last_os_error());
        }
        if libc::sigprocmask(libc::SIG_BLOCK, &mask, std::ptr::null_mut()) != 0 {
            return Err(io::Error::last_os_error());
        }
        let fd = libc::signalfd(-1, &mask, libc::SFD_NONBLOCK | libc::SFD_CLOEXEC);
        if fd < 0 {
            return Err(io::Error::last_os_error());
        }
        Ok(OwnedFd::from_raw_fd(fd))
    }
}

fn write_bytes(stdout_dead: &mut bool, queue: &mut VecDeque<u8>) -> io::Result<()> {
    if *stdout_dead {
        queue.clear();
        return Ok(());
    }
    while !queue.is_empty() {
        let (first, _) = queue.as_slices();
        if first.is_empty() {
            break;
        }
        match rustix::io::write(std::io::stdout(), first) {
            Ok(0) => return Ok(()),
            Ok(n) => {
                queue.drain(..n);
            }
            Err(Errno::AGAIN) => return Ok(()),
            Err(Errno::INTR) => continue,
            Err(Errno::PIPE) => {
                *stdout_dead = true;
                queue.clear();
                return Ok(());
            }
            Err(err) => return Err(io::Error::from(err)),
        }
    }
    Ok(())
}

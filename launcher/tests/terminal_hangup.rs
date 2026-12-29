use std::fs;
use std::io::{Read, Write};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

#[test]
fn terminal_hangup_when_stdout_pipe_is_unread() {
    let bin = env!("CARGO_BIN_EXE_aic-launcher");
    let mut child = Command::new(bin)
        .args([
            "terminal",
            "--grace-ms",
            "200",
            "--max-message-bytes",
            "65536",
            "--rows",
            "24",
            "--cols",
            "80",
            "--",
            "/bin/sh",
            "-c",
            "while true; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done",
        ])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .expect("spawn wrapper");
    let stdin = child.stdin.take().expect("stdin");
    // Leave stdout unread so the pipe fills.
    let _stdout = child.stdout.take().expect("stdout");
    std::thread::sleep(Duration::from_millis(300));
    drop(stdin);
    let deadline = Instant::now() + Duration::from_secs(5);
    loop {
        if let Some(status) = child.try_wait().expect("wait") {
            let _ = status;
            return;
        }
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("wrapper did not hang up while stdout was unread");
        }
        std::thread::sleep(Duration::from_millis(50));
    }
}

#[test]
fn terminal_runs_echo_and_exits() {
    let bin = env!("CARGO_BIN_EXE_aic-launcher");
    let mut child = Command::new(bin)
        .args([
            "terminal",
            "--grace-ms",
            "200",
            "--max-message-bytes",
            "65536",
            "--rows",
            "24",
            "--cols",
            "80",
            "--",
            "/bin/sh",
            "-c",
            "printf 'terminal-ok\\n'",
        ])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn wrapper");
    let stdin = child.stdin.take().expect("stdin");
    // Keep stdin open until the command exits, then close it.
    std::thread::sleep(Duration::from_millis(200));
    drop(stdin);
    let output = child.wait_with_output_timeout();
    let text = String::from_utf8_lossy(&output.stdout);
    assert!(text.contains("terminal-ok"), "stdout={text:?} stderr={:?}", String::from_utf8_lossy(&output.stderr));
}

trait WaitOutput {
    fn wait_with_output_timeout(self) -> std::process::Output;
}

impl WaitOutput for std::process::Child {
    fn wait_with_output_timeout(mut self) -> std::process::Output {
        let deadline = Instant::now() + Duration::from_secs(5);
        loop {
            if self.try_wait().expect("wait").is_some() {
                return self.wait_with_output().expect("output");
            }
            if Instant::now() >= deadline {
                let _ = self.kill();
                panic!("wrapper did not exit");
            }
            std::thread::sleep(Duration::from_millis(50));
        }
    }
}

fn write_input(stdin: &mut std::process::ChildStdin, data: &[u8]) {
    let mut frame = vec![1u8];
    frame.extend_from_slice(&(data.len() as u32).to_be_bytes());
    frame.extend_from_slice(data);
    stdin.write_all(&frame).unwrap();
}

fn spawn_wrapper(args: &[&str]) -> std::process::Child {
    let bin = env!("CARGO_BIN_EXE_aic-launcher");
    let mut cmd = Command::new(bin);
    cmd.args([
        "terminal",
        "--grace-ms",
        "200",
        "--max-message-bytes",
        "1048576",
        "--rows",
        "24",
        "--cols",
        "80",
        "--",
    ]);
    cmd.args(args);
    cmd.stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn wrapper")
}

#[test]
fn terminal_drains_one_mib_with_slow_reader() {
    let mut child = spawn_wrapper(&["/bin/sh", "-c", "dd if=/dev/zero bs=1024 count=1024 2>/dev/null"]);
    let stdin = child.stdin.take().expect("stdin");
    let mut stdout = child.stdout.take().expect("stdout");
    let mut got = Vec::new();
    let mut buf = [0u8; 1024];
    let deadline = Instant::now() + Duration::from_secs(15);
    loop {
        match stdout.read(&mut buf) {
            Ok(0) => break,
            Ok(n) => {
                got.extend_from_slice(&buf[..n]);
                std::thread::sleep(Duration::from_millis(1));
            }
            Err(_) => break,
        }
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("slow reader timed out with {} bytes", got.len());
        }
    }
    drop(stdin);
    let status = child.wait().expect("wait");
    assert!(status.success(), "status {status:?}");
    assert_eq!(got.len(), 1024 * 1024, "lost output: got {} bytes", got.len());
}

#[test]
fn terminal_delivers_256kib_input_to_slow_reader() {
    let path = format!("/tmp/aic-term-in-{}", std::process::id());
    let script = format!("stty raw -echo; dd bs=4096 of={path} 2>/dev/null");
    let mut child = spawn_wrapper(&["/bin/sh", "-c", &script]);
    let mut stdin = child.stdin.take().expect("stdin");
    let mut stdout = child.stdout.take().expect("stdout");
    std::thread::spawn(move || {
        let mut buf = [0u8; 256];
        loop {
            if stdout.read(&mut buf).unwrap_or(0) == 0 {
                break;
            }
            std::thread::sleep(Duration::from_millis(2));
        }
    });
    std::thread::sleep(Duration::from_millis(200));
    let payload = vec![0x5a; 256 * 1024];
    for chunk in payload.chunks(4096) {
        write_input(&mut stdin, chunk);
    }
    let deadline = Instant::now() + Duration::from_secs(15);
    loop {
        if fs::metadata(&path).map(|m| m.len() as usize).unwrap_or(0) >= payload.len() {
            break;
        }
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("slow input reader timed out");
        }
        std::thread::sleep(Duration::from_millis(50));
    }
    drop(stdin);
    let _ = child.wait();
    let got = fs::read(&path).unwrap_or_default();
    let _ = fs::remove_file(&path);
    assert_eq!(got.len(), payload.len(), "lost input: got {} bytes", got.len());
    assert_eq!(got, payload);
}

#[test]
fn terminal_preserves_exit_status_seven() {
    let mut child = spawn_wrapper(&["/bin/sh", "-c", "exit 7"]);
    let stdin = child.stdin.take().expect("stdin");
    std::thread::sleep(Duration::from_millis(200));
    drop(stdin);
    let status = child.wait().expect("wait");
    assert_eq!(status.code(), Some(7), "status {status:?}");
}

#[test]
fn terminal_kills_survivor_forked_during_hangup() {
    let mut child = spawn_wrapper(&[
        "/bin/sh",
        "-c",
        "trap '' HUP; (sleep 0.05; sleep 30) & wait",
    ]);
    let stdin = child.stdin.take().expect("stdin");
    std::thread::sleep(Duration::from_millis(100));
    drop(stdin);
    let deadline = Instant::now() + Duration::from_secs(5);
    loop {
        if child.try_wait().expect("wait").is_some() {
            return;
        }
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("wrapper hung with a surviving descendant");
        }
        std::thread::sleep(Duration::from_millis(50));
    }
}

#[test]
fn terminal_unread_stdout_does_not_busy_loop() {
    let mut child = spawn_wrapper(&[
        "/bin/sh",
        "-c",
        "while true; do printf 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx'; done",
    ]);
    let stdin = child.stdin.take().expect("stdin");
    let _stdout = child.stdout.take().expect("stdout");
    std::thread::sleep(Duration::from_millis(200));
    let pid = child.id();
    let before = cpu_ticks(pid);
    std::thread::sleep(Duration::from_secs(1));
    let after = cpu_ticks(pid);
    drop(stdin);
    let _ = child.kill();
    let _ = child.wait();
    let delta = after.saturating_sub(before);
    assert!(delta < 50, "busy loop: cpu ticks {delta}");
}

#[test]
fn terminal_restores_sigpipe_in_the_shell() {
    let mut child = spawn_wrapper(&["/bin/sh", "-c", "grep SigIgn /proc/self/status"]);
    let _stdin = child.stdin.take().expect("stdin");
    let mut text = String::new();
    child.stdout.take().expect("stdout").read_to_string(&mut text).expect("read");
    let _ = child.wait();
    let mask = text.trim().rsplit('\t').next().unwrap_or_default();
    let mask = u64::from_str_radix(mask, 16).unwrap_or_else(|_| panic!("no mask in {text:?}"));
    assert_eq!(mask & (1 << (libc::SIGPIPE - 1)), 0, "SIGPIPE is ignored: {text:?}");
}

fn cpu_ticks(pid: u32) -> u64 {
    let stat = fs::read_to_string(format!("/proc/{pid}/stat")).expect("stat");
    let end = stat.rfind(')').expect("comm");
    let fields: Vec<&str> = stat[end + 2..].split_whitespace().collect();
    let utime: u64 = fields[11].parse().unwrap();
    let stime: u64 = fields[12].parse().unwrap();
    utime + stime
}

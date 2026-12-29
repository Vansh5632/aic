//! How a session ends: descendants left behind, and input that ends.

use std::io::{Read, Write};
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

fn wrapper(grace_ms: &str, script: &str) -> Child {
    Command::new(env!("CARGO_BIN_EXE_aic-launcher"))
        .args(["terminal", "--grace-ms", grace_ms, "--max-message-bytes", "65536"])
        .args(["--rows", "24", "--cols", "80", "--", "/bin/sh", "-c", script])
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .expect("spawn wrapper")
}

fn wait(child: &mut Child, limit: Duration) -> std::process::ExitStatus {
    let deadline = Instant::now() + limit;
    loop {
        if let Some(status) = child.try_wait().expect("wait") {
            return status;
        }
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("wrapper did not exit within {limit:?}");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
}

/// ADR-0016: descendants left by a finished command get SIGHUP and the grace.
#[test]
fn terminal_leftover_descendant_gets_hangup_before_kill() {
    let path = std::env::temp_dir().join(format!("aic-term-hup-{}", std::process::id()));
    let script = format!(
        "setsid /bin/sh -c 'trap \"echo hup >{}; exit 0\" HUP; while :; do sleep 0.05; done' & sleep 0.3; exit 5",
        path.display()
    );
    let mut child = wrapper("3000", &script);
    let _stdin = child.stdin.take();
    let _stdout = child.stdout.take();
    let status = wait(&mut child, Duration::from_secs(8));
    let seen = std::fs::read_to_string(&path).unwrap_or_default();
    let _ = std::fs::remove_file(&path);
    assert_eq!(status.code(), Some(5));
    assert_eq!(seen.trim(), "hup", "the descendant was killed without a hangup");
}

/// Sends `input`, then the end of input, and keeps the pipe open like `aicd`.
fn run_with_input(argv: &[&str], input: &[u8]) -> (Option<i32>, String) {
    let mut child = Command::new(env!("CARGO_BIN_EXE_aic-launcher"))
        .args(["terminal", "--grace-ms", "200", "--max-message-bytes", "65536"])
        .args(["--rows", "24", "--cols", "80", "--"])
        .args(argv)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .expect("spawn wrapper");
    let mut stdin = child.stdin.take().unwrap();
    let mut stdout = child.stdout.take().unwrap();
    let reader = std::thread::spawn(move || {
        let mut out = Vec::new();
        let _ = stdout.read_to_end(&mut out);
        String::from_utf8_lossy(&out).into_owned()
    });
    if !input.is_empty() {
        stdin.write_all(&[1]).unwrap();
        stdin.write_all(&(input.len() as u32).to_be_bytes()).unwrap();
        stdin.write_all(input).unwrap();
    }
    stdin.write_all(&[3, 0, 0, 0, 0]).unwrap();
    let status = wait(&mut child, Duration::from_secs(8));
    (status.code(), reader.join().unwrap())
}

#[test]
fn terminal_piped_script_runs_to_its_own_exit() {
    for _ in 0..20 {
        let (code, out) = run_with_input(&["/bin/sh"], b"echo ter''minal-ok\nexit 7\n");
        assert_eq!(code, Some(7), "{out:?}");
        assert!(out.contains("terminal-ok"), "{out:?}");
    }
}

#[test]
fn terminal_input_end_reaches_every_reader() {
    // No newline at the end, two readers in turn, and no input at all.
    let (code, out) = run_with_input(&["/bin/sh"], b"exit 7");
    assert_eq!(code, Some(7), "{out:?}");
    let (code, out) = run_with_input(&["/bin/sh", "-c", "cat; cat; echo do''ne"], b"one\n");
    assert_eq!(code, Some(0), "{out:?}");
    assert!(out.contains("done"), "{out:?}");
    let (code, out) = run_with_input(&["/bin/sh"], b"");
    assert_eq!(code, Some(0), "{out:?}");
}

/// Line-editing shells change the terminal mode between commands.
#[test]
fn terminal_input_end_reaches_a_line_editing_shell() {
    for _ in 0..10 {
        let (code, out) =
            run_with_input(&["/bin/bash", "--norc", "-i"], b"sleep 0.1\necho li''ne\n");
        assert_eq!(code, Some(0), "{out:?}");
        assert!(out.contains("line"), "{out:?}");
    }
}

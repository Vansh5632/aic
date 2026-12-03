use std::fs::{self, OpenOptions};
use std::io::{self, Write};
use std::os::unix::fs::OpenOptionsExt;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};

pub struct BoundedLog {
    file: fs::File,
    max: u64,
    written: u64,
    dropped: u64,
}

impl BoundedLog {
    pub fn open(dir: &Path, attempt_id: &str, max: u64) -> io::Result<Self> {
        fs::create_dir_all(dir)?;
        let mut perms = fs::metadata(dir)?.permissions();
        perms.set_mode(0o700);
        fs::set_permissions(dir, perms)?;
        let path: PathBuf = dir.join(format!("{attempt_id}.log"));
        let file = OpenOptions::new()
            .create(true)
            .write(true)
            .truncate(true)
            .mode(0o600)
            .custom_flags(libc::O_CLOEXEC)
            .open(path)?;
        Ok(Self {
            file,
            max,
            written: 0,
            dropped: 0,
        })
    }

    pub fn write_all_bounded(&mut self, data: &[u8]) -> io::Result<()> {
        if data.is_empty() {
            return Ok(());
        }
        let room = self.max.saturating_sub(self.written) as usize;
        if room == 0 {
            self.dropped += data.len() as u64;
            return Ok(());
        }
        let take = room.min(data.len());
        self.file.write_all(&data[..take])?;
        self.written += take as u64;
        if take < data.len() {
            self.dropped += (data.len() - take) as u64;
        }
        Ok(())
    }

    pub fn counts(&self) -> (u64, u64) {
        (self.written, self.dropped)
    }

    pub fn file(&self) -> &fs::File {
        &self.file
    }
}

const READ_ENVELOPE: u64 = 256;

pub struct LogWindow {
    pub data: Vec<u8>,
    pub next_offset: u64,
    pub complete: bool,
    pub truncated: bool,
}

pub fn read_file(
    path: &Path,
    offset: u64,
    max_bytes: u64,
    written: u64,
    dropped: u64,
    terminal: bool,
    pipe_eof: bool,
) -> io::Result<LogWindow> {
    use std::io::{Read, Seek, SeekFrom};
    if max_bytes == 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "max_bytes is empty",
        ));
    }
    let cap = (crate::MAX_FRAME_PAYLOAD as u64).saturating_sub(READ_ENVELOPE);
    let want = max_bytes.min(cap) as usize;
    let mut file = OpenOptions::new().read(true).open(path)?;
    file.seek(SeekFrom::Start(offset))?;
    let mut data = vec![0u8; want];
    let n = file.read(&mut data)?;
    data.truncate(n);
    let next_offset = offset.saturating_add(n as u64);
    Ok(LogWindow {
        data,
        next_offset,
        complete: terminal && pipe_eof && next_offset == written,
        truncated: dropped > 0,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn read_honors_offset_cap_truncation_and_completion() {
        let path = std::env::temp_dir().join(format!("aic-log-{}", std::process::id()));
        std::fs::write(&path, b"abcdefghij").unwrap();
        let mid = read_file(&path, 4, 100, 10, 0, true, true).unwrap();
        assert_eq!(mid.data, b"efghij");
        assert_eq!(mid.next_offset, 10);
        assert!(mid.complete);
        assert!(!mid.truncated);
        let capped = read_file(&path, 0, 3, 10, 2, true, true).unwrap();
        assert_eq!(capped.data, b"abc");
        assert!(!capped.complete);
        assert!(capped.truncated);
        let bounded = read_file(
            &path,
            0,
            crate::MAX_FRAME_PAYLOAD as u64,
            10,
            0,
            false,
            false,
        )
        .unwrap();
        assert!(bounded.data.len() <= crate::MAX_FRAME_PAYLOAD - 256);
        assert!(!bounded.complete);
        let _ = std::fs::remove_file(path);
    }
}

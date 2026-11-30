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

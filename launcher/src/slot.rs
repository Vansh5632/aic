use crate::proto::{AttemptObservation, AttemptPhase, ErrorCode, Launch};

#[derive(Debug)]
pub struct Slot {
    pub active: Option<AttemptObservation>,
    pub last_terminal: Option<AttemptObservation>,
    pub admission_open: bool,
}

pub enum LaunchDecision {
    Spawn,
    Duplicate(AttemptObservation),
}

impl Slot {
    pub fn new() -> Self {
        Self {
            active: None,
            last_terminal: None,
            admission_open: true,
        }
    }

    pub fn decide_launch(&self, launch: &Launch) -> Result<LaunchDecision, (i32, String)> {
        validate_launch(launch)?;
        if let Some(existing) = self.remember(&launch.attempt_id) {
            return Ok(LaunchDecision::Duplicate(existing.clone()));
        }
        if !self.admission_open {
            return Err((
                ErrorCode::AdmissionClosed as i32,
                "admission is closed".into(),
            ));
        }
        if self.active.is_some() {
            return Err((
                ErrorCode::SlotBusy as i32,
                "one managed job is already running".into(),
            ));
        }
        Ok(LaunchDecision::Spawn)
    }

    pub fn inspect(&self, attempt_id: &str) -> Result<Option<AttemptObservation>, (i32, String)> {
        if attempt_id.is_empty() {
            if let Some(active) = &self.active {
                return Ok(Some(active.clone()));
            }
            return Ok(self.last_terminal.clone());
        }
        match self.remember(attempt_id) {
            Some(obs) => Ok(Some(obs.clone())),
            None => Err((
                ErrorCode::UnknownAttempt as i32,
                "attempt is not known to this launcher".into(),
            )),
        }
    }

    pub fn remember(&self, attempt_id: &str) -> Option<&AttemptObservation> {
        if self
            .active
            .as_ref()
            .is_some_and(|obs| obs.attempt_id == attempt_id)
        {
            return self.active.as_ref();
        }
        if self
            .last_terminal
            .as_ref()
            .is_some_and(|obs| obs.attempt_id == attempt_id)
        {
            return self.last_terminal.as_ref();
        }
        None
    }
}

impl Default for Slot {
    fn default() -> Self {
        Self::new()
    }
}

pub fn validate_launch(launch: &Launch) -> Result<(), (i32, String)> {
    if !valid_id(&launch.environment_id) || !valid_id(&launch.job_id) {
        return invalid("environment_id and job_id must be 1 to 128 bytes");
    }
    if !valid_attempt_id(&launch.attempt_id) {
        return invalid("attempt_id must be one path segment");
    }
    if launch.argv.is_empty() || launch.argv.iter().any(|arg| arg.is_empty()) {
        return invalid("argv must be non-empty");
    }
    for env in &launch.env {
        if env.key.is_empty() || env.key.contains('=') || env.key.contains('\0') {
            return invalid("environment key is invalid");
        }
    }
    if launch.log_max_bytes == 0 {
        return invalid("log_max_bytes must be greater than 0");
    }
    Ok(())
}

fn valid_id(value: &str) -> bool {
    (1..=128).contains(&value.len())
}

fn valid_attempt_id(value: &str) -> bool {
    (1..=128).contains(&value.len())
        && value
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-'))
}

fn invalid(message: &str) -> Result<(), (i32, String)> {
    Err((ErrorCode::InvalidRequest as i32, message.into()))
}

pub fn phase_is_terminal(phase: i32) -> bool {
    phase == AttemptPhase::StartFailed as i32 || phase == AttemptPhase::Exited as i32
}

#[cfg(test)]
mod tests {
    use super::*;

    fn launch(attempt: &str) -> Launch {
        Launch {
            environment_id: "env".into(),
            runtime_generation: 1,
            job_id: "job".into(),
            attempt_id: attempt.into(),
            argv: vec!["/bin/sleep".into(), "1".into()],
            env: Vec::new(),
            working_directory: String::new(),
            uid: 0,
            gid: 0,
            log_max_bytes: 1024,
        }
    }

    fn running(attempt: &str) -> AttemptObservation {
        AttemptObservation {
            attempt_id: attempt.into(),
            environment_id: "env".into(),
            runtime_generation: 1,
            job_id: "job".into(),
            phase: AttemptPhase::Running as i32,
            group_empty: false,
            escaped_pids: Vec::new(),
            log_bytes_written: 0,
            log_bytes_dropped: 0,
            events_dropped: 0,
            start_error: String::new(),
            exit: None,
        }
    }

    #[test]
    fn fr25_same_attempt_does_not_spawn_again() {
        let mut slot = Slot::new();
        assert!(matches!(
            slot.decide_launch(&launch("a1")),
            Ok(LaunchDecision::Spawn)
        ));
        slot.active = Some(running("a1"));
        match slot.decide_launch(&launch("a1")) {
            Ok(LaunchDecision::Duplicate(obs)) => assert_eq!(obs.attempt_id, "a1"),
            Ok(LaunchDecision::Spawn) => panic!("expected duplicate"),
            Err(_) => panic!("expected duplicate"),
        }
    }

    #[test]
    fn fr13_second_attempt_is_busy() {
        let mut slot = Slot::new();
        slot.active = Some(running("a1"));
        match slot.decide_launch(&launch("a2")) {
            Err((code, _)) => assert_eq!(code, ErrorCode::SlotBusy as i32),
            Ok(_) => panic!("expected slot busy"),
        }
    }

    #[test]
    fn closed_admission_rejects_a_new_attempt() {
        let mut slot = Slot::new();
        slot.admission_open = false;
        match slot.decide_launch(&launch("a1")) {
            Err((code, _)) => assert_eq!(code, ErrorCode::AdmissionClosed as i32),
            Ok(_) => panic!("expected admission closed"),
        }
    }
}

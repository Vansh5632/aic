use crate::proto::ErrorCode;
use crate::PROTOCOL_VERSION;

#[derive(Debug, Default)]
pub struct Session {
    pub epoch: u64,
}

#[derive(Debug)]
pub enum HelloOutcome {
    Ok { previous: u64, current: u64 },
    Reject { code: i32, message: String },
}

pub fn apply_hello(session: &mut Session, version: u32, epoch: u64) -> HelloOutcome {
    if version != PROTOCOL_VERSION {
        return HelloOutcome::Reject {
            code: ErrorCode::UnsupportedVersion as i32,
            message: "protocol version is not supported".into(),
        };
    }
    if epoch == 0 {
        return HelloOutcome::Reject {
            code: ErrorCode::InvalidRequest as i32,
            message: "session epoch is missing".into(),
        };
    }
    if session.epoch != 0 && epoch < session.epoch {
        return HelloOutcome::Reject {
            code: ErrorCode::StaleSession as i32,
            message: "session epoch is stale".into(),
        };
    }
    let previous = session.epoch;
    session.epoch = epoch;
    HelloOutcome::Ok {
        previous,
        current: epoch,
    }
}

pub fn check_command(session: &Session, epoch: u64) -> Result<(), (i32, String)> {
    if session.epoch == 0 || epoch != session.epoch {
        Err((
            ErrorCode::StaleSession as i32,
            "session epoch is not the installed epoch".into(),
        ))
    } else {
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fr22_lower_epoch_does_not_replace_the_session() {
        let mut session = Session::default();
        assert!(matches!(
            apply_hello(&mut session, PROTOCOL_VERSION, 2),
            HelloOutcome::Ok { current: 2, .. }
        ));
        assert!(matches!(
            apply_hello(&mut session, PROTOCOL_VERSION, 1),
            HelloOutcome::Reject { code, .. } if code == ErrorCode::StaleSession as i32
        ));
        assert_eq!(session.epoch, 2);
        assert!(check_command(&session, 1).is_err());
        assert!(check_command(&session, 2).is_ok());
    }

    #[test]
    fn command_before_hello_is_stale() {
        let session = Session::default();
        assert!(check_command(&session, 1).is_err());
    }

    #[test]
    fn higher_epoch_on_hello_supersedes() {
        let mut session = Session { epoch: 3 };
        match apply_hello(&mut session, PROTOCOL_VERSION, 4) {
            HelloOutcome::Ok { previous, current } => {
                assert_eq!(previous, 3);
                assert_eq!(current, 4);
            }
            HelloOutcome::Reject { .. } => panic!("expected supersede"),
        }
    }
}

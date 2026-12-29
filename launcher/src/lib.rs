pub const PROTOCOL_VERSION: u32 = 1;
pub const MAGIC: &[u8; 4] = b"AIC1";
pub const MAX_FRAME_PAYLOAD: usize = 1_048_576;
pub const EVENT_QUEUE_CAPACITY: usize = 32;

pub mod proto {
    include!(concat!(env!("OUT_DIR"), "/launcher.v1.rs"));
}

mod cancel;
mod frame;
mod instance_id;
mod log;
mod notes;
mod reap;
mod runtime;
mod session;
mod slot;
mod spawn;
mod terminal;

pub use instance_id::InstanceId;

pub use runtime::run;
pub use terminal::run_terminal;

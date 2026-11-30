use prost::Message;

use crate::proto::{ClientFrame, LauncherFrame};
use crate::{MAGIC, MAX_FRAME_PAYLOAD};

#[derive(Debug, PartialEq, Eq)]
pub enum FrameItem {
    Payload(Vec<u8>),
    Bad,
}

#[derive(Debug, Default)]
pub struct FrameDecoder {
    buf: Vec<u8>,
    announced_skip: bool,
}

impl FrameDecoder {
    pub fn push(&mut self, data: &[u8]) -> Vec<FrameItem> {
        self.buf.extend_from_slice(data);
        let mut out = Vec::new();
        loop {
            let Some(at) = find_magic(&self.buf) else {
                if self.buf.len() > 3 {
                    self.announce_skip(&mut out);
                    let keep = self.buf.len() - 3;
                    self.buf.drain(..keep);
                }
                break;
            };
            if at > 0 {
                self.announce_skip(&mut out);
                self.buf.drain(..at);
            }
            if self.buf.len() < 8 {
                break;
            }
            let len = u32::from_be_bytes(self.buf[4..8].try_into().expect("4 bytes")) as usize;
            if len > MAX_FRAME_PAYLOAD {
                self.announce_skip(&mut out);
                self.buf.drain(..4);
                continue;
            }
            if self.buf.len() < 8 + len {
                break;
            }
            let payload = self.buf[8..8 + len].to_vec();
            self.buf.drain(..8 + len);
            self.announced_skip = false;
            out.push(FrameItem::Payload(payload));
        }
        out
    }

    fn announce_skip(&mut self, out: &mut Vec<FrameItem>) {
        if !self.announced_skip {
            out.push(FrameItem::Bad);
            self.announced_skip = true;
        }
    }
}

pub fn encode_payload(payload: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(8 + payload.len());
    out.extend_from_slice(MAGIC);
    out.extend_from_slice(&(payload.len() as u32).to_be_bytes());
    out.extend_from_slice(payload);
    out
}

pub fn encode_client(frame: &ClientFrame) -> Vec<u8> {
    encode_payload(&frame.encode_to_vec())
}

pub fn encode_launcher(frame: &LauncherFrame) -> Vec<u8> {
    encode_payload(&frame.encode_to_vec())
}

pub fn decode_client(payload: &[u8]) -> Result<ClientFrame, ()> {
    ClientFrame::decode(payload).map_err(|_| ())
}

pub fn decode_launcher(payload: &[u8]) -> Result<LauncherFrame, ()> {
    LauncherFrame::decode(payload).map_err(|_| ())
}

fn find_magic(buf: &[u8]) -> Option<usize> {
    buf.windows(MAGIC.len()).position(|w| w == MAGIC)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::proto::client_frame::Body;
    use crate::proto::Hello;
    use crate::PROTOCOL_VERSION;

    fn hello_frame() -> ClientFrame {
        ClientFrame {
            session_epoch: 7,
            request_id: "req-1".into(),
            body: Some(Body::Hello(Hello {
                protocol_version: PROTOCOL_VERSION,
            })),
        }
    }

    #[test]
    fn round_trip() {
        let encoded = encode_client(&hello_frame());
        let mut decoder = FrameDecoder::default();
        let items = decoder.push(&encoded);
        assert_eq!(items.len(), 1);
        match &items[0] {
            FrameItem::Payload(payload) => {
                let decoded = decode_client(payload).expect("decode");
                assert_eq!(decoded, hello_frame());
            }
            FrameItem::Bad => panic!("expected payload"),
        }
    }

    #[test]
    fn resync_skips_garbage_once() {
        let encoded = encode_client(&hello_frame());
        let mut bytes = b"garbage".to_vec();
        bytes.extend_from_slice(&encoded);
        let mut decoder = FrameDecoder::default();
        let items = decoder.push(&bytes);
        assert!(matches!(items[0], FrameItem::Bad));
        assert!(matches!(items.last(), Some(FrameItem::Payload(_))));
    }

    #[test]
    fn launcher_frame_round_trip() {
        let frame = crate::proto::LauncherFrame {
            launcher_instance_id: "abc".into(),
            session_epoch: 1,
            request_id: "req-1".into(),
            body: Some(crate::proto::launcher_frame::Body::Error(
                crate::proto::Error {
                    code: crate::proto::ErrorCode::BadFrame as i32,
                    message: "frame is corrupt".into(),
                },
            )),
        };
        let encoded = encode_launcher(&frame);
        let mut decoder = FrameDecoder::default();
        let items = decoder.push(&encoded);
        match &items[0] {
            FrameItem::Payload(payload) => assert_eq!(decode_launcher(payload).unwrap(), frame),
            FrameItem::Bad => panic!("expected payload"),
        }
    }
    #[test]
    fn rejects_oversize_length_without_reading_it() {
        let mut bytes = Vec::new();
        bytes.extend_from_slice(MAGIC);
        bytes.extend_from_slice(&u32::MAX.to_be_bytes());
        bytes.extend_from_slice(&encode_client(&hello_frame()));
        let mut decoder = FrameDecoder::default();
        let items = decoder.push(&bytes);
        assert!(items.iter().any(|item| matches!(item, FrameItem::Bad)));
        assert!(items
            .iter()
            .any(|item| matches!(item, FrameItem::Payload(_))));
    }

    #[test]
    fn golden_hello_matches_go() {
        let bytes = std::fs::read(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/tests/golden/hello.bin"
        ))
        .expect("golden hello frame");
        let mut decoder = FrameDecoder::default();
        let items = decoder.push(&bytes);
        match &items[0] {
            FrameItem::Payload(payload) => {
                assert_eq!(decode_client(payload).expect("decode"), hello_frame())
            }
            FrameItem::Bad => panic!("golden frame did not decode"),
        }
    }
}

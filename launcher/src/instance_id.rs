use std::fmt;
use std::str::FromStr;

/// Launcher instance identity. Sixteen random bytes, written as 32 lowercase hex characters.
#[derive(Clone, Copy, PartialEq, Eq, Hash)]
pub struct InstanceId([u8; 16]);

impl InstanceId {
    pub fn new(bytes: [u8; 16]) -> Self {
        Self(bytes)
    }

    pub fn as_bytes(&self) -> &[u8; 16] {
        &self.0
    }
}

impl fmt::Display for InstanceId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        for byte in self.0 {
            write!(f, "{byte:02x}")?;
        }
        Ok(())
    }
}

impl FromStr for InstanceId {
    type Err = ();

    fn from_str(value: &str) -> Result<Self, ()> {
        let value = value.trim();
        if value.len() != 32 || !value.bytes().all(is_lower_hex) {
            return Err(());
        }
        let mut bytes = [0u8; 16];
        for (i, slot) in bytes.iter_mut().enumerate() {
            *slot = u8::from_str_radix(&value[i * 2..i * 2 + 2], 16).map_err(|_| ())?;
        }
        Ok(Self(bytes))
    }
}

fn is_lower_hex(byte: u8) -> bool {
    byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample() -> [u8; 16] {
        [
            0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd,
            0xee, 0xff,
        ]
    }

    #[test]
    fn golden_hex_matches_go() {
        let text = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/tests/golden/instance_id.txt"
        ))
        .expect("golden instance id");
        let parsed: InstanceId = text.parse().expect("parse golden");
        assert_eq!(parsed.as_bytes(), &sample());
        assert_eq!(parsed.to_string(), text.trim());
        assert_eq!(InstanceId::new(sample()).to_string(), parsed.to_string());
    }

    #[test]
    fn rejects_uppercase_and_wrong_length() {
        assert!(InstanceId::from_str("00112233445566778899AABBCCDDEEFF").is_err());
        assert!(InstanceId::from_str("00112233445566778899aabbccddeef").is_err());
        assert!(InstanceId::from_str("00112233445566778899aabbccddeeffgg").is_err());
        assert!(InstanceId::from_str("").is_err());
    }
}

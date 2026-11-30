use std::collections::VecDeque;

use crate::proto::AttemptObservation;

/// Outbound status notes. At most `capacity` encoded frames are retained.
/// A frame that does not fit is discarded and counted. Replies are not stored here.
pub struct NoteLine {
    capacity: usize,
    queued: VecDeque<Vec<u8>>,
    partial: VecDeque<u8>,
    dropped: u64,
}

impl NoteLine {
    pub fn new(capacity: usize) -> Self {
        Self {
            capacity,
            queued: VecDeque::new(),
            partial: VecDeque::new(),
            dropped: 0,
        }
    }

    pub fn dropped(&self) -> u64 {
        self.dropped
    }

    pub fn len(&self) -> usize {
        self.queued.len() + usize::from(!self.partial.is_empty())
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    /// Records how many notes have already been discarded on the observation
    /// that is about to be queued. A later discard does not rewrite this frame.
    pub fn stamp(&self, obs: &mut AttemptObservation) {
        obs.events_dropped = self.dropped;
    }

    /// Keeps the frame when there is room. Returns false when it was discarded.
    pub fn push(&mut self, frame: Vec<u8>) -> bool {
        if self.len() >= self.capacity {
            self.dropped = self.dropped.saturating_add(1);
            return false;
        }
        self.queued.push_back(frame);
        true
    }

    pub fn clear(&mut self) {
        self.queued.clear();
        self.partial.clear();
    }

    pub fn next_bytes(&mut self) -> Vec<u8> {
        if self.partial.is_empty() {
            if let Some(frame) = self.queued.pop_front() {
                self.partial.extend(frame);
            }
        }
        self.partial.as_slices().0.to_vec()
    }

    pub fn consume(&mut self, n: usize) {
        let n = n.min(self.partial.len());
        self.partial.drain(..n);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn thirty_third_note_is_dropped_and_counted() {
        let mut line = NoteLine::new(32);
        for i in 0..32 {
            assert!(line.push(vec![i as u8]), "note {i} should fit");
        }
        assert_eq!(line.len(), 32);
        for _ in 0..68 {
            assert!(!line.push(vec![9]));
        }
        assert_eq!(line.len(), 32);
        assert_eq!(line.dropped(), 68);

        let mut obs = AttemptObservation::default();
        line.stamp(&mut obs);
        assert_eq!(obs.events_dropped, 68);

        let n = line.next_bytes().len();
        assert!(n > 0);
        line.consume(n);
        assert_eq!(line.len(), 31);
        assert!(line.push(vec![7]));
        assert_eq!(line.len(), 32);
        assert_eq!(line.dropped(), 68);
    }

    #[test]
    fn partial_write_keeps_the_slot_until_the_frame_is_sent() {
        let mut line = NoteLine::new(1);
        assert!(line.push(vec![1, 2, 3, 4]));
        assert!(!line.push(vec![9]));
        assert_eq!(line.dropped(), 1);
        let first = line.next_bytes();
        assert_eq!(first, vec![1, 2, 3, 4]);
        line.consume(2);
        assert_eq!(line.len(), 1);
        assert_eq!(line.next_bytes(), vec![3, 4]);
        line.consume(2);
        assert!(line.is_empty());
    }
}

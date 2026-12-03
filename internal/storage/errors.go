package storage

import "errors"

// ErrRejected is an authorization or validation refusal.
var ErrRejected = errors.New("rejected")

// ErrNotFound is a missing record.
var ErrNotFound = errors.New("not found")

// ErrDefinitive is a failure that happened before publication or purge.
var ErrDefinitive = errors.New("definitive failure")

// ErrIdentity is a marker or inode that does not match the recorded resource.
var ErrIdentity = errors.New("identity mismatch")

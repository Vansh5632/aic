//go:build linux

package gateway

import (
	"context"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/credentials"
)

// Peer is the authenticated Unix-socket caller.
type Peer struct {
	UID uint32
	GID uint32
	PID int32
}

type peerKey struct{}

// PeerCreds authenticates a Unix-socket caller with SO_PEERCRED.
type PeerCreds struct {
	UID uint32
}

func (c PeerCreds) ClientHandshake(_ context.Context, _ string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return conn, peerAuth{}, nil
}

func (c PeerCreds) ServerHandshake(conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	peer, err := readPeer(conn)
	if err != nil {
		return nil, nil, err
	}
	if peer.UID == 0 || peer.UID != c.UID {
		return nil, nil, fmt.Errorf("gateway peer uid %d is not the configured gateway user", peer.UID)
	}
	return conn, peerAuth{peer: peer}, nil
}

func (c PeerCreds) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "peercred"}
}

func (c PeerCreds) Clone() credentials.TransportCredentials { return c }

func (c PeerCreds) OverrideServerName(string) error { return nil }

type peerAuth struct {
	peer Peer
}

func (a peerAuth) AuthType() string { return "peercred" }

func readPeer(conn net.Conn) (Peer, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return Peer{}, fmt.Errorf("gateway connection is not a Unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return Peer{}, err
	}
	if credErr != nil {
		return Peer{}, credErr
	}
	return Peer{UID: cred.Uid, GID: cred.Gid, PID: cred.Pid}, nil
}

// PeerFromAuth returns the peer recorded by PeerCreds.
func PeerFromAuth(info credentials.AuthInfo) (Peer, bool) {
	auth, ok := info.(peerAuth)
	if !ok {
		return Peer{}, false
	}
	return auth.peer, true
}

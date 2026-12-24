package main

import (
	"fmt"
	"net"
)

type retained struct {
	reservationID string
	exposureID    string
	port          int
	ln            net.Listener
}

func bindLoopback(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.IP == nil || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.Port != port {
		_ = ln.Close()
		return nil, fmt.Errorf("listener is not IPv4 loopback")
	}
	return ln, nil
}

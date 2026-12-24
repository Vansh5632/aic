package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"
)

func TestFR81BindLoopbackOnly(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	got, err := bindLoopback(port)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	addr := got.Addr().(*net.TCPAddr)
	if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("bound %s", addr)
	}
}

func TestFR82ForwardHalfClose(t *testing.T) {
	upstream, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := upstream.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 4)
		_, _ = io.ReadFull(conn, buf)
		_, _ = conn.Write([]byte("pong"))
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	clientLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer clientLn.Close()
	go func() {
		conn, err := clientLn.Accept()
		if err != nil {
			return
		}
		item := &route{accepting: true, conns: map[net.Conn]struct{}{}, leaseUntil: time.Now().Add(time.Second)}
		forward(context.Background(), conn, upstream.Addr().String(), time.Second, time.Second, 64, item)
	}()
	cli, err := net.Dial("tcp4", clientLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if _, err := cli.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if cw, ok := cli.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(cli, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "pong" {
		t.Fatalf("got %q", buf)
	}
	<-done
}

func TestIdleForwardStaysUpWhileBytesMove(t *testing.T) {
	upstream, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	go func() {
		conn, err := upstream.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 8)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				_, _ = conn.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	clientLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer clientLn.Close()
	go func() {
		conn, err := clientLn.Accept()
		if err != nil {
			return
		}
		item := &route{accepting: true, conns: map[net.Conn]struct{}{}, leaseUntil: time.Now().Add(time.Second)}
		forward(context.Background(), conn, upstream.Addr().String(), time.Second, 80*time.Millisecond, 64, item)
	}()
	cli, err := net.Dial("tcp4", clientLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := cli.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		_ = cli.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 4)
		if _, err := io.ReadFull(cli, buf); err != nil {
			t.Fatalf("idle refresh failed: %v", err)
		}
		time.Sleep(40 * time.Millisecond)
	}
}

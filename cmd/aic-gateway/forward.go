package main

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

type route struct {
	id         string
	exposureID string
	port       int
	upstream   string
	leaseUntil time.Time
	accepting  bool
	conns      map[net.Conn]struct{}
	dials      int
	mu         sync.Mutex
}

func (r *route) snapshot() (int, int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns), r.dials, r.accepting
}

func forward(ctx context.Context, client net.Conn, upstream string, connectTimeout, idleTimeout time.Duration, bufferBytes int, track *route) {
	defer client.Close()
	dialer := net.Dialer{Timeout: connectTimeout}
	track.mu.Lock()
	track.dials++
	track.mu.Unlock()
	server, err := dialer.DialContext(ctx, "tcp4", upstream)
	track.mu.Lock()
	track.dials--
	if err != nil || !track.accepting {
		track.mu.Unlock()
		if server != nil {
			_ = server.Close()
		}
		return
	}
	track.conns[client] = struct{}{}
	track.conns[server] = struct{}{}
	track.mu.Unlock()
	defer func() {
		track.mu.Lock()
		delete(track.conns, client)
		delete(track.conns, server)
		track.mu.Unlock()
		_ = server.Close()
	}()
	_ = client.SetDeadline(time.Now().Add(idleTimeout))
	_ = server.SetDeadline(time.Now().Add(idleTimeout))
	var wg sync.WaitGroup
	wg.Add(2)
	go copyHalf(client, server, bufferBytes, &wg)
	go copyHalf(server, client, bufferBytes, &wg)
	wg.Wait()
}

func copyHalf(dst, src net.Conn, bufferBytes int, wg *sync.WaitGroup) {
	defer wg.Done()
	buf := make([]byte, bufferBytes)
	_, _ = io.CopyBuffer(dst, src, buf)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

func closeRoute(r *route) {
	r.mu.Lock()
	r.accepting = false
	conns := make([]net.Conn, 0, len(r.conns))
	for conn := range r.conns {
		conns = append(conns, conn)
	}
	r.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

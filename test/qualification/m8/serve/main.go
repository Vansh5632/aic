// Command serve is the lab fixture that listens inside a workload.
// It is copied into the container. It is not a platform binary.
package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	addr := ":3000"
	if len(os.Args) > 1 {
		addr = os.Args[1]
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		panic(err)
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go handle(conn)
	}
}

func handle(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	peek, _ := reader.Peek(4)
	if len(peek) >= 4 && string(peek) == "HOLD" {
		time.Sleep(30 * time.Second)
		return
	}
	if len(peek) >= 4 && peek[0] == 0 {
		handlePostgres(conn, reader)
		return
	}
	req, err := http.ReadRequest(reader)
	if err != nil {
		_, _ = io.Copy(conn, reader)
		return
	}
	if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(conn, reader)
		return
	}
	host, _ := os.Hostname()
	body := host + "\n"
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

func handlePostgres(conn net.Conn, reader *bufio.Reader) {
	var hdr [4]byte
	if _, err := io.ReadFull(reader, hdr[:]); err != nil {
		return
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n < 4 || n > 1024 {
		return
	}
	rest := make([]byte, n-4)
	if _, err := io.ReadFull(reader, rest); err != nil {
		return
	}
	// AuthenticationOk, then ReadyForQuery. Enough to show the bytes crossed.
	_, _ = conn.Write([]byte{'R', 0, 0, 0, 8, 0, 0, 0, 0, 'Z', 0, 0, 0, 5, 'I'})
}

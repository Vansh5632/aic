// Command aic-gateway binds local-only exposure listeners and forwards TCP.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	socket := flag.String("control-socket", "", "Unix socket of the gateway control service")
	connectTimeout := flag.Duration("connect-timeout", 0, "Upstream dial timeout")
	idleTimeout := flag.Duration("idle-timeout", 0, "Idle timeout for one forwarded connection")
	bufferBytes := flag.Int("buffer-bytes", 0, "Copy buffer size")
	flag.Parse()
	if os.Geteuid() == 0 {
		log.Fatal("aic-gateway must not run as root")
	}
	if *socket == "" || *connectTimeout <= 0 || *idleTimeout <= 0 || *bufferBytes <= 0 {
		log.Fatal("control-socket, connect-timeout, idle-timeout, and buffer-bytes are required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	for {
		if err := runSession(ctx, *socket, *connectTimeout, *idleTimeout, *bufferBytes); err != nil && ctx.Err() == nil {
			log.Printf("gateway session: %v", err)
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func runSession(ctx context.Context, socket string, connectTimeout, idleTimeout time.Duration, bufferBytes int) error {
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial aicd: %w", err)
	}
	defer conn.Close()
	return holdSession(ctx, conn, connectTimeout, idleTimeout, bufferBytes)
}

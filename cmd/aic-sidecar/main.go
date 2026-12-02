// Command aic-sidecar dials aicd and holds the supervisor session for one runtime generation.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os/signal"
	"syscall"
	"time"

	supervisorv1 "github.com/vansh5632/aic/gen/go/supervisor/v1"
	"github.com/vansh5632/aic/internal/supervisor"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func main() {
	endpoint := flag.String("endpoint", "", "Broker control address")
	certs := flag.String("certs", "", "Certificate directory")
	environmentID := flag.String("environment-id", "", "Environment id")
	runtimeID := flag.String("runtime-id", "", "Runtime instance id")
	generation := flag.Int64("generation", 0, "Runtime generation")
	redial := flag.Duration("redial", 0, "Delay before a dropped session is dialed again")
	flag.Parse()
	if *endpoint == "" || *certs == "" || *environmentID == "" || *runtimeID == "" || *generation < 1 || *redial <= 0 {
		log.Fatal("endpoint, certs, environment-id, runtime-id, generation, and redial are required")
	}
	instanceID, err := newInstanceID()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	for {
		if ctx.Err() != nil {
			return
		}
		err := hold(ctx, *endpoint, *certs, *environmentID, *runtimeID, instanceID, *generation)
		if ctx.Err() != nil {
			return
		}
		log.Printf("supervisor stream ended: %v", err)
		timer := time.NewTimer(*redial)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func hold(ctx context.Context, endpoint, certDir, environmentID, runtimeID, instanceID string, generation int64) error {
	tlsConfig, err := supervisor.LoadClientTLS(certDir)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return err
	}
	tlsConfig.ServerName = host
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		return err
	}
	defer conn.Close()
	stream, err := supervisorv1.NewSupervisorClient(conn).Connect(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&supervisorv1.SidecarMessage{Body: &supervisorv1.SidecarMessage_Register{Register: &supervisorv1.Register{
		EnvironmentId: environmentID, RuntimeInstanceId: runtimeID, RuntimeGeneration: generation,
		SupervisorInstanceId: instanceID, ProtocolVersion: supervisor.ProtocolVersion,
	}}}); err != nil {
		return err
	}
	registered := false
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if msg.GetSuperseded() != nil {
			return errors.New("superseded")
		}
		if !registered {
			if msg.GetRegisterReply() == nil {
				return fmt.Errorf("registration rejected: %s", msg.GetError().GetCode())
			}
			registered = true
			continue
		}
		if msg.GetError() != nil {
			return fmt.Errorf("supervisor session: %s", msg.GetError().GetCode())
		}
	}
}

func newInstanceID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// Command claim dials the broker and prints the registration result.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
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
	overlap := flag.Bool("overlap", false, "Hold two sessions and reject the older epoch")
	probeCA := flag.String("tls-probe-ca", "", "Trust this CA, present the client certificate, and print the server's TLS verdict")
	flag.Parse()
	if *probeCA != "" {
		verdict, err := tlsVerdict(*endpoint, *certs, *probeCA)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(verdict)
		return
	}
	if *endpoint == "" || *certs == "" || *environmentID == "" || *runtimeID == "" || *generation < 1 {
		fmt.Fprintln(os.Stderr, "endpoint, certs, environment-id, runtime-id, and generation are required")
		os.Exit(2)
	}
	var (
		code string
		err  error
	)
	if *overlap {
		code, err = overlapSessions(*endpoint, *certs, *environmentID, *runtimeID, *generation)
	} else {
		code, err = register(*endpoint, *certs, *environmentID, *runtimeID, *generation)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(code)
}

func register(endpoint, certDir, environmentID, runtimeID string, generation int64) (string, error) {
	conn, err := dial(endpoint, certDir)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := supervisorv1.NewSupervisorClient(conn).Connect(ctx)
	if err != nil {
		return "", err
	}
	if err := sendRegister(stream, environmentID, runtimeID, generation, "claim"); err != nil {
		return "", err
	}
	msg, err := stream.Recv()
	if err != nil {
		return "", err
	}
	if msg.GetRegisterReply() != nil {
		return "accepted", nil
	}
	return msg.GetError().GetCode().String(), nil
}

// tlsVerdict reports whether the server accepted the client certificate. The
// client trusts caFile, so a rejection cannot come from the client side. With
// TLS 1.3 the client handshake finishes before the server judges the client
// certificate, so the verdict is the first read. It never registers a session.
func tlsVerdict(endpoint, certDir, caFile string) (string, error) {
	cfg, err := supervisor.LoadClientTLS(certDir)
	if err != nil {
		return "", err
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return "", err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return "", fmt.Errorf("no certificate in %s", caFile)
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return "", err
	}
	// GetClientCertificate sends the certificate even when its issuer is not
	// in the server's list. Certificates alone would silently send none.
	leaf := cfg.Certificates[0]
	cfg.Certificates = nil
	sent := false
	cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		sent = true
		return &leaf, nil
	}
	cfg.RootCAs = pool
	cfg.ServerName = host
	cfg.NextProtos = []string{"h2"}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", endpoint, cfg)
	if err == nil {
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return "", err
		}
		_, err = conn.Read(make([]byte, 1))
	}
	if !sent {
		return "", fmt.Errorf("the server did not ask for a client certificate: %v", err)
	}
	if err == nil {
		return "accepted", nil
	}
	// A remote alert is the server's decision. Any other error is not evidence.
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "remote error" {
		return "rejected: " + op.Err.Error(), nil
	}
	return "", err
}

func overlapSessions(endpoint, certDir, environmentID, runtimeID string, generation int64) (string, error) {
	conn, err := dial(endpoint, certDir)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := supervisorv1.NewSupervisorClient(conn)
	older, err := client.Connect(ctx)
	if err != nil {
		return "", err
	}
	if err := sendRegister(older, environmentID, runtimeID, generation, "claim-older"); err != nil {
		return "", err
	}
	olderMsg, err := older.Recv()
	if err != nil {
		return "", err
	}
	olderReply := olderMsg.GetRegisterReply()
	if olderReply == nil {
		return "", fmt.Errorf("older registration: %s", olderMsg.GetError().GetCode())
	}
	newer, err := client.Connect(ctx)
	if err != nil {
		return "", err
	}
	if err := sendRegister(newer, environmentID, runtimeID, generation, "claim-newer"); err != nil {
		return "", err
	}
	newerMsg, err := newer.Recv()
	if err != nil {
		return "", err
	}
	newerReply := newerMsg.GetRegisterReply()
	if newerReply == nil {
		return "", fmt.Errorf("newer registration: %s", newerMsg.GetError().GetCode())
	}
	if newerReply.GetEpoch() <= olderReply.GetEpoch() {
		return "", fmt.Errorf("epoch %d did not increase past %d", newerReply.GetEpoch(), olderReply.GetEpoch())
	}
	superseded, err := older.Recv()
	if err != nil {
		return "", err
	}
	if superseded.GetSuperseded() == nil {
		return "", fmt.Errorf("older stream got %s", superseded.GetError().GetCode())
	}
	if err := older.Send(&supervisorv1.SidecarMessage{Body: &supervisorv1.SidecarMessage_Report{Report: &supervisorv1.Report{Epoch: olderReply.GetEpoch()}}}); err != nil {
		return "", err
	}
	stale, err := older.Recv()
	if err != nil {
		return "", err
	}
	if stale.GetError().GetCode() != supervisorv1.ErrorCode_ERROR_CODE_STALE_SESSION {
		return "", fmt.Errorf("older report got %s", stale.GetError().GetCode())
	}
	return "SUPERSEDED ERROR_CODE_STALE_SESSION", nil
}

func dial(endpoint, certDir string) (*grpc.ClientConn, error) {
	tlsConfig, err := supervisor.LoadClientTLS(certDir)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return nil, err
	}
	tlsConfig.ServerName = host
	return grpc.NewClient(endpoint, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
}

func sendRegister(stream supervisorv1.Supervisor_ConnectClient, environmentID, runtimeID string, generation int64, instanceID string) error {
	return stream.Send(&supervisorv1.SidecarMessage{Body: &supervisorv1.SidecarMessage_Register{Register: &supervisorv1.Register{
		EnvironmentId: environmentID, RuntimeInstanceId: runtimeID, RuntimeGeneration: generation,
		SupervisorInstanceId: instanceID, ProtocolVersion: supervisor.ProtocolVersion,
	}}})
}

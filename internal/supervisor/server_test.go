package supervisor

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	supervisorv1 "github.com/vansh5632/aic/gen/go/supervisor/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func TestFR21RegisterRejectsWrongGeneration(t *testing.T) {
	ca, lis, stop := startServer(t, &recordingRegistrar{})
	defer stop()
	issued, err := ca.Issue("runtime", 1)
	if err != nil {
		t.Fatal(err)
	}
	client := dial(t, lis.Addr().String(), issued.Dir)
	defer client.Close()
	stream, err := supervisorv1.NewSupervisorClient(client).Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(registerMsg("env", "runtime", 2, "sup")); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetError().GetCode() != supervisorv1.ErrorCode_ERROR_CODE_REJECTED {
		t.Fatalf("code %s", msg.GetError().GetCode())
	}
}

func TestFR21CopiedClaimsWithoutCertRejected(t *testing.T) {
	reg := &recordingRegistrar{}
	ca, lis, stop := startServer(t, reg)
	defer stop()
	other, err := ca.Issue("other", 1)
	if err != nil {
		t.Fatal(err)
	}
	client := dial(t, lis.Addr().String(), other.Dir)
	defer client.Close()
	stream, err := supervisorv1.NewSupervisorClient(client).Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(registerMsg("env", "runtime", 1, "sup")); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetError().GetCode() != supervisorv1.ErrorCode_ERROR_CODE_REJECTED {
		t.Fatalf("code %s", msg.GetError().GetCode())
	}
	if reg.registers != 0 {
		t.Fatalf("registrar calls %d", reg.registers)
	}
}

func TestFR22SupervisorEpochSupersedes(t *testing.T) {
	reg := &recordingRegistrar{}
	ca, lis, stop := startServer(t, reg)
	defer stop()
	issued, err := ca.Issue("runtime", 1)
	if err != nil {
		t.Fatal(err)
	}
	first := connect(t, lis.Addr().String(), issued.Dir)
	second := connect(t, lis.Addr().String(), issued.Dir)
	if second == nil {
		t.Fatal("second stream")
	}
	msg, err := first.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetSuperseded() == nil {
		t.Fatalf("first stream got %+v", msg)
	}
	if reg.epoch != 2 {
		t.Fatalf("epoch %d", reg.epoch)
	}
}

func TestFR22StaleSupervisorReportRejected(t *testing.T) {
	ca, lis, stop := startServer(t, &recordingRegistrar{})
	defer stop()
	issued, err := ca.Issue("runtime", 1)
	if err != nil {
		t.Fatal(err)
	}
	stream := connect(t, lis.Addr().String(), issued.Dir)
	if err := stream.Send(&supervisorv1.SidecarMessage{Body: &supervisorv1.SidecarMessage_Report{Report: &supervisorv1.Report{Epoch: 0}}}); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetError().GetCode() != supervisorv1.ErrorCode_ERROR_CODE_STALE_SESSION {
		t.Fatalf("code %s", msg.GetError().GetCode())
	}
}

type recordingRegistrar struct {
	mu        sync.Mutex
	epoch     uint64
	registers int
}

func (r *recordingRegistrar) Register(context.Context, Claim) (Grant, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registers++
	r.epoch++
	return Grant{SessionID: "session", Epoch: r.epoch}, nil
}

func (r *recordingRegistrar) Report(context.Context, string, uint64) error { return nil }

func (r *recordingRegistrar) Disconnect(context.Context, string, uint64) error { return nil }

func startServer(t *testing.T, reg Registrar) (*Authority, net.Listener, func()) {
	t.Helper()
	ca, err := Open(t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ca.EnsureServer(net.ParseIP("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(cfg)))
	supervisorv1.RegisterSupervisorServer(srv, NewServer(reg))
	go srv.Serve(lis)
	return ca, lis, func() {
		srv.Stop()
		_ = lis.Close()
	}
}

func dial(t *testing.T, addr, certDir string) *grpc.ClientConn {
	t.Helper()
	tlsConfig, err := LoadClientTLS(certDir)
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig.ServerName = "127.0.0.1"
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func connect(t *testing.T, addr, certDir string) supervisorv1.Supervisor_ConnectClient {
	t.Helper()
	conn := dial(t, addr, certDir)
	t.Cleanup(func() { conn.Close() })
	stream, err := supervisorv1.NewSupervisorClient(conn).Connect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(registerMsg("env", "runtime", 1, "sup")); err != nil {
		t.Fatal(err)
	}
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetRegisterReply() == nil {
		t.Fatalf("reply %+v", msg)
	}
	return stream
}

func registerMsg(env, runtime string, generation int64, supervisor string) *supervisorv1.SidecarMessage {
	return &supervisorv1.SidecarMessage{Body: &supervisorv1.SidecarMessage_Register{Register: &supervisorv1.Register{
		EnvironmentId: env, RuntimeInstanceId: runtime, RuntimeGeneration: generation,
		SupervisorInstanceId: supervisor, ProtocolVersion: ProtocolVersion,
	}}}
}

package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"io"
)

type shutdownDocker struct{ flood bool }

func (d shutdownDocker) StartTerminal(context.Context, broker.TerminalSpec) (*broker.TerminalSession, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		for d.flood {
			if _, err := outW.Write(make([]byte, 4096)); err != nil {
				return
			}
		}
		_, _ = io.Copy(io.Discard, inR)
	}()
	return broker.NewTerminalSession("exec1", inW, outR, io.NopCloser(bytesReader{}), func() { _ = inW.Close(); _ = outW.Close() }), nil
}

func (d shutdownDocker) InspectTerminal(context.Context, string) (broker.TerminalState, error) {
	return broker.TerminalState{}, nil
}

func (d shutdownDocker) ContainerRunning(context.Context, string) (bool, error) {
	return true, nil
}

type bytesReader struct{}

func (bytesReader) Read([]byte) (int, error) { return 0, io.EOF }

func TestTerminalShutdownEndsOpenStream(t *testing.T) {
	testTerminalShutdown(t, false)
}

// A client that stopped reading, such as a paused screen, must not block it.
func TestTerminalShutdownEndsUnreadStream(t *testing.T) {
	testTerminalShutdown(t, true)
}

func testTerminalShutdown(t *testing.T, flood bool) {
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), findMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "web",
		DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "r", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	cid := "cid"
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{ContainerID: &cid, ID: "r"}); err != nil {
		t.Fatal(err)
	}

	terminals := &api.TerminalAPI{
		Admission: admission.New(db),
		Docker:    shutdownDocker{flood: flood},
		Config:    api.TerminalConfig{HangupGraceMs: 1, MaxPerEnvironment: 1, MaxMessageBytes: 8, JobUID: 65534, JobGID: 65534},
	}
	srv := api.NewGRPCServer(api.BuildInfo{}, nil, nil, nil, nil, nil)
	apiv1.RegisterTerminalServiceServer(srv, terminals)
	sock := filepath.Join(t.TempDir(), "t.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	stream, err := apiv1.NewTerminalServiceClient(conn).Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		srv.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited on an open terminal")
	}
}

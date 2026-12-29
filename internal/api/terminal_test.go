package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestTerminalFirstMessageMustBeOpen(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Input{Input: &apiv1.TerminalInput{Data: []byte("x")}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalOpenOnlyOnce(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	open := &apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}
	if err := stream.Send(open); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(open); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalOpenRejectsCallerTerm(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{
		ProjectId: "p", Name: "web", Rows: 24, Cols: 80, Term: "xterm;id",
	}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalOpenRefusesClosedBarrier(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, closed: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.FailedPrecondition || !bytes.Contains([]byte(err.Error()), []byte("maintenance")) {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalOpenRefusesStoppedEnvironment(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: false})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("got %v", err)
	}
}

func TestFR13TerminalOpenDoesNotRequireIdleJobSlot(t *testing.T) {
	fix := terminalFixture{running: true, occupyJob: true}
	client, cleanup := startTerminalServer(t, fix)
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) == codes.FailedPrecondition && bytes.Contains([]byte(err.Error()), []byte("slot")) {
		t.Fatalf("job slot refused a terminal: %v", err)
	}
}

func TestTerminalOversizeInputRefused(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, maxMessage: 8})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Input{Input: &apiv1.TerminalInput{Data: bytes.Repeat([]byte("a"), 9)}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalCapHoldsUnderConcurrentOpensAndReleases(t *testing.T) {
	hold := make(chan struct{})
	fix := terminalFixture{running: true, max: 1, hold: hold}
	client, cleanup := startTerminalServer(t, fix)
	defer cleanup()

	first, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	second, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_, err = second.Recv()
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("second open: %v", err)
	}

	close(hold)
	_ = first.CloseSend()
	_, _ = first.Recv()

	third, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := third.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_ = third.CloseSend()
	_, err = third.Recv()
	if status.Code(err) == codes.ResourceExhausted {
		t.Fatal("slot was not released")
	}
}

func TestTerminalDoesNotRetryFailedExec(t *testing.T) {
	var starts atomic.Int32
	fix := terminalFixture{running: true, failStart: true, starts: &starts}
	client, cleanup := startTerminalServer(t, fix)
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_, _ = stream.Recv()
	if starts.Load() != 1 {
		t.Fatalf("starts %d", starts.Load())
	}
}

func TestTerminalInspectErrorIsNotExitZero(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, inspectErr: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	var sawExit bool
	for {
		resp, recvErr := stream.Recv()
		if recvErr != nil {
			if sawExit {
				t.Fatal("inspect error reported an exit")
			}
			if status.Code(recvErr) == codes.OK {
				t.Fatalf("got %v", recvErr)
			}
			return
		}
		if resp.GetExit() != nil {
			sawExit = true
			if resp.GetExit().GetExitCode() == 0 {
				t.Fatal("inspect error reported exit 0")
			}
		}
	}
}

func TestTerminalInspectRunningIsNotExitZero(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, inspectRunning: true})
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	for {
		resp, recvErr := stream.Recv()
		if recvErr != nil {
			return
		}
		if resp.GetExit() != nil {
			t.Fatalf("running exec reported exit %+v", resp.GetExit())
		}
	}
}

func TestTerminalHalfCloseKeepsOutputAndExit(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, output: []byte("hello-half-close"), exitCode: 9})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	var got []byte
	var exit *apiv1.TerminalExit
	for {
		resp, recvErr := stream.Recv()
		if recvErr != nil {
			break
		}
		if out := resp.GetOutput(); out != nil {
			got = append(got, out.GetData()...)
		}
		if resp.GetExit() != nil {
			exit = resp.GetExit()
		}
	}
	if string(got) != "hello-half-close" {
		t.Fatalf("output %q", got)
	}
	if exit == nil || exit.GetExitCode() != 9 {
		t.Fatalf("exit %+v", exit)
	}
}

func TestTerminalStderrDoesNotDeadlock(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, stderr: bytes.Repeat([]byte("e"), 128*1024), output: []byte("ok")})
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	var got []byte
	for {
		resp, recvErr := stream.Recv()
		if recvErr != nil {
			break
		}
		if out := resp.GetOutput(); out != nil {
			got = append(got, out.GetData()...)
		}
	}
	if string(got) != "ok" {
		t.Fatalf("output %q", got)
	}
}

func TestTerminalRejectsWindowLargerThanUint16(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 65536, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func TestTerminalCloseEnvironmentEndsStream(t *testing.T) {
	fix := terminalFixture{running: true, hold: make(chan struct{})}
	client, api, cleanup := startTerminalServerAPI(t, fix)
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	api.CloseEnvironment("e")
	done := make(chan error, 1)
	go func() {
		_, err := stream.Recv()
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not close the terminal stream")
	}
	close(fix.hold)
}

func TestTerminalContentIsNeverLogged(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	client, cleanup := startTerminalServer(t, terminalFixture{running: true})
	defer cleanup()
	stream, err := client.Session(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	secret := "terminal-secret-bytes-xyz"
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Input{Input: &apiv1.TerminalInput{Data: []byte(secret)}}}); err != nil {
		t.Fatal(err)
	}
	_ = stream.CloseSend()
	_, _ = stream.Recv()
	if bytes.Contains(buf.Bytes(), []byte(secret)) {
		t.Fatalf("logged terminal content: %s", buf.String())
	}
}

type terminalFixture struct {
	running        bool
	closed         bool
	occupyJob      bool
	max            int
	maxMessage     int
	hold           chan struct{}
	failStart      bool
	starts         *atomic.Int32
	inspectErr     bool
	inspectRunning bool
	output         []byte
	stderr         []byte
	exitCode       int
	exits          bool // the command ends by itself, with stdin still open
	flood          bool // the command writes until its output is closed
}

func startTerminalServer(t *testing.T, fix terminalFixture) (apiv1.TerminalServiceClient, func()) {
	client, _, cleanup := startTerminalServerAPI(t, fix)
	return client, cleanup
}

func startTerminalServerAPI(t *testing.T, fix terminalFixture) (apiv1.TerminalServiceClient, *TerminalAPI, func()) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), findAPIMigrations(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Queries().InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "w", Name: "w", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "p", WorkspaceID: "w", Name: "p", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	desired, observed := "STOPPED", "STOPPED"
	if fix.running {
		desired, observed = "RUNNING", "RUNNING"
	}
	if err := db.Queries().InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "web",
		DesiredState: desired, DesiredRevision: 1, ObservedState: observed, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "r", EnvironmentID: "e", ProjectID: "p", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	cid := "cid"
	if err := db.Queries().SetRuntimeObservation(ctx, sqlcgen.SetRuntimeObservationParams{
		ContainerID: &cid, ID: "r",
	}); err != nil {
		t.Fatal(err)
	}
	if fix.occupyJob {
		if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
			ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "RUNNING", Revision: 1, CreatedAt: "t",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if fix.closed {
		exportID := "exp"
		if _, err := db.Queries().CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{ExportID: &exportID, UpdatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	max := fix.max
	if max == 0 {
		max = 4
	}
	maxMsg := fix.maxMessage
	if maxMsg == 0 {
		maxMsg = 65536
	}
	api := &TerminalAPI{
		Admission: admission.New(db),
		Docker:    &fakeTerminalDocker{fix: fix, running: fix.running},
		Config: TerminalConfig{
			HangupGraceMs: 1000, MaxPerEnvironment: max, MaxMessageBytes: maxMsg,
			JobUID: 65534, JobGID: 65534,
		},
	}
	srv := grpc.NewServer()
	apiv1.RegisterTerminalServiceServer(srv, api)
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
	return apiv1.NewTerminalServiceClient(conn), api, func() {
		_ = conn.Close()
		srv.Stop()
		_ = db.Close()
	}
}

func findAPIMigrations(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "migrations", "001_lifecycle.sql")); err == nil {
			return filepath.Join(dir, "migrations")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations not found")
		}
		dir = parent
	}
}

type fakeTerminalDocker struct {
	fix     terminalFixture
	running bool
}

func (f *fakeTerminalDocker) StartTerminal(ctx context.Context, spec broker.TerminalSpec) (*broker.TerminalSession, error) {
	if f.fix.starts != nil {
		f.fix.starts.Add(1)
	}
	if f.fix.failStart {
		return nil, io.ErrUnexpectedEOF
	}
	if spec.User == "" {
		return nil, io.ErrUnexpectedEOF
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	go func() {
		if len(f.fix.output) > 0 {
			_, _ = outW.Write(f.fix.output)
		}
		if len(f.fix.stderr) > 0 {
			_, _ = errW.Write(f.fix.stderr)
		}
		for f.fix.flood {
			if _, err := outW.Write(make([]byte, 4096)); err != nil {
				return
			}
		}
		if f.fix.hold != nil {
			<-f.fix.hold
		}
		if !f.fix.exits {
			readUntilInputEnds(inR)
		}
		_ = outW.Close()
		_ = errW.Close()
	}()
	return broker.NewTerminalSession("exec1", inW, outR, errR, func() { _ = inW.Close(); _ = outW.Close(); _ = errW.Close() }), nil
}

// readUntilInputEnds returns at the end-of-input frame, as a shell would, or
// when the session closes.
func readUntilInputEnds(r io.Reader) {
	header := make([]byte, 5)
	for {
		if _, err := io.ReadFull(r, header); err != nil || header[0] == 3 {
			return
		}
		if _, err := io.CopyN(io.Discard, r, int64(binary.BigEndian.Uint32(header[1:]))); err != nil {
			return
		}
	}
}

func (f *fakeTerminalDocker) InspectTerminal(context.Context, string) (broker.TerminalState, error) {
	if f.fix.inspectErr {
		return broker.TerminalState{}, io.ErrUnexpectedEOF
	}
	if f.fix.inspectRunning {
		return broker.TerminalState{Running: true, ExitCode: 0}, nil
	}
	return broker.TerminalState{ExitCode: f.fix.exitCode}, nil
}

func (f *fakeTerminalDocker) ContainerRunning(context.Context, string) (bool, error) {
	return f.running, nil
}

// A shell that ends by itself ends the stream. The client still has its input open.
func TestTerminalCommandExitEndsStreamWithOpenInput(t *testing.T) {
	client, cleanup := startTerminalServer(t, terminalFixture{running: true, output: []byte("bye"), exitCode: 3, exits: true})
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("stream ended without an exit: %v", err)
		}
		if exit := resp.GetExit(); exit != nil {
			if exit.GetExitCode() != 3 {
				t.Fatalf("exit %+v", exit)
			}
			return
		}
	}
}

// A client that stops reading must not keep a stopped environment's stream,
// or a daemon shutdown, waiting.
func TestTerminalCloseEnvironmentEndsUnreadStream(t *testing.T) {
	client, api, cleanup := startTerminalServerAPI(t, terminalFixture{running: true, flood: true})
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := client.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "web", Rows: 24, Cols: 80}}}); err != nil {
		t.Fatal(err)
	}
	openCount := func() int {
		api.mu.Lock()
		defer api.mu.Unlock()
		return len(api.sessions["e"])
	}
	waitFor(t, "the terminal to open", func() bool { return openCount() == 1 })
	time.Sleep(200 * time.Millisecond) // fill the flow-control window
	api.CloseEnvironment("e")
	waitFor(t, "the unread stream to end", func() bool { return openCount() == 0 })
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

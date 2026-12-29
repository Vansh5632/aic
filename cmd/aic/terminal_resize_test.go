package main

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
)

type halfClosedServer struct {
	apiv1.UnimplementedTerminalServiceServer
}

func (halfClosedServer) Session(stream grpc.BidiStreamingServer[apiv1.SessionRequest, apiv1.SessionResponse]) error {
	for {
		if _, err := stream.Recv(); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
	}
	for range 5 {
		_ = syscall.Kill(os.Getpid(), syscall.SIGWINCH)
		time.Sleep(20 * time.Millisecond)
	}
	return stream.Send(&apiv1.SessionResponse{Body: &apiv1.SessionResponse_Exit{Exit: &apiv1.TerminalExit{}}})
}

func TestTerminalCLISurvivesResizeAfterInputEnds(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "t.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	apiv1.RegisterTerminalServiceServer(srv, halfClosedServer{})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	// go test already runs with stdin at /dev/null, so input ends at once.
	if err := runTerminal(sock, "p", "web", nil); err != nil {
		t.Fatal(err)
	}
}

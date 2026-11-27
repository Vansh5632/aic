package api

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/buildinfo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestVersion(t *testing.T) {
	buildinfo.Version = "test-version"
	buildinfo.Commit = "abc123"

	sock := filepath.Join(t.TempDir(), "aicd.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	srv := NewGRPCServer()
	go func() {
		if err := srv.Serve(lis); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := apiv1.NewAicServiceClient(conn).Version(ctx, &apiv1.VersionRequest{})
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if resp.GetVersion() != "test-version" || resp.GetCommit() != "abc123" {
		t.Fatalf("Version response = %q %q", resp.GetVersion(), resp.GetCommit())
	}
}

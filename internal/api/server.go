package api

import (
	"context"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/buildinfo"
	"google.golang.org/grpc"
)

// Server implements the host control API.
type Server struct {
	apiv1.UnimplementedAicServiceServer
}

// Version reports the running daemon's build identity.
func (s *Server) Version(context.Context, *apiv1.VersionRequest) (*apiv1.VersionResponse, error) {
	return &apiv1.VersionResponse{
		Version: buildinfo.Version,
		Commit:  buildinfo.Commit,
	}, nil
}

// NewGRPCServer returns a server with the control API registered.
func NewGRPCServer() *grpc.Server {
	srv := grpc.NewServer()
	apiv1.RegisterAicServiceServer(srv, &Server{})
	return srv
}

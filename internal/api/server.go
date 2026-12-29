package api

import (
	"context"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/storage"
	"google.golang.org/grpc"
)

// BuildInfo is the daemon identity stamped at link time.
type BuildInfo struct {
	Version string
	Commit  string
}

// Server implements the host control API.
type Server struct {
	apiv1.UnimplementedAicServiceServer
	info BuildInfo
}

// Version reports the running daemon's build identity.
func (s *Server) Version(context.Context, *apiv1.VersionRequest) (*apiv1.VersionResponse, error) {
	return &apiv1.VersionResponse{
		Version: s.info.Version,
		Commit:  s.info.Commit,
	}, nil
}

// NewGRPCServer returns a server with the control API registered.
func NewGRPCServer(info BuildInfo, catalog *admission.Service, loop *journal.Loop, files *storage.Service, networks Networks, terminals *TerminalAPI) *grpc.Server {
	// Stop waits for handlers, so none outlives the database.
	srv := grpc.NewServer(grpc.WaitForHandlers(true))
	apiv1.RegisterAicServiceServer(srv, &Server{info: info})
	if catalog != nil {
		apiv1.RegisterCatalogServiceServer(srv, &Catalog{Admission: catalog})
		rt := &RuntimeAPI{Admission: catalog, Loop: loop, Terminals: terminals}
		if loop != nil {
			if logs, ok := loop.Runtime.(LogArchive); ok {
				rt.Logs = logs
			}
		}
		apiv1.RegisterEnvironmentServiceServer(srv, rt)
		apiv1.RegisterJobServiceServer(srv, rt)
	}
	if files != nil {
		apiv1.RegisterStorageServiceServer(srv, &StorageAPI{Storage: files})
	}
	if networks != nil {
		apiv1.RegisterNetworkServiceServer(srv, &NetworkAPI{Networks: networks})
	}
	return srv
}

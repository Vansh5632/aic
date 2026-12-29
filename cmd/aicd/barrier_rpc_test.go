package main

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/backup"
	"github.com/vansh5632/aic/internal/gateway"
	"github.com/vansh5632/aic/internal/network"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestFR66MutatingRPCsRefuseClosedBarrier(t *testing.T) {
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
		ID: "e", ProjectID: "p", WorkspaceID: "w", Name: "e",
		DesiredState: "STOPPED", DesiredRevision: 1, ObservedState: "STOPPED", CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	image, cpu, memory, pids := "img", int64(100), int64(1024), int64(16)
	if _, err := db.Queries().UpdateEnvironmentConfig(ctx, sqlcgen.UpdateEnvironmentConfigParams{
		DesiredImage: &image, DesiredCpuMillis: &cpu, DesiredMemoryBytes: &memory, DesiredPids: &pids,
		ID: "e", DesiredRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertJob(ctx, sqlcgen.InsertJobParams{
		ID: "j", EnvironmentID: "e", ProjectID: "p", Status: "PENDING", Revision: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	uid, gid := int64(1000), int64(1000)
	if _, err := db.Queries().SetProjectIdentity(ctx, sqlcgen.SetProjectIdentityParams{
		ProjectUid: &uid, ProjectGid: &gid, ID: "p",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertStorageResource(ctx, sqlcgen.InsertStorageResourceParams{
		ID: "r", ProjectID: "p", Kind: storage.KindData, State: "READY", Generation: 1,
		BackendObjectID: "r", OwnerUid: 1000, OwnerGid: 1000, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Queries().InsertStorageBinding(ctx, sqlcgen.InsertStorageBindingParams{
		ID: "b", ProjectID: "p", EnvironmentID: "e", ResourceID: "r", MountTarget: "/data",
		AccessMode: "READ_ONLY", State: "ACTIVE", Generation: 1, CreatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}

	catalog := admission.New(db)
	catalog.Durations = admission.Durations{JobCancel: time.Second, RuntimeStop: time.Second, Verify: time.Second}
	files := storage.New(db, storage.Config{
		Root: t.TempDir(), ImportRoot: t.TempDir(), GitTimeout: time.Second,
		Remap: storage.Remap{Enabled: true, User: "dockremap", SubuidStart: 100000, SubuidCount: 65536, SubgidStart: 100000, SubgidCount: 65536},
	})
	var n int
	pool, err := network.ParseCIDR("10.210.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	nets := testNetwork(db, memBridges{}, pool, func(string) ([]byte, error) { return []byte("ok"), nil }, &n)
	exposures := &gateway.Service{
		DB: db,
		Config: gateway.Config{
			PortMin: 20000, PortMax: 20010, DrainDeadline: time.Second,
			SocketPath: filepath.Join(t.TempDir(), "gw.sock"), UID: 1000, GID: 1000,
			ConnectTimeout: time.Second, IdleTimeout: time.Second, GrantLease: time.Second, BufferBytes: 1024,
		},
	}

	srv := api.NewGRPCServer(api.BuildInfo{Version: "test", Commit: "test"}, catalog, nil, files, nets, nil)
	apiv1.RegisterExposureServiceServer(srv, &api.ExposureAPI{Exposures: exposures})
	apiv1.RegisterBackupServiceServer(srv, &api.BackupAPI{Exports: &backup.Service{DB: db}})
	apiv1.RegisterTerminalServiceServer(srv, &api.TerminalAPI{
		Admission: catalog, Files: files,
		Config: api.TerminalConfig{HangupGraceMs: 1, MaxPerEnvironment: 1, MaxMessageBytes: 8, JobUID: 65534, JobGID: 65534},
	})

	exportID := "exp1"
	if _, err := db.Queries().CloseMaintenanceBarrier(ctx, sqlcgen.CloseMaintenanceBarrierParams{
		ExportID: &exportID, UpdatedAt: "t",
	}); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(t.TempDir(), "aicd.sock")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	mutating := map[string]proto.Message{
		"/api.v1.CatalogService/CreateWorkspace":     &apiv1.CreateWorkspaceRequest{IdempotencyKey: "k1", Name: "lab"},
		"/api.v1.CatalogService/CreateProject":       &apiv1.CreateProjectRequest{IdempotencyKey: "k2", WorkspaceId: "w", Name: "proj"},
		"/api.v1.CatalogService/SetProjectBudget":    &apiv1.SetProjectBudgetRequest{ProjectId: "p", Weight: 1},
		"/api.v1.CatalogService/CreateEnvironment":   &apiv1.CreateEnvironmentRequest{IdempotencyKey: "k3", ProjectId: "p", Name: "env2"},
		"/api.v1.EnvironmentService/SetConfig":       &apiv1.SetConfigRequest{IdempotencyKey: "k4", ProjectId: "p", Name: "e", Image: "img", CpuMillis: 100, MemoryBytes: 1024, Pids: 16},
		"/api.v1.EnvironmentService/Start":           &apiv1.StartRequest{IdempotencyKey: "k5", ProjectId: "p", Name: "e"},
		"/api.v1.EnvironmentService/Stop":            &apiv1.StopRequest{IdempotencyKey: "k6", ProjectId: "p", Name: "e"},
		"/api.v1.EnvironmentService/Recreate":        &apiv1.RecreateRequest{IdempotencyKey: "k7", ProjectId: "p", Name: "e", Image: "img", CpuMillis: 100, MemoryBytes: 1024, Pids: 16},
		"/api.v1.EnvironmentService/Delete":          &apiv1.DeleteRequest{IdempotencyKey: "k8", ProjectId: "p", Name: "e"},
		"/api.v1.EnvironmentService/CancelAdmission": &apiv1.CancelAdmissionRequest{ProjectId: "p", EnvironmentId: "e"},
		"/api.v1.JobService/Submit":                  &apiv1.SubmitRequest{IdempotencyKey: "k9", ProjectId: "p", EnvironmentName: "e", LaunchSpec: &apiv1.LaunchSpec{Argv: []string{"true"}}, LogMaxBytes: 128},
		"/api.v1.JobService/Cancel":                  &apiv1.CancelRequest{IdempotencyKey: "k10", Id: "j"},
		"/api.v1.StorageService/CreateResource":      &apiv1.CreateResourceRequest{IdempotencyKey: "k11", ProjectId: "p", Kind: storage.KindData, ByteQuota: 4096, InodeQuota: 10},
		"/api.v1.StorageService/DeleteResource":      &apiv1.DeleteResourceRequest{IdempotencyKey: "k12", ProjectId: "p", ResourceId: "r", ExpectedGeneration: 1},
		"/api.v1.StorageService/Bind":                &apiv1.BindRequest{IdempotencyKey: "k13", ProjectId: "p", EnvironmentId: "e", ResourceId: "r", MountTarget: "/other", AccessMode: "READ_ONLY", ExpectedResourceGeneration: 1},
		"/api.v1.StorageService/Unbind":              &apiv1.UnbindRequest{IdempotencyKey: "k14", ProjectId: "p", BindingId: "b", ExpectedBindingGeneration: 1},
		"/api.v1.StorageService/ChangeOwner":         &apiv1.ChangeOwnerRequest{IdempotencyKey: "k15", ProjectId: "p", ResourceId: "r", ExpectedGeneration: 1},
		"/api.v1.NetworkService/CreateNetwork":       &apiv1.CreateNetworkRequest{IdempotencyKey: "k16", ProjectId: "p", Name: "net", Profile: "INTERNAL"},
		"/api.v1.NetworkService/DeleteNetwork":       &apiv1.DeleteNetworkRequest{Id: "n", IdempotencyKey: "k17"},
		"/api.v1.NetworkService/BindNetwork":         &apiv1.BindNetworkRequest{IdempotencyKey: "k18", ProjectId: "p", EnvironmentId: "e", NetworkId: "n", Role: "PRIVATE"},
		"/api.v1.NetworkService/UnbindNetwork":       &apiv1.UnbindNetworkRequest{ProjectId: "p", EnvironmentId: "e", NetworkId: "n"},
		"/api.v1.NetworkService/DeclareService":      &apiv1.DeclareServiceRequest{IdempotencyKey: "k19", ProjectId: "p", EnvironmentId: "e", NetworkId: "n", Alias: "api", Port: 80, Protocol: "http", Path: "/", SuccessStatus: 200},
		"/api.v1.NetworkService/RecoverNetwork":      &apiv1.RecoverNetworkRequest{Id: "n", IdempotencyKey: "k23"},
		"/api.v1.ExposureService/Expose":             &apiv1.ExposeRequest{IdempotencyKey: "k20", ProjectId: "p", Alias: "api", ContainerPort: 80},
		"/api.v1.ExposureService/DisableExposure":    &apiv1.DisableExposureRequest{Id: "x", IdempotencyKey: "k21"},
		"/api.v1.ExposureService/DeleteExposure":     &apiv1.DeleteExposureRequest{Id: "x", IdempotencyKey: "k22"},
		"/api.v1.BackupService/CreateBackup":         &apiv1.CreateBackupRequest{Name: "nightly"},
	}
	reads := map[string]proto.Message{
		"/api.v1.AicService/Version":              &apiv1.VersionRequest{},
		"/api.v1.CatalogService/GetWorkspace":     &apiv1.GetWorkspaceRequest{Id: "w"},
		"/api.v1.CatalogService/ListWorkspaces":   &apiv1.ListWorkspacesRequest{},
		"/api.v1.CatalogService/GetProject":       &apiv1.GetProjectRequest{Id: "p"},
		"/api.v1.CatalogService/ListProjects":     &apiv1.ListProjectsRequest{WorkspaceId: "w"},
		"/api.v1.CatalogService/GetProjectBudget": &apiv1.GetProjectBudgetRequest{ProjectId: "p"},
		"/api.v1.CatalogService/GetEnvironment":   &apiv1.GetEnvironmentRequest{Id: "e"},
		"/api.v1.CatalogService/ListEnvironments": &apiv1.ListEnvironmentsRequest{ProjectId: "p"},
		"/api.v1.EnvironmentService/Status":       &apiv1.StatusRequest{ProjectId: "p", Name: "e"},
		"/api.v1.JobService/Get":                  &apiv1.GetRequest{Id: "missing"},
		"/api.v1.JobService/ReadLog":              &apiv1.ReadLogRequest{JobId: "missing", MaxBytes: 16},
		"/api.v1.StorageService/GetResource":      &apiv1.GetResourceRequest{Id: "missing"},
		"/api.v1.StorageService/ListResources":    &apiv1.ListResourcesRequest{ProjectId: "p"},
		"/api.v1.StorageService/ListBindings":     &apiv1.ListBindingsRequest{ProjectId: "p", EnvironmentId: "e"},
		"/api.v1.NetworkService/InspectNetwork":   &apiv1.InspectNetworkRequest{Id: "missing"},
		"/api.v1.ExposureService/GetExposure":     &apiv1.GetExposureRequest{Id: "missing"},
		"/api.v1.ExposureService/ListExposures":   &apiv1.ListExposuresRequest{ProjectId: "p"},
		"/api.v1.BackupService/GetBackup":         &apiv1.GetBackupRequest{Id: "missing"},
		"/api.v1.BackupService/ListBackups":       &apiv1.ListBackupsRequest{},
	}

	seen := map[string]bool{}
	for name, info := range srv.GetServiceInfo() {
		for _, method := range info.Methods {
			full := "/" + name + "/" + method.Name
			seen[full] = true
			callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if full == "/api.v1.TerminalService/Session" {
				stream, err := apiv1.NewTerminalServiceClient(conn).Session(callCtx)
				if err == nil {
					err = stream.Send(&apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: &apiv1.TerminalOpen{ProjectId: "p", Name: "e", Rows: 24, Cols: 80}}})
				}
				if err == nil {
					_, err = stream.Recv()
				}
				cancel()
				if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "maintenance") {
					t.Errorf("%s: got %v", full, err)
				}
				continue
			}
			if req, ok := mutating[full]; ok {
				err := conn.Invoke(callCtx, full, req, newReply(full))
				cancel()
				if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "maintenance") {
					t.Errorf("%s: got %v", full, err)
				}
				continue
			}
			if req, ok := reads[full]; ok {
				err := conn.Invoke(callCtx, full, req, newReply(full))
				cancel()
				if err != nil && strings.Contains(err.Error(), "maintenance") {
					t.Errorf("%s refused a read: %v", full, err)
				}
				continue
			}
			cancel()
			t.Errorf("RPC %s has no barrier classification", full)
		}
	}
	for name := range mutating {
		if !seen[name] {
			t.Errorf("mutating RPC %s is not registered", name)
		}
	}
	for name := range reads {
		if !seen[name] {
			t.Errorf("read RPC %s is not registered", name)
		}
	}
}

func newReply(method string) proto.Message {
	switch {
	case strings.HasPrefix(method, "/api.v1.AicService/"):
		return &apiv1.VersionResponse{}
	case strings.Contains(method, "CreateWorkspace"):
		return &apiv1.CreateWorkspaceResponse{}
	case strings.Contains(method, "GetWorkspace"):
		return &apiv1.GetWorkspaceResponse{}
	case strings.Contains(method, "ListWorkspaces"):
		return &apiv1.ListWorkspacesResponse{}
	case strings.Contains(method, "CreateProject"):
		return &apiv1.CreateProjectResponse{}
	case strings.Contains(method, "GetProjectBudget"):
		return &apiv1.GetProjectBudgetResponse{}
	case strings.Contains(method, "SetProjectBudget"):
		return &apiv1.SetProjectBudgetResponse{}
	case strings.Contains(method, "GetProject"):
		return &apiv1.GetProjectResponse{}
	case strings.Contains(method, "ListProjects"):
		return &apiv1.ListProjectsResponse{}
	case strings.Contains(method, "CreateEnvironment"):
		return &apiv1.CreateEnvironmentResponse{}
	case strings.Contains(method, "GetEnvironment"):
		return &apiv1.GetEnvironmentResponse{}
	case strings.Contains(method, "ListEnvironments"):
		return &apiv1.ListEnvironmentsResponse{}
	case strings.Contains(method, "SetConfig"):
		return &apiv1.SetConfigResponse{}
	case strings.HasSuffix(method, "/Start"):
		return &apiv1.StartResponse{}
	case strings.HasSuffix(method, "/Stop"):
		return &apiv1.StopResponse{}
	case strings.Contains(method, "Recreate"):
		return &apiv1.RecreateResponse{}
	case strings.HasSuffix(method, "/Delete") && strings.Contains(method, "Environment"):
		return &apiv1.DeleteResponse{}
	case strings.Contains(method, "Status"):
		return &apiv1.StatusResponse{}
	case strings.Contains(method, "CancelAdmission"):
		return &apiv1.CancelAdmissionResponse{}
	case strings.Contains(method, "Submit"):
		return &apiv1.SubmitResponse{}
	case strings.Contains(method, "JobService/Get"):
		return &apiv1.GetResponse{}
	case strings.Contains(method, "Cancel"):
		return &apiv1.CancelResponse{}
	case strings.Contains(method, "ReadLog"):
		return &apiv1.ReadLogResponse{}
	case strings.Contains(method, "CreateResource"):
		return &apiv1.CreateResourceResponse{}
	case strings.Contains(method, "GetResource"):
		return &apiv1.GetResourceResponse{}
	case strings.Contains(method, "ListResources"):
		return &apiv1.ListResourcesResponse{}
	case strings.Contains(method, "DeleteResource"):
		return &apiv1.DeleteResourceResponse{}
	case strings.Contains(method, "StorageService/Bind"):
		return &apiv1.BindResponse{}
	case strings.Contains(method, "Unbind") && strings.Contains(method, "Storage"):
		return &apiv1.UnbindResponse{}
	case strings.Contains(method, "ListBindings"):
		return &apiv1.ListBindingsResponse{}
	case strings.Contains(method, "ChangeOwner"):
		return &apiv1.ChangeOwnerResponse{}
	case strings.Contains(method, "CreateNetwork"):
		return &apiv1.CreateNetworkResponse{}
	case strings.Contains(method, "DeleteNetwork"):
		return &apiv1.DeleteNetworkResponse{}
	case strings.Contains(method, "BindNetwork"):
		return &apiv1.BindNetworkResponse{}
	case strings.Contains(method, "UnbindNetwork"):
		return &apiv1.UnbindNetworkResponse{}
	case strings.Contains(method, "InspectNetwork"):
		return &apiv1.InspectNetworkResponse{}
	case strings.Contains(method, "RecoverNetwork"):
		return &apiv1.RecoverNetworkResponse{}
	case strings.Contains(method, "DeclareService"):
		return &apiv1.DeclareServiceResponse{}
	case strings.Contains(method, "Expose"):
		return &apiv1.ExposeResponse{}
	case strings.Contains(method, "GetExposure"):
		return &apiv1.GetExposureResponse{}
	case strings.Contains(method, "ListExposures"):
		return &apiv1.ListExposuresResponse{}
	case strings.Contains(method, "DisableExposure"):
		return &apiv1.DisableExposureResponse{}
	case strings.Contains(method, "DeleteExposure"):
		return &apiv1.DeleteExposureResponse{}
	case strings.Contains(method, "CreateBackup"):
		return &apiv1.CreateBackupResponse{}
	case strings.Contains(method, "GetBackup"):
		return &apiv1.GetBackupResponse{}
	case strings.Contains(method, "ListBackups"):
		return &apiv1.ListBackupsResponse{}
	default:
		return &apiv1.VersionResponse{}
	}
}

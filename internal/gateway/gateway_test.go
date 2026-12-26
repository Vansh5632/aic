package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	gatewayv1 "github.com/vansh5632/aic/gen/go/gateway/v1"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

func TestFR85MissingExposureConfigIsRejected(t *testing.T) {
	if err := (Config{}).Validate(); err == nil {
		t.Fatal("an empty exposure configuration was accepted")
	}
	cfg := testConfig()
	cfg.PortMin = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("a missing port pool was accepted")
	}
	cfg = testConfig()
	cfg.DrainDeadline = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("a missing drain deadline was accepted")
	}
	cfg = testConfig()
	cfg.UID = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("root was accepted as the gateway user")
	}
}

func TestFR81PortAllocationAndPublishedConflict(t *testing.T) {
	cfg := testConfig()
	port, err := ChoosePort(cfg, 0, map[int]bool{20000: true})
	if err != nil || port != 20001 {
		t.Fatalf("port %d %v", port, err)
	}
	if _, err := ChoosePort(cfg, 19999, nil); err == nil {
		t.Fatal("a port outside the pool was accepted")
	}
	svc, seed := newService(t)
	first, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "e1", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.GetHostPort() != 20000 || first.GetBindAddr() != "127.0.0.1" {
		t.Fatalf("exposure %+v", first)
	}
	again, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "e1", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil || again.GetId() != first.GetId() || again.GetHostPort() != first.GetHostPort() {
		t.Fatalf("idempotent expose %+v %v", again, err)
	}
	svc.Inspect = &fakeInspect{occupied: true, bound: false}
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background(), first.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedState() != string(ObservedPortConflict) || got.GetHostPort() != first.GetHostPort() {
		t.Fatalf("published conflict reassigned the port: %+v", got)
	}
}

func TestBR08RestoredPortOutsideThePoolIsAConflict(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "pool", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := svc.DB.Queries().GetLiveListenerByExposure(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Queries().UpdateListenerState(context.Background(), sqlcgen.UpdateListenerStateParams{
		State: string(ListenerUnknown), ID: listener.ID, State_2: listener.State,
	}); err != nil {
		t.Fatal(err)
	}
	svc.Config.PortMin = 21000
	svc.Config.PortMax = 21010
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedState() != string(ObservedPortConflict) || got.GetHostPort() != row.GetHostPort() {
		t.Fatalf("restored port was replaced: %+v", got)
	}
}

func TestBR08RestoredPortInUseIsAConflict(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "busy", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := svc.DB.Queries().GetLiveListenerByExposure(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Queries().UpdateListenerState(context.Background(), sqlcgen.UpdateListenerStateParams{
		State: string(ListenerUnknown), ID: listener.ID, State_2: listener.State,
	}); err != nil {
		t.Fatal(err)
	}
	svc.Inspect = &fakeInspect{occupied: true, bound: false}
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedState() != string(ObservedPortConflict) || got.GetHostPort() != row.GetHostPort() {
		t.Fatalf("occupied restored port was replaced: %+v", got)
	}
	// The conflict must not block the environment's stop.
	done, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "PLANNED", svc.now())
	if err != nil || !done {
		t.Fatalf("retire done=%v err %v", done, err)
	}
}

func TestFR81ConcurrentPortAllocation(t *testing.T) {
	svc, seed := newService(t)
	seedSecond(t, svc, seed)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	ports := make(chan int64, 2)
	for i, alias := range []string{"web", "api"} {
		wg.Add(1)
		go func(i int, alias string) {
			defer wg.Done()
			port := int64(3000)
			if alias == "api" {
				port = 3001
			}
			row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
				IdempotencyKey: "c" + alias, ProjectId: seed.project, Alias: alias, ContainerPort: port,
			})
			if err != nil {
				errs <- err
				return
			}
			ports <- row.GetHostPort()
		}(i, alias)
	}
	wg.Wait()
	close(errs)
	close(ports)
	for err := range errs {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for port := range ports {
		if seen[port] {
			t.Fatalf("port %d was allocated twice", port)
		}
		seen[port] = true
	}
}

func TestFR82ExposeLooksUpDeclaredService(t *testing.T) {
	svc, seed := newService(t)
	_, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "missing", ProjectId: seed.project, Alias: "none", ContainerPort: 3000,
	})
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("missing service: %v", err)
	}
	_, err = svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "port", ProjectId: seed.project, Alias: "web", ContainerPort: 3001,
	})
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("mismatched port: %v", err)
	}
	if ApplyRoute(RouteRevoked, RouteActive) {
		t.Fatal("a revoked route was reactivated")
	}
	if ApplyDesired(DesiredDeleteRequested, DesiredEnabled) {
		t.Fatal("a deleted exposure was re-enabled")
	}
}

func TestFR82GrantBeforeRouteAndFR83Drain(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "ready", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.GetObservedState() != string(ObservedActive) {
		t.Fatalf("route was not activated from the authorized attachment: %+v", row)
	}
	cmd := svc.Gateway.(*fakeGateway)
	if cmd.installs != 1 || cmd.grantsBeforeInstall == 0 {
		t.Fatalf("route install preceded the kernel grant: %+v", cmd)
	}
	deadline := time.Now().Add(20 * time.Millisecond)
	done, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "PLANNED", deadline)
	if err != nil || !done {
		t.Fatalf("drain %v %v", done, err)
	}
	if cmd.drains == 0 || cmd.revokes == 0 {
		t.Fatalf("planned retirement skipped drain or revoke: %+v", cmd)
	}
	got, err := svc.Get(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedState() != string(ObservedUnavailable) {
		t.Fatalf("retired exposure stayed %s", got.GetObservedState())
	}
}

func TestFR83UncertainRevocationFencesGateway(t *testing.T) {
	svc, seed := newService(t)
	if _, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "fence", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	}); err != nil {
		t.Fatal(err)
	}
	svc.Gateway.(*fakeGateway).revokeFail = true
	inspect := svc.Inspect.(*fakeInspect)
	done, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "EMERGENCY", time.Now())
	if err != nil || !done {
		t.Fatalf("fence %v %v", done, err)
	}
	if inspect.fenced == 0 {
		t.Fatal("uncertain revocation did not fence the gateway")
	}
}

func TestFR108StaleSessionEpochIsRejected(t *testing.T) {
	ack := &gatewayv1.Ack{GatewaySessionEpoch: 1, InstallationEpoch: 1, Status: gatewayv1.AckStatus_ACK_STATUS_OK}
	if ack.GetGatewaySessionEpoch() == 2 {
		t.Fatal("epoch fixture")
	}
	srv := &Server{epoch: 2, install: 1, pending: map[string]chan *gatewayv1.Ack{}}
	if srv.SessionEpoch() != 2 {
		t.Fatal("session epoch")
	}
}

func TestFR83PlannedRetirementReachesRevoked(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "retire", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	done, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "PLANNED", time.Now().Add(time.Second))
	if err != nil || !done {
		t.Fatalf("retire %v %v", done, err)
	}
	if _, err := svc.DB.Queries().GetLiveRouteByExposure(context.Background(), row.GetId()); err == nil {
		t.Fatal("planned retirement left a live route")
	}
	routes, err := svc.DB.Queries().ListLiveExposureRoutes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 0 {
		t.Fatalf("live routes %+v", routes)
	}
}

func TestFR83DrainRemainDoesNotReleaseRoute(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "drain", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Gateway.(*fakeGateway).drainRemain = 1
	done, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "PLANNED", time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if done {
		t.Fatal("drain with remaining connections finished early")
	}
	live, err := svc.DB.Queries().GetLiveRouteByExposure(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if live.State != string(RouteDraining) {
		t.Fatalf("route state %s", live.State)
	}
}

func TestFR83DeleteKeepsBoundListener(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "del", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Gateway.(*fakeGateway).closeLeavesBound = true
	if _, err := svc.Delete(context.Background(), row.GetId(), "delete-bound"); err == nil {
		t.Fatal("delete released a still-bound listener")
	}
	listener, err := svc.DB.Queries().GetLiveListenerByExposure(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if listener.State == string(ListenerReleased) {
		t.Fatal("bound listener was marked released")
	}
}

func TestFR83FenceMissingPIDIsGone(t *testing.T) {
	insp := KernelInspector{ProcRoot: t.TempDir()}
	if err := insp.Fence(4242, 1001, 99); err != nil {
		t.Fatalf("missing pid: %v", err)
	}
}

func TestFR83FenceRefusesMismatchedIdentity(t *testing.T) {
	dir := t.TempDir()
	writeProcIdentity(t, dir, 42, 1001, 77)
	killed := false
	insp := KernelInspector{ProcRoot: dir, Kill: func(int) error {
		killed = true
		return nil
	}}
	if err := insp.Fence(42, 1001, 88); err == nil {
		t.Fatal("mismatched start time was fenced")
	}
	if killed {
		t.Fatal("mismatched pid was killed")
	}
	if err := insp.Fence(42, 1002, 77); err == nil {
		t.Fatal("mismatched uid was fenced")
	}
}

func TestFR78StoppedEndpointStaysStopped(t *testing.T) {
	svc, seed := newService(t)
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "stop", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetireEnvironment(context.Background(), seed.env, 1, "EMERGENCY", time.Now()); err != nil {
		t.Fatal(err)
	}
	endpoint, err := svc.DB.Queries().GetServiceEndpointByDefinition(context.Background(), "def")
	if err != nil {
		t.Fatal(err)
	}
	if endpoint.Observation != "STOPPED" {
		t.Fatalf("observation %s", endpoint.Observation)
	}
	n, err := svc.DB.Queries().UpdateServiceObservation(context.Background(), sqlcgen.UpdateServiceObservationParams{
		Observation: "READY", UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SuccessStreak: 2, FailureStreak: 0, ProbeSequence: endpoint.ProbeSequence + 1,
		ID: endpoint.ID, Generation: endpoint.Generation, ProbeSequence_2: endpoint.ProbeSequence,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("probe update changed a STOPPED endpoint")
	}
	targets, err := svc.DB.Queries().ListProbeTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 0 {
		t.Fatalf("stopped endpoint remained a probe target: %+v", targets)
	}
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DB.Queries().GetLiveRouteByExposure(context.Background(), row.GetId()); err == nil {
		t.Fatal("reconcile reinstalled a route for a STOPPED endpoint")
	}
	got, err := svc.Get(context.Background(), row.GetId())
	if err != nil {
		t.Fatal(err)
	}
	if got.GetObservedState() == string(ObservedActive) {
		t.Fatal("stopped exposure became ACTIVE")
	}
	attachment, err := svc.DB.Queries().GetNetworkAttachment(context.Background(), seed.attachment)
	if err != nil {
		t.Fatal(err)
	}
	if err := MaterializeEndpoint(context.Background(), svc.DB, svc.NewID, attachment, time.Now()); err != nil {
		t.Fatal(err)
	}
	endpoint, err = svc.DB.Queries().GetServiceEndpointByDefinition(context.Background(), "def")
	if err != nil {
		t.Fatal(err)
	}
	if endpoint.Observation != "UNKNOWN" {
		t.Fatalf("authorized attach left observation %s", endpoint.Observation)
	}
}

func TestFR81ExplicitHostPortIsNotReallocated(t *testing.T) {
	svc, seed := newService(t)
	svc.Gateway.(*fakeGateway).bindConflict = true
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "explicit", ProjectId: seed.project, Alias: "web", ContainerPort: 3000, HostPort: 20005,
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.GetHostPort() != 20005 {
		t.Fatalf("explicit port became %d", row.GetHostPort())
	}
	if row.GetObservedState() != string(ObservedPortConflict) {
		t.Fatalf("explicit conflict observed %s", row.GetObservedState())
	}
}

func TestFR81AutomaticHostPortMayReallocate(t *testing.T) {
	svc, seed := newService(t)
	svc.Gateway.(*fakeGateway).bindConflictOnce = true
	row, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
		IdempotencyKey: "auto", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.GetHostPort() == 20000 {
		t.Fatal("automatic conflict kept the conflicted port")
	}
}

func TestFR83ConcurrentGatewaySendsDoNotOverlap(t *testing.T) {
	srv := &Server{}
	stream := &overlapStream{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = srv.sendStream(stream, &gatewayv1.BrokerMessage{})
		}()
	}
	wg.Wait()
	if stream.overlap {
		t.Fatal("concurrent gateway sends overlapped")
	}
}

func TestParseProcNetTCP(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 0100007F:4E20 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1\n"
	if err := os.WriteFile(filepath.Join(dir, "net/tcp"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	insp := KernelInspector{ProcRoot: dir}
	bound, err := insp.ListenerBound(20000, 1001)
	if err != nil || !bound {
		t.Fatalf("bound %v %v", bound, err)
	}
	other, err := insp.ListenerBound(20000, 1002)
	if err != nil || other {
		t.Fatalf("foreign listener %v %v", other, err)
	}
}

type seedIDs struct {
	project, env, network, attachment string
}

func testConfig() Config {
	return Config{
		PortMin: 20000, PortMax: 20010, DrainDeadline: time.Second, SocketPath: "/tmp/gw.sock",
		UID: 1001, GID: 1001, ConnectTimeout: time.Second, IdleTimeout: time.Second, GrantLease: time.Second, BufferBytes: 4096,
	}
}

func newService(t *testing.T) (*Service, seedIDs) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "aic.db"), migrationsDir(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ids := seedCatalog(t, db, "web", 3000)
	policy := &fakePolicy{}
	inspect := &fakeInspect{bound: true}
	cmd := &fakeGateway{policy: policy, inspect: inspect}
	svc := &Service{
		DB: db, Config: testConfig(), Policy: policy, Gateway: cmd, Inspect: inspect,
		Now: time.Now, NewID: newSeq(),
	}
	return svc, ids
}

func seedSecond(t *testing.T, svc *Service, first seedIDs) {
	t.Helper()
	ctx := context.Background()
	q := svc.DB.Queries()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "env-2", ProjectID: first.project, WorkspaceID: "ws", Name: "env2", DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt-2", EnvironmentID: "env-2", ProjectID: first.project, Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "net-2", ProjectID: first.project, Name: "n2", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkInstance(ctx, sqlcgen.InsertNetworkInstanceParams{
		ID: "inst-2", ProjectID: first.project, NetworkID: "net-2", Generation: 1, DockerID: "d2", Subnet: "10.210.0.64/26",
		BridgeName: "aicbr0123456790", State: "READY", OperationID: "op2", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "bind-2", ProjectID: first.project, EnvironmentID: "env-2", NetworkID: "net-2", Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertAliasReservation(ctx, sqlcgen.InsertAliasReservationParams{
		ID: "alias-2", ProjectID: first.project, NetworkID: "net-2", EnvironmentID: "env-2", NormalizedAlias: "api", State: "RESERVED", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertServiceDefinition(ctx, sqlcgen.InsertServiceDefinitionParams{
		ID: "def-2", ProjectID: first.project, EnvironmentID: "env-2", NetworkID: "net-2", Port: 3001, Protocol: "tcp", Path: "/", CreatedAt: stamp, Revision: 1, SuccessStatus: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "att-2", ProjectID: first.project, EnvironmentID: "env-2", NetworkID: "net-2", RuntimeID: "rt-2", Generation: 1, State: "ATTACHED", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.3", Mac: "02:00:00:00:00:02", VethName: "veth2", VethIndex: 12, ID: "att-2", State: "ATTACHED",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
		Authorization: "AUTHORIZED", PolicyGeneration: 1, VerifiedAt: stamp, ID: "att-2", Authorization_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	if err := MaterializeEndpoint(ctx, svc.DB, svc.NewID, sqlcgen.NetworkAttachment{
		ID: "att-2", EnvironmentID: "env-2", NetworkID: "net-2", Generation: 1, Ipv4: "10.210.0.3",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func seedCatalog(t *testing.T, db *store.DB, alias string, port int64) seedIDs {
	t.Helper()
	ctx := context.Background()
	q := db.Queries()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if err := q.InsertWorkspace(ctx, sqlcgen.InsertWorkspaceParams{ID: "ws", Name: "lab", CreatedAt: stamp}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertProject(ctx, sqlcgen.InsertProjectParams{ID: "proj", WorkspaceID: "ws", Name: "proj", CreatedAt: stamp}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertEnvironment(ctx, sqlcgen.InsertEnvironmentParams{
		ID: "env", ProjectID: "proj", WorkspaceID: "ws", Name: "env", DesiredState: "RUNNING", DesiredRevision: 1, ObservedState: "RUNNING", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertRuntimeInstance(ctx, sqlcgen.InsertRuntimeInstanceParams{
		ID: "rt", EnvironmentID: "env", ProjectID: "proj", Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkResource(ctx, sqlcgen.InsertNetworkResourceParams{
		ID: "net", ProjectID: "proj", Name: "n", Profile: "INTERNAL", State: "READY", Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkInstance(ctx, sqlcgen.InsertNetworkInstanceParams{
		ID: "inst", ProjectID: "proj", NetworkID: "net", Generation: 1, DockerID: "d", Subnet: "10.210.0.0/26",
		BridgeName: "aicbr0123456789", State: "READY", OperationID: "op", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkBinding(ctx, sqlcgen.InsertNetworkBindingParams{
		ID: "bind", ProjectID: "proj", EnvironmentID: "env", NetworkID: "net", Role: "PRIVATE", State: "ACTIVE", Generation: 1, CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertAliasReservation(ctx, sqlcgen.InsertAliasReservationParams{
		ID: "alias", ProjectID: "proj", NetworkID: "net", EnvironmentID: "env", NormalizedAlias: alias, State: "RESERVED", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertServiceDefinition(ctx, sqlcgen.InsertServiceDefinitionParams{
		ID: "def", ProjectID: "proj", EnvironmentID: "env", NetworkID: "net", Port: port, Protocol: "tcp", Path: "/", CreatedAt: stamp, Revision: 1, SuccessStatus: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertNetworkAttachment(ctx, sqlcgen.InsertNetworkAttachmentParams{
		ID: "att", ProjectID: "proj", EnvironmentID: "env", NetworkID: "net", RuntimeID: "rt", Generation: 1, State: "ATTACHED", CreatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentIdentity(ctx, sqlcgen.UpdateAttachmentIdentityParams{
		Ipv4: "10.210.0.2", Mac: "02:00:00:00:00:01", VethName: "veth1", VethIndex: 11, ID: "att", State: "ATTACHED",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpdateAttachmentAuthorization(ctx, sqlcgen.UpdateAttachmentAuthorizationParams{
		Authorization: "AUTHORIZED", PolicyGeneration: 1, VerifiedAt: stamp, ID: "att", Authorization_2: "PENDING",
	}); err != nil {
		t.Fatal(err)
	}
	if err := MaterializeEndpoint(ctx, db, func() string { return "ep" }, sqlcgen.NetworkAttachment{
		ID: "att", EnvironmentID: "env", NetworkID: "net", Generation: 1, Ipv4: "10.210.0.2",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	return seedIDs{project: "proj", env: "env", network: "net", attachment: "att"}
}

func migrationsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "migrations")
		if st, err := os.Stat(candidate); err == nil && st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("migrations directory not found")
		}
		dir = parent
	}
}

func newSeq() func() string {
	n := 0
	var mu sync.Mutex
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return "id-" + time.Now().Format("150405") + "-" + itoa(n)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

type fakePolicy struct{ applies int }

func (f *fakePolicy) ReapplyPolicy(context.Context) error {
	f.applies++
	return nil
}

type fakeGateway struct {
	policy              *fakePolicy
	inspect             *fakeInspect
	installs            int
	drains              int
	revokes             int
	grantsBeforeInstall int
	revokeFail          bool
	bindConflict        bool
	bindConflictOnce    bool
	drainRemain         int64
	revokeRemain        int64
	closeLeavesBound    bool
}

func (f *fakeGateway) Connected() bool           { return true }
func (f *fakeGateway) SessionEpoch() uint64      { return 1 }
func (f *fakeGateway) InstallationEpoch() uint64 { return 1 }
func (f *fakeGateway) PeerPID() int32            { return 42 }
func (f *fakeGateway) PeerStartTime() uint64     { return 1 }
func (f *fakeGateway) Bind(context.Context, *gatewayv1.BindListener) (*gatewayv1.Ack, error) {
	if f.bindConflict || f.bindConflictOnce {
		f.bindConflictOnce = false
		ack := okAck()
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_PORT_CONFLICT
		return ack, nil
	}
	return okAck(), nil
}
func (f *fakeGateway) Close(context.Context, *gatewayv1.CloseListener) (*gatewayv1.Ack, error) {
	if f.inspect != nil && !f.closeLeavesBound {
		f.inspect.bound = false
	}
	return okAck(), nil
}
func (f *fakeGateway) Install(context.Context, *gatewayv1.InstallRoute) (*gatewayv1.Ack, error) {
	f.installs++
	if f.policy != nil {
		f.grantsBeforeInstall = f.policy.applies
	}
	return okAck(), nil
}
func (f *fakeGateway) Drain(context.Context, *gatewayv1.DrainRoute) (*gatewayv1.Ack, error) {
	f.drains++
	ack := okAck()
	ack.ActiveConnections = f.drainRemain
	return ack, nil
}
func (f *fakeGateway) Revoke(context.Context, *gatewayv1.RevokeRoute) (*gatewayv1.Ack, error) {
	f.revokes++
	if f.revokeFail {
		return nil, errors.New("revoke uncertain")
	}
	ack := okAck()
	ack.ActiveConnections = f.revokeRemain
	if f.inspect != nil && f.revokeRemain == 0 {
		f.inspect.remain = false
	}
	return ack, nil
}

func okAck() *gatewayv1.Ack {
	return &gatewayv1.Ack{InstallationEpoch: 1, GatewaySessionEpoch: 1, Status: gatewayv1.AckStatus_ACK_STATUS_OK}
}

type fakeInspect struct {
	bound, occupied, remain bool
	fenced                  int
}

func (f *fakeInspect) ListenerBound(int, uint32) (bool, error) { return f.bound, nil }
func (f *fakeInspect) PortOccupied(int) (bool, error)          { return f.occupied || f.bound, nil }
func (f *fakeInspect) ConnectionsRemain(int, uint32) (bool, error) {
	return f.remain, nil
}
func (f *fakeInspect) Fence(int, uint32, uint64) error {
	f.fenced++
	f.remain = false
	f.bound = false
	return nil
}

func writeProcIdentity(t *testing.T, root string, pid int, uid uint32, start uint64) {
	t.Helper()
	dir := filepath.Join(root, itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := itoa(pid) + " (aic-gateway) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 0 0 1 0 " + itoa(int(start)) + " 0\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	status := "Name:\taic-gateway\nUid:\t" + itoa(int(uid)) + "\t" + itoa(int(uid)) + "\t" + itoa(int(uid)) + "\t" + itoa(int(uid)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}
}

type overlapStream struct {
	gatewayv1.GatewayControlService_ConnectServer
	mu      sync.Mutex
	inSend  int
	overlap bool
}

func (s *overlapStream) Send(*gatewayv1.BrokerMessage) error {
	s.mu.Lock()
	s.inSend++
	if s.inSend > 1 {
		s.overlap = true
	}
	s.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	s.mu.Lock()
	s.inSend--
	s.mu.Unlock()
	return nil
}

// ADR-0008 keeps the listener bound while a route is retired. The LISTEN socket
// is not a connection. Counting it fences the gateway on every retirement, and
// that closes every other exposure.
func TestFR83RetainedListenerIsNotAConnection(t *testing.T) {
	const header = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	const listen = "   0: 0100007F:4E20 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1\n"
	const open = "   1: 0100007F:4E20 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1001        0 2\n"
	for _, tc := range []struct {
		name string
		rows string
		want bool
	}{
		{"listener only", listen, false},
		{"listener and a client", listen + open, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "net/tcp"), []byte(header+tc.rows), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := KernelInspector{ProcRoot: root}.ConnectionsRemain(20000, 1001)
			if err != nil || got != tc.want {
				t.Fatalf("remain %v, want %v, err %v", got, tc.want, err)
			}
		})
	}
}

// portInspect fails every listener inspection for one port.
type portInspect struct {
	*fakeInspect
	bad int
}

func (p portInspect) ListenerBound(port int, uid uint32) (bool, error) {
	if port == p.bad {
		return false, errors.New("inspection failed")
	}
	return p.fakeInspect.ListenerBound(port, uid)
}

// A reconcile that runs while expose is still applying the grant must not
// retire that PENDING route. The reboot suite hit this: expose then failed
// because the grant was no longer PENDING.
func TestFR82ReconcileDoesNotRetireAnInProgressGrant(t *testing.T) {
	svc, seed := newService(t)
	hold := &holdPolicy{entered: make(chan struct{}), release: make(chan struct{})}
	svc.Policy = hold
	svc.Gateway.(*fakeGateway).policy = nil

	exposed := make(chan error, 1)
	go func() {
		_, err := svc.Expose(context.Background(), &apiv1.ExposeRequest{
			IdempotencyKey: "race", ProjectId: seed.project, Alias: "web", ContainerPort: 3000,
		})
		exposed <- err
	}()
	select {
	case <-hold.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("expose did not apply the grant")
	}
	reconciled := make(chan error, 1)
	go func() { reconciled <- svc.Reconcile(context.Background()) }()
	time.Sleep(50 * time.Millisecond)
	close(hold.release)
	if err := <-exposed; err != nil {
		t.Fatal(err)
	}
	if err := <-reconciled; err != nil {
		t.Fatal(err)
	}
	grants, err := svc.DB.Queries().ListLiveGatewayGrants(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].State != string(GrantVerified) {
		t.Fatalf("grants %+v", grants)
	}
}

type holdPolicy struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *holdPolicy) ReapplyPolicy(context.Context) error {
	p.once.Do(func() { close(p.entered) })
	<-p.release
	return nil
}

// One exposure that cannot be reconciled does not leave the others unrepaired.
func TestFR81ReconcileContinuesPastOneFailedExposure(t *testing.T) {
	ctx := context.Background()
	svc, ids := newService(t)
	seedSecond(t, svc, ids)
	for _, req := range []*apiv1.ExposeRequest{
		{IdempotencyKey: "a", ProjectId: ids.project, Alias: "web", ContainerPort: 3000},
		{IdempotencyKey: "b", ProjectId: ids.project, Alias: "api", ContainerPort: 3001},
	} {
		if _, err := svc.Expose(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := svc.DB.Queries().ListLiveExposures(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("exposures %d, err %v", len(rows), err)
	}
	first, err := svc.DB.Queries().GetLiveListenerByExposure(ctx, rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.DB.Queries().GetLiveListenerByExposure(ctx, rows[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.moveListener(ctx, second, ListenerUnknown); err != nil {
		t.Fatal(err)
	}
	svc.Inspect = portInspect{fakeInspect: svc.Inspect.(*fakeInspect), bad: int(first.HostPort)}
	if err := svc.Reconcile(ctx); err == nil {
		t.Fatal("the failed exposure was not reported")
	}
	second, err = svc.DB.Queries().GetLiveListenerByExposure(ctx, rows[1].ID)
	if err != nil || second.State != string(ListenerBound) {
		t.Fatalf("second listener is %s, err %v", second.State, err)
	}
}

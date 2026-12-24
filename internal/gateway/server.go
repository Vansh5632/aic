package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	gatewayv1 "github.com/vansh5632/aic/gen/go/gateway/v1"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// Server is the broker side of the gateway control stream.
type Server struct {
	gatewayv1.UnimplementedGatewayControlServiceServer
	DB     *store.DB
	Config Config
	Now    func() time.Time
	NewID  func() string
	// OnConnect runs after a Hello is accepted. It must not run on the
	// stream goroutine: recovery sends commands that wait for acknowledgements
	// delivered by that same stream.
	OnConnect func()

	mu        sync.Mutex
	sendMu    sync.Mutex
	stream    gatewayv1.GatewayControlService_ConnectServer
	epoch     uint64
	install   uint64
	peerPID   int32
	peerStart uint64
	pending   map[string]chan *gatewayv1.Ack
}

func (s *Server) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Connect accepts one gateway session. A newer Hello fences the previous stream.
func (s *Server) Connect(stream gatewayv1.GatewayControlService_ConnectServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil || hello.GetGatewayInstanceId() == "" {
		return fmt.Errorf("gateway hello is required")
	}
	p, ok := peer.FromContext(stream.Context())
	if !ok {
		return fmt.Errorf("gateway peer is missing")
	}
	cred, ok := PeerFromAuth(p.AuthInfo)
	if !ok {
		return fmt.Errorf("gateway peer credentials are missing")
	}
	start, err := readProcessStartTime("/proc", int(cred.PID))
	if err != nil {
		return fmt.Errorf("gateway start time: %w", err)
	}
	install, epoch, err := s.acceptHello(stream.Context(), hello.GetGatewayInstanceId(), cred.PID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	previous := s.stream
	s.stream = stream
	s.epoch = epoch
	s.install = install
	s.peerPID = cred.PID
	s.peerStart = start
	if s.pending == nil {
		s.pending = map[string]chan *gatewayv1.Ack{}
	}
	s.mu.Unlock()
	if previous != nil {
		_ = s.sendStream(previous, &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_Superseded{Superseded: &gatewayv1.Superseded{}}})
	}
	if err := s.sendStream(stream, &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_HelloReply{HelloReply: &gatewayv1.HelloReply{
		SessionId: s.NewID(), InstallationEpoch: install, GatewaySessionEpoch: epoch,
		ConnectTimeoutMs: s.Config.ConnectTimeout.Milliseconds(), IdleTimeoutMs: s.Config.IdleTimeout.Milliseconds(),
		BufferBytes: int64(s.Config.BufferBytes), GrantLeaseMs: s.Config.GrantLease.Milliseconds(),
	}}}); err != nil {
		return err
	}
	if s.OnConnect != nil {
		go s.OnConnect()
	}
	defer s.drop(stream, epoch)
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if ack := msg.GetAck(); ack != nil {
			s.deliver(ack)
		}
	}
}

func (s *Server) acceptHello(ctx context.Context, instanceID string, pid int32) (uint64, uint64, error) {
	var install, epoch uint64
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		state, err := q.GetInstallationState(ctx)
		if err != nil {
			return err
		}
		install = uint64(state.InstallationEpoch)
		stamp := s.now().UTC().Format(time.RFC3339Nano)
		current, err := q.GetGatewaySession(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			epoch = 1
			return q.InsertGatewaySession(ctx, sqlcgen.InsertGatewaySessionParams{
				SessionEpoch: 1, GatewayInstanceID: instanceID, PeerPid: int64(pid), Connected: 1, UpdatedAt: stamp,
			})
		}
		if err != nil {
			return err
		}
		epoch = uint64(current.SessionEpoch + 1)
		rows, err := q.ReplaceGatewaySession(ctx, sqlcgen.ReplaceGatewaySessionParams{
			SessionEpoch: int64(epoch), GatewayInstanceID: instanceID, PeerPid: int64(pid), UpdatedAt: stamp, SessionEpoch_2: current.SessionEpoch,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return fmt.Errorf("gateway session epoch was not advanced")
		}
		return nil
	})
	return install, epoch, err
}

func (s *Server) drop(stream gatewayv1.GatewayControlService_ConnectServer, epoch uint64) {
	s.mu.Lock()
	if s.stream == stream {
		s.stream = nil
	}
	s.mu.Unlock()
	_, _ = s.DB.Queries().DisconnectGatewaySession(context.Background(), sqlcgen.DisconnectGatewaySessionParams{
		UpdatedAt: s.now().UTC().Format(time.RFC3339Nano), SessionEpoch: int64(epoch),
	})
}

func (s *Server) deliver(ack *gatewayv1.Ack) {
	s.mu.Lock()
	ch := s.pending[ack.GetRequestId()]
	s.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- ack:
	default:
	}
}

// Connected reports whether a gateway stream is live.
func (s *Server) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stream != nil
}

// SessionEpoch is the current gateway session.
func (s *Server) SessionEpoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// InstallationEpoch is the current installation.
func (s *Server) InstallationEpoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.install
}

// PeerPID is the authenticated gateway process.
func (s *Server) PeerPID() int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peerPID
}

// PeerStartTime is the authenticated gateway process start time.
func (s *Server) PeerStartTime() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peerStart
}

func (s *Server) sendStream(stream gatewayv1.GatewayControlService_ConnectServer, msg *gatewayv1.BrokerMessage) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return stream.Send(msg)
}

func (s *Server) send(ctx context.Context, requestID string, msg *gatewayv1.BrokerMessage) (*gatewayv1.Ack, error) {
	s.mu.Lock()
	stream := s.stream
	epoch := s.epoch
	install := s.install
	if stream == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("gateway is not connected")
	}
	ch := make(chan *gatewayv1.Ack, 1)
	s.pending[requestID] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, requestID)
		s.mu.Unlock()
	}()
	if err := s.sendStream(stream, msg); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case ack := <-ch:
		if ack.GetGatewaySessionEpoch() != epoch || ack.GetInstallationEpoch() != install {
			return nil, fmt.Errorf("stale gateway acknowledgement")
		}
		return ack, nil
	}
}

// Bind asks the gateway to retain one loopback listener.
func (s *Server) Bind(ctx context.Context, req *gatewayv1.BindListener) (*gatewayv1.Ack, error) {
	return s.send(ctx, req.GetRequestId(), &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_BindListener{BindListener: req}})
}

// Close asks the gateway to release one listener.
func (s *Server) Close(ctx context.Context, req *gatewayv1.CloseListener) (*gatewayv1.Ack, error) {
	return s.send(ctx, req.GetRequestId(), &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_CloseListener{CloseListener: req}})
}

// Install asks the gateway to authorize one route.
func (s *Server) Install(ctx context.Context, req *gatewayv1.InstallRoute) (*gatewayv1.Ack, error) {
	return s.send(ctx, req.GetRequestId(), &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_InstallRoute{InstallRoute: req}})
}

// Drain asks the gateway to stop new forwards.
func (s *Server) Drain(ctx context.Context, req *gatewayv1.DrainRoute) (*gatewayv1.Ack, error) {
	return s.send(ctx, req.GetRequestId(), &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_DrainRoute{DrainRoute: req}})
}

// Revoke asks the gateway to force-close one route.
func (s *Server) Revoke(ctx context.Context, req *gatewayv1.RevokeRoute) (*gatewayv1.Ack, error) {
	return s.send(ctx, req.GetRequestId(), &gatewayv1.BrokerMessage{Body: &gatewayv1.BrokerMessage_RevokeRoute{RevokeRoute: req}})
}

// GRPCServer returns a Unix-socket server that requires the gateway user.
func GRPCServer(uid uint32, svc gatewayv1.GatewayControlServiceServer) *grpc.Server {
	srv := grpc.NewServer(grpc.Creds(PeerCreds{UID: uid}))
	gatewayv1.RegisterGatewayControlServiceServer(srv, svc)
	return srv
}

var _ credentials.TransportCredentials = PeerCreds{}

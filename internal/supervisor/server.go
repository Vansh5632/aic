package supervisor

import (
	"context"
	"crypto/x509"
	"errors"
	"sync"

	supervisorv1 "github.com/vansh5632/aic/gen/go/supervisor/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// ErrRejected is an identity or certificate refusal.
var ErrRejected = errors.New("registration rejected")

// ErrStale is a report from a session that is no longer authoritative.
var ErrStale = errors.New("stale supervisor session")

// Claim is the registration a verified certificate presented.
type Claim struct {
	EnvironmentID        string
	RuntimeID            string
	Generation           int64
	SupervisorInstanceID string
	Serial               string
}

// Grant is the session the daemon assigned.
type Grant struct {
	SessionID string
	Epoch     uint64
}

// Registrar stores the supervisor session. The server does not open SQLite.
type Registrar interface {
	Register(ctx context.Context, claim Claim) (Grant, error)
	Report(ctx context.Context, runtimeID string, epoch uint64) error
	Disconnect(ctx context.Context, runtimeID string, epoch uint64) error
}

// Server accepts one bidirectional stream per sidecar.
type Server struct {
	supervisorv1.UnimplementedSupervisorServer
	registrar Registrar
	mu        sync.Mutex
	live      map[string]liveStream
}

type liveStream struct {
	epoch uint64
	send  func(*supervisorv1.DaemonMessage) error
}

// NewServer returns the reverse gRPC handler.
func NewServer(registrar Registrar) *Server {
	return &Server{registrar: registrar, live: map[string]liveStream{}}
}

// Connect reads registration, then reports, until the stream ends.
func (s *Server) Connect(stream grpc.BidiStreamingServer[supervisorv1.SidecarMessage, supervisorv1.DaemonMessage]) error {
	cert, err := peerCert(stream.Context())
	if err != nil {
		return err
	}
	msg, err := stream.Recv()
	if err != nil {
		return err
	}
	reg := msg.GetRegister()
	if reg == nil {
		return stream.Send(rejected())
	}
	runtimeID, generation, ok := RuntimeIdentity(cert)
	if !ok || runtimeID != reg.GetRuntimeInstanceId() || generation != reg.GetRuntimeGeneration() || reg.GetProtocolVersion() != ProtocolVersion {
		return stream.Send(rejected())
	}
	grant, err := s.registrar.Register(stream.Context(), Claim{
		EnvironmentID: reg.GetEnvironmentId(), RuntimeID: reg.GetRuntimeInstanceId(),
		Generation: reg.GetRuntimeGeneration(), SupervisorInstanceID: reg.GetSupervisorInstanceId(),
		Serial: cert.SerialNumber.Text(16),
	})
	if err != nil {
		return stream.Send(rejected())
	}
	s.replace(reg.GetRuntimeInstanceId(), grant.Epoch, stream.Send)
	defer s.clear(reg.GetRuntimeInstanceId(), grant.Epoch)
	defer s.registrar.Disconnect(context.Background(), reg.GetRuntimeInstanceId(), grant.Epoch)
	if err := stream.Send(&supervisorv1.DaemonMessage{Body: &supervisorv1.DaemonMessage_RegisterReply{RegisterReply: &supervisorv1.RegisterReply{
		SessionId: grant.SessionID, Epoch: grant.Epoch,
	}}}); err != nil {
		return err
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		report := msg.GetReport()
		if report == nil || report.GetEpoch() != grant.Epoch {
			_ = stream.Send(stale())
			continue
		}
		if err := s.registrar.Report(stream.Context(), reg.GetRuntimeInstanceId(), report.GetEpoch()); err != nil {
			if errors.Is(err, ErrStale) {
				_ = stream.Send(stale())
				continue
			}
			return stream.Send(rejected())
		}
	}
}

func (s *Server) replace(runtimeID string, epoch uint64, send func(*supervisorv1.DaemonMessage) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.live[runtimeID]; ok && old.epoch != epoch {
		_ = old.send(&supervisorv1.DaemonMessage{Body: &supervisorv1.DaemonMessage_Superseded{Superseded: &supervisorv1.Superseded{}}})
	}
	s.live[runtimeID] = liveStream{epoch: epoch, send: send}
}

func (s *Server) clear(runtimeID string, epoch uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.live[runtimeID]; ok && current.epoch == epoch {
		delete(s.live, runtimeID)
	}
}

func peerCert(ctx context.Context) (*x509.Certificate, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, ErrRejected
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.PeerCertificates) == 0 {
		return nil, ErrRejected
	}
	return tlsInfo.State.PeerCertificates[0], nil
}

func rejected() *supervisorv1.DaemonMessage {
	return &supervisorv1.DaemonMessage{Body: &supervisorv1.DaemonMessage_Error{Error: &supervisorv1.Error{Code: supervisorv1.ErrorCode_ERROR_CODE_REJECTED}}}
}

func stale() *supervisorv1.DaemonMessage {
	return &supervisorv1.DaemonMessage{Body: &supervisorv1.DaemonMessage_Error{Error: &supervisorv1.Error{Code: supervisorv1.ErrorCode_ERROR_CODE_STALE_SESSION}}}
}

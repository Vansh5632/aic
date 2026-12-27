package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"sync"
	"time"

	gatewayv1 "github.com/vansh5632/aic/gen/go/gateway/v1"
	"google.golang.org/grpc"
)

type session struct {
	installEpoch uint64
	epoch        uint64
	connect      time.Duration
	idle         time.Duration
	buffer       int
	lease        time.Duration

	mu        sync.Mutex
	listeners map[string]*retained
	routes    map[string]*route
}

func holdSession(ctx context.Context, conn *grpc.ClientConn, connectTimeout, idleTimeout time.Duration, bufferBytes int) error {
	client := gatewayv1.NewGatewayControlServiceClient(conn)
	stream, err := client.Connect(ctx)
	if err != nil {
		return err
	}
	instance, err := newInstanceID()
	if err != nil {
		return err
	}
	if err := stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Hello{Hello: &gatewayv1.Hello{
		GatewayInstanceId: instance, ProtocolVersion: 1,
	}}}); err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	reply := first.GetHelloReply()
	if reply == nil || reply.GetGatewaySessionEpoch() == 0 || reply.GetInstallationEpoch() == 0 {
		return fmt.Errorf("gateway hello reply is missing")
	}
	sess := &session{
		installEpoch: reply.GetInstallationEpoch(), epoch: reply.GetGatewaySessionEpoch(),
		connect: connectTimeout, idle: idleTimeout, buffer: bufferBytes, lease: time.Duration(reply.GetGrantLeaseMs()) * time.Millisecond,
		listeners: map[string]*retained{}, routes: map[string]*route{},
	}
	if reply.GetConnectTimeoutMs() > 0 {
		sess.connect = time.Duration(reply.GetConnectTimeoutMs()) * time.Millisecond
	}
	if reply.GetIdleTimeoutMs() > 0 {
		sess.idle = time.Duration(reply.GetIdleTimeoutMs()) * time.Millisecond
	}
	if reply.GetBufferBytes() > 0 {
		sess.buffer = int(reply.GetBufferBytes())
	}
	defer sess.closeAll()
	errCh := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				errCh <- err
				return
			}
			if err := sess.handle(ctx, stream, msg); err != nil {
				errCh <- err
				return
			}
		}
	}()
	ticker := time.NewTicker(sess.lease / 2)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errCh:
			return err
		case <-ticker.C:
			// A live broker stream renews the lease. Stream loss closes every
			// route in closeAll. The lease still bounds a route that is no
			// longer accepting.
			sess.renewLeases()
			sess.expireLeases()
		}
	}
}

func (s *session) handle(ctx context.Context, stream gatewayv1.GatewayControlService_ConnectClient, msg *gatewayv1.BrokerMessage) error {
	switch body := msg.GetBody().(type) {
	case *gatewayv1.BrokerMessage_Superseded:
		return fmt.Errorf("gateway session was superseded")
	case *gatewayv1.BrokerMessage_Error:
		return fmt.Errorf("gateway command rejected")
	case *gatewayv1.BrokerMessage_BindListener:
		return s.bind(stream, body.BindListener)
	case *gatewayv1.BrokerMessage_CloseListener:
		return s.closeListener(stream, body.CloseListener)
	case *gatewayv1.BrokerMessage_InstallRoute:
		return s.install(ctx, stream, body.InstallRoute)
	case *gatewayv1.BrokerMessage_DrainRoute:
		return s.drain(stream, body.DrainRoute)
	case *gatewayv1.BrokerMessage_RevokeRoute:
		return s.revoke(stream, body.RevokeRoute)
	default:
		return nil
	}
}

func (s *session) stale(install, epoch uint64) bool {
	return install != s.installEpoch || epoch != s.epoch
}

func (s *session) bind(stream gatewayv1.GatewayControlService_ConnectClient, req *gatewayv1.BindListener) error {
	ack := s.ack(req.GetRequestId(), req.GetOperationId())
	if s.stale(req.GetInstallationEpoch(), req.GetGatewaySessionEpoch()) {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		ack.Detail = "stale session"
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	if req.GetBindAddr() != "127.0.0.1" {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		ack.Detail = "bind address is not loopback"
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	s.mu.Lock()
	if existing, ok := s.listeners[req.GetReservationId()]; ok {
		s.mu.Unlock()
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
		ack.HostPort = int64(existing.port)
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	s.mu.Unlock()
	ln, err := bindLoopback(int(req.GetHostPort()))
	if err != nil {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_PORT_CONFLICT
		ack.Detail = err.Error()
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	item := &retained{reservationID: req.GetReservationId(), exposureID: req.GetExposureId(), port: int(req.GetHostPort()), ln: ln}
	s.mu.Lock()
	s.listeners[req.GetReservationId()] = item
	s.mu.Unlock()
	go s.serve(item)
	ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
	ack.HostPort = req.GetHostPort()
	return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
}

func (s *session) serve(item *retained) {
	for {
		conn, err := item.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		var current *route
		for _, candidate := range s.routes {
			if candidate.port == item.port && candidate.accepting && time.Now().Before(candidate.leaseUntil) {
				current = candidate
				break
			}
		}
		s.mu.Unlock()
		if current == nil {
			_ = conn.Close()
			continue
		}
		go forward(context.Background(), conn, current.upstream, s.connect, s.idle, s.buffer, current)
	}
}

func (s *session) closeListener(stream gatewayv1.GatewayControlService_ConnectClient, req *gatewayv1.CloseListener) error {
	ack := s.ack(req.GetRequestId(), req.GetOperationId())
	if s.stale(req.GetInstallationEpoch(), req.GetGatewaySessionEpoch()) {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	s.mu.Lock()
	item := s.listeners[req.GetReservationId()]
	delete(s.listeners, req.GetReservationId())
	s.mu.Unlock()
	if item != nil {
		_ = item.ln.Close()
	}
	ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
	return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
}

func (s *session) install(ctx context.Context, stream gatewayv1.GatewayControlService_ConnectClient, req *gatewayv1.InstallRoute) error {
	ack := s.ack(req.GetRequestId(), req.GetOperationId())
	if s.stale(req.GetInstallationEpoch(), req.GetGatewaySessionEpoch()) {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		ack.Detail = "stale session"
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	if req.GetUpstreamIpv4() == "" || req.GetUpstreamPort() <= 0 {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	lease := s.lease
	if req.GetLeaseMs() > 0 {
		lease = time.Duration(req.GetLeaseMs()) * time.Millisecond
	}
	item := &route{
		id: req.GetRouteId(), exposureID: req.GetExposureId(), port: int(req.GetHostPort()),
		upstream:   net.JoinHostPort(req.GetUpstreamIpv4(), fmt.Sprintf("%d", req.GetUpstreamPort())),
		leaseUntil: time.Now().Add(lease), accepting: true, conns: map[net.Conn]struct{}{},
	}
	s.mu.Lock()
	s.routes[req.GetRouteId()] = item
	s.mu.Unlock()
	ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
	_ = ctx
	return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
}

func (s *session) drain(stream gatewayv1.GatewayControlService_ConnectClient, req *gatewayv1.DrainRoute) error {
	ack := s.ack(req.GetRequestId(), req.GetOperationId())
	if s.stale(req.GetInstallationEpoch(), req.GetGatewaySessionEpoch()) {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	s.mu.Lock()
	item := s.routes[req.GetRouteId()]
	s.mu.Unlock()
	if item != nil {
		item.mu.Lock()
		item.accepting = false
		item.mu.Unlock()
		deadline := time.Now().Add(time.Duration(req.GetDrainDeadlineMs()) * time.Millisecond)
		for time.Now().Before(deadline) {
			conns, dials, _ := item.snapshot()
			if conns == 0 && dials == 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		conns, dials, _ := item.snapshot()
		if conns > 0 || dials > 0 {
			closeRoute(item)
			remain := time.Until(deadline)
			if remain < 0 {
				remain = s.connect
			}
			conns, dials = waitRouteEmpty(item, remain)
		}
		ack.ActiveConnections = int64(conns)
		ack.InFlightDials = int64(dials)
	}
	ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
	return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
}

func (s *session) revoke(stream gatewayv1.GatewayControlService_ConnectClient, req *gatewayv1.RevokeRoute) error {
	ack := s.ack(req.GetRequestId(), req.GetOperationId())
	if s.stale(req.GetInstallationEpoch(), req.GetGatewaySessionEpoch()) {
		ack.Status = gatewayv1.AckStatus_ACK_STATUS_FAILED
		return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
	}
	s.mu.Lock()
	item := s.routes[req.GetRouteId()]
	delete(s.routes, req.GetRouteId())
	s.mu.Unlock()
	if item != nil {
		closeRoute(item)
		conns, dials := waitRouteEmpty(item, s.connect)
		ack.ActiveConnections = int64(conns)
		ack.InFlightDials = int64(dials)
	}
	ack.Status = gatewayv1.AckStatus_ACK_STATUS_OK
	return stream.Send(&gatewayv1.GatewayMessage{Body: &gatewayv1.GatewayMessage_Ack{Ack: ack}})
}

func (s *session) renewLeases() {
	s.mu.Lock()
	defer s.mu.Unlock()
	until := time.Now().Add(s.lease)
	for _, item := range s.routes {
		item.mu.Lock()
		accepting := item.accepting
		item.mu.Unlock()
		if accepting {
			item.leaseUntil = until
		}
	}
}

func (s *session) expireLeases() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, item := range s.routes {
		if now.After(item.leaseUntil) {
			closeRoute(item)
			delete(s.routes, id)
		}
	}
}

func (s *session) closeAll() {
	s.mu.Lock()
	listeners := s.listeners
	routes := s.routes
	s.listeners = map[string]*retained{}
	s.routes = map[string]*route{}
	s.mu.Unlock()
	for _, item := range listeners {
		_ = item.ln.Close()
	}
	for _, item := range routes {
		closeRoute(item)
	}
}

func (s *session) ack(requestID, operationID string) *gatewayv1.Ack {
	return &gatewayv1.Ack{
		RequestId: requestID, OperationId: operationID,
		InstallationEpoch: s.installEpoch, GatewaySessionEpoch: s.epoch,
	}
}

func newInstanceID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

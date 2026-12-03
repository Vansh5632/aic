package launcherclient

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"sync"

	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
	"google.golang.org/protobuf/proto"
)

// StatusError is a launcher Error frame.
type StatusError struct {
	Code    launcherv1.ErrorCode
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code.String(), e.Message)
}

// Session is one attached control stream. The caller supplies the bytes.
type Session struct {
	w io.Writer

	mu          sync.Mutex
	pending     map[string]chan *launcherv1.LauncherFrame
	epoch       uint64
	instance    InstanceID
	hasInstance bool
	closed      chan struct{}
	readErr     error

	events chan *launcherv1.AttemptEvent
}

// New starts a read loop on r and writes frames to w.
func New(r io.Reader, w io.Writer) *Session {
	s := &Session{
		w:       w,
		pending: make(map[string]chan *launcherv1.LauncherFrame),
		closed:  make(chan struct{}),
		events:  make(chan *launcherv1.AttemptEvent, EventQueueCapacity),
	}
	go s.readLoop(r)
	return s
}

// Events is the bounded stream of attempt observations. A full buffer drops
// the oldest unread event so a reply cannot wait behind it.
func (s *Session) Events() <-chan *launcherv1.AttemptEvent {
	return s.events
}

// InstanceID is the canonical hex form, or empty until Hello returns a valid id.
func (s *Session) InstanceID() string {
	observed, ok := s.ObservedInstance()
	if !ok {
		return ""
	}
	return observed.String()
}

// ObservedInstance is the parsed launcher id from the last Hello.
func (s *Session) ObservedInstance() (InstanceID, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instance, s.hasInstance
}

// Epoch is the epoch installed by the last successful Hello.
func (s *Session) Epoch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// Hello installs epoch. A zero epoch is rejected by the launcher.
func (s *Session) Hello(ctx context.Context, epoch uint64) (*launcherv1.HelloReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: epoch,
		Body: &launcherv1.ClientFrame_Hello{Hello: &launcherv1.Hello{
			ProtocolVersion: ProtocolVersion,
		}},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetHelloReply()
	if reply == nil {
		return nil, fmt.Errorf("hello response was %T", frame.GetBody())
	}
	id, err := ParseInstanceID(frame.GetLauncherInstanceId())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.epoch = reply.GetCurrentEpoch()
	s.instance = id
	s.hasInstance = true
	s.mu.Unlock()
	return reply, nil
}

// LaunchIfUnchanged sends Launch only when stored is absent or equal to the Hello id.
// A different id returns ErrInstanceChanged and writes nothing.
func (s *Session) LaunchIfUnchanged(ctx context.Context, hasStored bool, stored InstanceID, requestID string, launch *launcherv1.Launch) (*launcherv1.LaunchReply, error) {
	observed, ok := s.ObservedInstance()
	if !ok {
		return nil, fmt.Errorf("launcher instance id is missing")
	}
	if err := RejectChanged(hasStored, stored, observed); err != nil {
		return nil, err
	}
	return s.Launch(ctx, requestID, launch)
}

// Launch sends one launch.
func (s *Session) Launch(ctx context.Context, requestID string, launch *launcherv1.Launch) (*launcherv1.LaunchReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: s.Epoch(),
		RequestId:    requestID,
		Body:         &launcherv1.ClientFrame_Launch{Launch: launch},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetLaunchReply()
	if reply == nil {
		return nil, fmt.Errorf("launch response was %T", frame.GetBody())
	}
	return reply, nil
}

// Inspect reads the attempt the launcher remembers.
func (s *Session) Inspect(ctx context.Context, requestID, attemptID string) (*launcherv1.InspectReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: s.Epoch(),
		RequestId:    requestID,
		Body:         &launcherv1.ClientFrame_Inspect{Inspect: &launcherv1.Inspect{AttemptId: attemptID}},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetInspectReply()
	if reply == nil {
		return nil, fmt.Errorf("inspect response was %T", frame.GetBody())
	}
	return reply, nil
}

// ReadLog returns one bounded slice of an attempt log.
func (s *Session) ReadLog(ctx context.Context, requestID, attemptID string, offset, maxBytes uint64) (*launcherv1.ReadLogReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: s.Epoch(),
		RequestId:    requestID,
		Body: &launcherv1.ClientFrame_ReadLog{ReadLog: &launcherv1.ReadLog{
			AttemptId: attemptID,
			Offset:    offset,
			MaxBytes:  maxBytes,
		}},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetReadLogReply()
	if reply == nil {
		return nil, fmt.Errorf("read log response was %T", frame.GetBody())
	}
	return reply, nil
}

// Cancel signals an attempt. graceMS is the caller-supplied grace period.
func (s *Session) Cancel(ctx context.Context, requestID, attemptID string, graceMS uint64) (*launcherv1.CancelReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: s.Epoch(),
		RequestId:    requestID,
		Body: &launcherv1.ClientFrame_Cancel{Cancel: &launcherv1.Cancel{
			AttemptId: attemptID,
			GraceMs:   graceMS,
		}},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetCancelReply()
	if reply == nil {
		return nil, fmt.Errorf("cancel response was %T", frame.GetBody())
	}
	return reply, nil
}

// Shutdown closes admission.
func (s *Session) Shutdown(ctx context.Context, requestID string) (*launcherv1.ShutdownReply, error) {
	frame, err := s.roundTrip(ctx, &launcherv1.ClientFrame{
		SessionEpoch: s.Epoch(),
		RequestId:    requestID,
		Body:         &launcherv1.ClientFrame_Shutdown{Shutdown: &launcherv1.Shutdown{}},
	})
	if err != nil {
		return nil, err
	}
	reply := frame.GetShutdownReply()
	if reply == nil {
		return nil, fmt.Errorf("shutdown response was %T", frame.GetBody())
	}
	return reply, nil
}

func (s *Session) roundTrip(ctx context.Context, frame *launcherv1.ClientFrame) (*launcherv1.LauncherFrame, error) {
	ch := make(chan *launcherv1.LauncherFrame, 1)
	s.mu.Lock()
	select {
	case <-s.closed:
		err := s.readErr
		s.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return nil, err
	default:
	}
	if frame.GetRequestId() == "" || s.pending[frame.GetRequestId()] != nil {
		frame.RequestId = uniqueRequestID(s.pending)
	}
	s.pending[frame.GetRequestId()] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, frame.GetRequestId())
		s.mu.Unlock()
	}()

	if err := s.write(frame); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.closed:
		s.mu.Lock()
		err := s.readErr
		s.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return nil, err
	case reply := <-ch:
		if errFrame := reply.GetError(); errFrame != nil {
			return nil, &StatusError{Code: errFrame.GetCode(), Message: errFrame.GetMessage()}
		}
		return reply, nil
	}
}

func (s *Session) write(frame *launcherv1.ClientFrame) error {
	buf, err := Encode(frame)
	if err != nil {
		return err
	}
	_, err = s.w.Write(buf)
	return err
}

func (s *Session) readLoop(r io.Reader) {
	dec := &Decoder{}
	buf := make([]byte, 8192)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			for _, item := range dec.Push(buf[:n]) {
				if item.Bad {
					continue
				}
				var frame launcherv1.LauncherFrame
				if proto.Unmarshal(item.Payload, &frame) != nil {
					continue
				}
				s.deliver(&frame)
			}
		}
		if err != nil {
			s.mu.Lock()
			s.readErr = err
			select {
			case <-s.closed:
			default:
				close(s.closed)
			}
			s.mu.Unlock()
			return
		}
	}
}

func (s *Session) deliver(frame *launcherv1.LauncherFrame) {
	if event := frame.GetAttemptEvent(); event != nil {
		select {
		case s.events <- event:
		default:
			select {
			case <-s.events:
			default:
			}
			select {
			case s.events <- event:
			default:
			}
		}
		return
	}
	s.mu.Lock()
	ch := s.pending[frame.GetRequestId()]
	s.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- frame:
	default:
	}
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x", b[:])
}

func uniqueRequestID(pending map[string]chan *launcherv1.LauncherFrame) string {
	for {
		id := newRequestID()
		if _, used := pending[id]; !used {
			return id
		}
	}
}

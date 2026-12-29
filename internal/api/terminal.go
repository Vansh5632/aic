package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"

	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/storage"
	"github.com/vansh5632/aic/internal/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var termPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// TerminalConfig is required daemon configuration for interactive terminals.
// Zero values are not defaults. Construction refuses them, except hangup grace
// which may be zero.
type TerminalConfig struct {
	HangupGraceMs     uint64
	MaxPerEnvironment int
	MaxMessageBytes   int
	JobUID            uint32
	JobGID            uint32
}

// TerminalDocker is the broker effect. The API does not open Docker.
type TerminalDocker interface {
	StartTerminal(ctx context.Context, spec broker.TerminalSpec) (*broker.TerminalSession, error)
	InspectTerminal(ctx context.Context, execID string) (broker.TerminalState, error)
	ContainerRunning(ctx context.Context, containerID string) (bool, error)
}

// TerminalAPI serves one interactive session stream.
type TerminalAPI struct {
	apiv1.UnimplementedTerminalServiceServer
	Admission *admission.Service
	Files     *storage.Service
	Docker    TerminalDocker
	Config    TerminalConfig

	mu       sync.Mutex
	sessions map[string]map[context.Context]context.CancelFunc
}

// acquire takes one of the environment's terminal slots. The entry is held
// until release, so the cap counts sessions that are still closing.
func (t *TerminalAPI) acquire(environmentID string, ctx context.Context, cancel context.CancelFunc) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.sessions[environmentID]) >= t.Config.MaxPerEnvironment {
		return status.Error(codes.ResourceExhausted, "terminal limit reached")
	}
	if t.sessions == nil {
		t.sessions = map[string]map[context.Context]context.CancelFunc{}
	}
	if t.sessions[environmentID] == nil {
		t.sessions[environmentID] = map[context.Context]context.CancelFunc{}
	}
	t.sessions[environmentID][ctx] = cancel
	return nil
}

func (t *TerminalAPI) release(environmentID string, ctx context.Context) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions[environmentID], ctx)
	if len(t.sessions[environmentID]) == 0 {
		delete(t.sessions, environmentID)
	}
}

// CloseEnvironment ends open terminal streams for one environment.
func (t *TerminalAPI) CloseEnvironment(environmentID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, cancel := range t.sessions[environmentID] {
		cancel()
	}
}

// Session is one bidirectional terminal stream. It is never retried.
func (t *TerminalAPI) Session(stream grpc.BidiStreamingServer[apiv1.SessionRequest, apiv1.SessionResponse]) error {
	if t.Config.MaxPerEnvironment <= 0 || t.Config.MaxMessageBytes <= 0 {
		return status.Error(codes.FailedPrecondition, "terminal configuration is required")
	}
	first, err := stream.Recv()
	if err != nil {
		return status.Error(codes.InvalidArgument, "open message is required")
	}
	open := first.GetOpen()
	if open == nil {
		return status.Error(codes.InvalidArgument, "first message must be open")
	}
	if err := validateOpen(open); err != nil {
		return err
	}
	env, containerID, user, err := t.authorizeOpen(stream.Context(), open)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	if err := t.acquire(env, ctx, cancel); err != nil {
		return err
	}
	defer t.release(env, ctx)

	argv := open.GetArgv()
	if len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	session, err := t.Docker.StartTerminal(ctx, broker.TerminalSpec{
		ContainerID:     containerID,
		User:            user,
		Argv:            argv,
		GraceMs:         t.Config.HangupGraceMs,
		MaxMessageBytes: uint32(t.Config.MaxMessageBytes),
		Rows:            open.GetRows(),
		Cols:            open.GetCols(),
		Term:            open.GetTerm(),
	})
	if err != nil {
		return status.Error(codes.FailedPrecondition, "terminal start failed")
	}
	defer session.Close()

	stderrDone := make(chan []byte, 1)
	go func() { stderrDone <- readBound(session.Stderr, 64*1024) }()

	outErr := make(chan error, 1)
	inErr := make(chan error, 1)
	go func() { outErr <- t.pumpOutput(stream, session) }()
	go func() { inErr <- t.pumpInput(stream, session) }()

	// A pump can be blocked in Send to a client that is not reading. Returning
	// ends the stream and releases it, so a cancelled session never waits here.
	for outErr != nil {
		select {
		case <-ctx.Done():
			return status.Error(codes.Canceled, "terminal stream cancelled")
		case err := <-inErr:
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			inErr = nil
		case err := <-outErr:
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			outErr = nil
		}
	}
	stderr := <-stderrDone
	state, inspectErr := t.waitExec(ctx, session.ID)
	if inspectErr != nil {
		return status.Error(codes.Internal, "terminal exit was not observed")
	}
	if state.Running {
		return status.Error(codes.Internal, "terminal exit was not observed")
	}
	if len(stderr) > 0 && state.ExitCode != 0 {
		return status.Error(codes.FailedPrecondition, "terminal start failed")
	}
	sent := make(chan error, 1)
	go func() {
		sent <- stream.Send(&apiv1.SessionResponse{Body: &apiv1.SessionResponse_Exit{Exit: &apiv1.TerminalExit{
			ExitCode: int32(state.ExitCode),
		}}})
	}()
	select {
	case <-ctx.Done():
		return status.Error(codes.Canceled, "terminal stream cancelled")
	case err := <-sent:
		return err
	}
}

func (t *TerminalAPI) waitExec(ctx context.Context, execID string) (broker.TerminalState, error) {
	for {
		state, err := t.Docker.InspectTerminal(ctx, execID)
		if err != nil {
			return broker.TerminalState{}, err
		}
		if !state.Running {
			return state, nil
		}
		select {
		case <-ctx.Done():
			return state, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func readBound(r io.Reader, max int) []byte {
	if r == nil {
		return nil
	}
	buf := make([]byte, 4096)
	var out []byte
	for len(out) < max {
		n, err := r.Read(buf)
		if n > 0 {
			remain := max - len(out)
			if n > remain {
				n = remain
			}
			out = append(out, buf[:n]...)
		}
		if err != nil {
			break
		}
	}
	_, _ = io.Copy(io.Discard, r)
	return out
}

func validateOpen(open *apiv1.TerminalOpen) error {
	if open.GetProjectId() == "" || open.GetName() == "" {
		return status.Error(codes.InvalidArgument, "project_id and name are required")
	}
	if open.GetTerm() != "" && !termPattern.MatchString(open.GetTerm()) {
		return status.Error(codes.InvalidArgument, "term is invalid")
	}
	if open.GetRows() < 1 || open.GetRows() > 65535 || open.GetCols() < 1 || open.GetCols() > 65535 {
		return status.Error(codes.InvalidArgument, "rows and cols must be 1..65535")
	}
	return nil
}

func (t *TerminalAPI) authorizeOpen(ctx context.Context, open *apiv1.TerminalOpen) (environmentID, containerID, user string, err error) {
	if t.Admission == nil || t.Admission.DB == nil {
		return "", "", "", status.Error(codes.FailedPrecondition, "terminal service is not configured")
	}
	closed, err := t.Admission.DB.Closed(ctx)
	if err != nil {
		return "", "", "", statusFrom(err)
	}
	if closed {
		return "", "", "", statusFrom(store.ErrMaintenance)
	}
	env, err := t.Admission.EnvironmentByName(ctx, open.GetProjectId(), open.GetName())
	if err != nil {
		return "", "", "", statusFrom(err)
	}
	if env.DesiredState != "RUNNING" || env.ObservedState != "RUNNING" {
		return "", "", "", status.Error(codes.FailedPrecondition, "environment is not running")
	}
	runtime, err := t.Admission.DB.Queries().GetLatestRuntime(ctx, env.ID)
	if err != nil || runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return "", "", "", status.Error(codes.FailedPrecondition, "environment is not running")
	}
	if t.Docker == nil {
		return "", "", "", status.Error(codes.FailedPrecondition, "terminal service is not configured")
	}
	running, err := t.Docker.ContainerRunning(ctx, *runtime.ContainerID)
	if err != nil || !running {
		return "", "", "", status.Error(codes.FailedPrecondition, "environment is not running")
	}
	uid, gid := t.Config.JobUID, t.Config.JobGID
	if t.Files != nil {
		projectUID, projectGID, ok, identErr := t.Files.JobIdentity(ctx, env.ProjectID)
		if identErr != nil {
			return "", "", "", statusFrom(identErr)
		}
		if ok {
			uid, gid = projectUID, projectGID
		}
	}
	if uid == 0 || gid == 0 {
		return "", "", "", status.Error(codes.FailedPrecondition, "project identity is required")
	}
	return env.ID, *runtime.ContainerID, fmt.Sprintf("%d:%d", uid, gid), nil
}

func (t *TerminalAPI) pumpInput(stream grpc.BidiStreamingServer[apiv1.SessionRequest, apiv1.SessionResponse], session *broker.TerminalSession) error {
	opened := true
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			// The client has no more input but still reads. Closing the exec
			// stdin would mean a lost client, which hangs up the command.
			_ = writeFrame(session.Stdin, 3, nil)
			return nil
		}
		if err != nil {
			return err
		}
		if req.GetOpen() != nil {
			if opened {
				return status.Error(codes.InvalidArgument, "open may be sent only once")
			}
		}
		if input := req.GetInput(); input != nil {
			if len(input.GetData()) > t.Config.MaxMessageBytes {
				return status.Error(codes.InvalidArgument, "message exceeds maximum size")
			}
			if err := writeFrame(session.Stdin, 1, input.GetData()); err != nil {
				return nil // The command ended. Its output and exit decide the result.
			}
			continue
		}
		if resize := req.GetResize(); resize != nil {
			if resize.GetRows() < 1 || resize.GetRows() > 65535 || resize.GetCols() < 1 || resize.GetCols() > 65535 {
				return status.Error(codes.InvalidArgument, "rows and cols must be 1..65535")
			}
			payload := []byte{byte(resize.GetRows() >> 8), byte(resize.GetRows()), byte(resize.GetCols() >> 8), byte(resize.GetCols())}
			if err := writeFrame(session.Stdin, 2, payload); err != nil {
				return nil // The command ended. Its output and exit decide the result.
			}
			continue
		}
		return status.Error(codes.InvalidArgument, "unknown terminal message")
	}
}

// pumpOutput holds one chunk. A client that does not read blocks Send, which
// stops the reads and blocks the command.
func (t *TerminalAPI) pumpOutput(stream grpc.BidiStreamingServer[apiv1.SessionRequest, apiv1.SessionResponse], session *broker.TerminalSession) error {
	buf := make([]byte, 4096)
	for {
		n, err := session.Stdout.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&apiv1.SessionResponse{Body: &apiv1.SessionResponse_Output{Output: &apiv1.TerminalOutput{Data: append([]byte(nil), buf[:n]...)}}}); sendErr != nil {
				return sendErr
			}
		}
		if err != nil {
			return err
		}
	}
}

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	header := []byte{kind, byte(len(payload) >> 24), byte(len(payload) >> 16), byte(len(payload) >> 8), byte(len(payload))}
	if _, err := w.Write(header); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

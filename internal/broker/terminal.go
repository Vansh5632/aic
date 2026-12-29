package broker

import (
	"context"
	"fmt"
	"io"
	"strconv"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// TerminalSpec is one non-TTY exec of the launcher terminal wrapper.
// The caller supplies the container id and the numeric user. This package
// does not resolve project names.
type TerminalSpec struct {
	ContainerID     string
	User            string
	Argv            []string
	GraceMs         uint64
	MaxMessageBytes uint32
	Rows            uint32
	Cols            uint32
	Term            string
}

// TerminalSession is one attached exec of the wrapper.
type TerminalSession struct {
	ID     string
	Stdin  io.Writer
	Stdout io.Reader
	Stderr io.Reader
	close  func()
}

// NewTerminalSession builds a session. Tests use it with pipes.
func NewTerminalSession(id string, stdin io.Writer, stdout, stderr io.Reader, closeFn func()) *TerminalSession {
	return &TerminalSession{ID: id, Stdin: stdin, Stdout: stdout, Stderr: stderr, close: closeFn}
}

// Close detaches the exec connection.
func (s *TerminalSession) Close() {
	if s != nil && s.close != nil {
		s.close()
	}
}

// TerminalState is the inspected exec, not a job observation.
type TerminalState struct {
	Running  bool
	ExitCode int
}

func terminalCreateOptions(spec TerminalSpec) (client.ExecCreateOptions, error) {
	if spec.User == "" {
		return client.ExecCreateOptions{}, fmt.Errorf("user is required")
	}
	if spec.ContainerID == "" {
		return client.ExecCreateOptions{}, fmt.Errorf("container id is required")
	}
	if spec.MaxMessageBytes == 0 {
		return client.ExecCreateOptions{}, fmt.Errorf("max message bytes is required")
	}
	argv := spec.Argv
	if len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	rows, cols := spec.Rows, spec.Cols
	if rows == 0 {
		rows = 24
	}
	if cols == 0 {
		cols = 80
	}
	cmd := []string{
		"/aic-launcher", "terminal",
		"--grace-ms", strconv.FormatUint(spec.GraceMs, 10),
		"--max-message-bytes", strconv.FormatUint(uint64(spec.MaxMessageBytes), 10),
		"--rows", strconv.FormatUint(uint64(rows), 10),
		"--cols", strconv.FormatUint(uint64(cols), 10),
	}
	if spec.Term != "" {
		cmd = append(cmd, "--term", spec.Term)
	}
	cmd = append(cmd, "--")
	cmd = append(cmd, argv...)
	return client.ExecCreateOptions{
		User:         spec.User,
		Privileged:   false,
		TTY:          false,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Cmd:          cmd,
	}, nil
}

// StartTerminal creates and attaches a non-TTY exec of the wrapper.
func (c *Client) StartTerminal(ctx context.Context, spec TerminalSpec) (*TerminalSession, error) {
	opts, err := terminalCreateOptions(spec)
	if err != nil {
		return nil, err
	}
	created, err := c.cli.ExecCreate(ctx, spec.ContainerID, opts)
	if err != nil {
		return nil, err
	}
	attached, err := c.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{TTY: false})
	if err != nil {
		return nil, err
	}
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	go func() {
		_, copyErr := stdcopy.StdCopy(outW, errW, attached.Reader)
		_ = outW.CloseWithError(copyErr)
		_ = errW.CloseWithError(copyErr)
	}()
	return NewTerminalSession(created.ID, attached.Conn, outR, errR, func() {
		attached.Close()
		_ = outR.Close()
		_ = errR.Close()
	}), nil
}

// InspectTerminal reads the exec state from Docker.
func (c *Client) InspectTerminal(ctx context.Context, execID string) (TerminalState, error) {
	res, err := c.cli.ExecInspect(ctx, execID, client.ExecInspectOptions{})
	if err != nil {
		return TerminalState{}, err
	}
	return TerminalState{Running: res.Running, ExitCode: res.ExitCode}, nil
}

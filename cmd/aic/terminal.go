package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func envTerminalCmd(socketPath, projectID *string) *cobra.Command {
	return &cobra.Command{
		Use:   "terminal NAME [-- COMMAND...]",
		Short: "Open an interactive terminal in a running environment",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			argv := args[1:]
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				argv = args[dash:]
			}
			return runTerminal(*socketPath, *projectID, args[0], argv)
		},
	}
}

func runTerminal(socketPath, projectID, name string, argv []string) (err error) {
	restore, err := makeRawIfTerminal(int(os.Stdin.Fd()))
	if err != nil {
		return err
	}
	defer restore()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	go func() {
		<-sig
		restore()
		os.Exit(1)
	}()

	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	stream, err := apiv1.NewTerminalServiceClient(conn).Session(context.Background())
	if err != nil {
		return err
	}
	rows, cols := windowSize(int(os.Stdin.Fd()))
	open := &apiv1.TerminalOpen{ProjectId: projectID, Name: name, Argv: argv, Rows: rows, Cols: cols}
	if term := os.Getenv("TERM"); term != "" {
		open.Term = term
	}

	// nil half-closes the stream. The channel is never closed, because a window
	// resize can still arrive after stdin ends.
	sendCh := make(chan *apiv1.SessionRequest, 8)
	go func() {
		for req := range sendCh {
			if req == nil {
				_ = stream.CloseSend()
				return
			}
			if stream.Send(req) != nil {
				return
			}
		}
	}()
	sendCh <- &apiv1.SessionRequest{Body: &apiv1.SessionRequest_Open{Open: open}}

	go func() {
		buf := make([]byte, 4096)
		for {
			n, readErr := os.Stdin.Read(buf)
			if n > 0 {
				sendCh <- &apiv1.SessionRequest{Body: &apiv1.SessionRequest_Input{Input: &apiv1.TerminalInput{Data: append([]byte(nil), buf[:n]...)}}}
			}
			if readErr != nil {
				sendCh <- nil
				return
			}
		}
	}()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			r, c := windowSize(int(os.Stdin.Fd()))
			select {
			case sendCh <- &apiv1.SessionRequest{Body: &apiv1.SessionRequest_Resize{Resize: &apiv1.TerminalResize{Rows: r, Cols: c}}}:
			default:
			}
		}
	}()

	var exitCode int32
	for {
		resp, recvErr := stream.Recv()
		if recvErr == io.EOF {
			break
		}
		if recvErr != nil {
			return recvErr
		}
		if out := resp.GetOutput(); out != nil {
			_, _ = os.Stdout.Write(out.GetData())
		}
		if ex := resp.GetExit(); ex != nil {
			exitCode = ex.GetExitCode()
			if ex.GetTermSignal() != 0 {
				exitCode = 128 + ex.GetTermSignal()
			}
		}
	}
	if exitCode != 0 {
		restore()
		os.Exit(int(exitCode))
	}
	return nil
}

func windowSize(fd int) (uint32, uint32) {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || ws.Row == 0 || ws.Col == 0 {
		return 24, 80
	}
	return uint32(ws.Row), uint32(ws.Col)
}

func makeRawIfTerminal(fd int) (func(), error) {
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return func() {}, nil
	}
	raw := *old
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return func() {}, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, old)
		})
	}, nil
}

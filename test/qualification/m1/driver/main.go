// Command aic-m1-driver is the M1 spike client. It is not the product CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
	"github.com/vansh5632/aic/internal/broker"
	"github.com/vansh5632/aic/internal/launcherclient"
)

type result struct {
	ContainerID string  `json:"container_id,omitempty"`
	InstanceID  string  `json:"launcher_instance_id,omitempty"`
	Duplicate   bool    `json:"duplicate"`
	Phase       string  `json:"phase,omitempty"`
	AttemptID   string  `json:"attempt_id,omitempty"`
	GroupEmpty  bool    `json:"group_empty"`
	EscapedPIDs []int32 `json:"escaped_pids,omitempty"`
	ExitCode    *int32  `json:"exit_code,omitempty"`
	TermSignal  *int32  `json:"term_signal,omitempty"`
	Present     bool    `json:"present"`
	Running     bool    `json:"running"`
	Status      string  `json:"status,omitempty"`
	StartError  string  `json:"start_error,omitempty"`
	SecondError string  `json:"second_error,omitempty"`
	Error       string  `json:"error,omitempty"`
}

func main() {
	if err := newRoot().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{Use: "aic-m1-driver", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(newCreate(), newHello(), newLaunch(), newInspect(), newCancel(), newShutdown(), newRemove(), newState(), newCompete(), newEOF())
	return root
}

func newCreate() *cobra.Command {
	var image, name, launcher, failpoint string
	var capDrop []string
	cmd := &cobra.Command{
		Use: "create",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			cli, err := broker.New()
			if err != nil {
				return printErr(err)
			}
			defer cli.Close()
			id, err := cli.CreateLauncherContainer(ctx, broker.LauncherSpec{
				Name: name, Image: image, LauncherPath: launcher, CapDrop: capDrop, Failpoint: failpoint,
			})
			if err != nil {
				return printErr(err)
			}
			return printResult(result{ContainerID: id})
		},
	}
	cmd.Flags().StringVar(&image, "image", "alpine", "workload image")
	cmd.Flags().StringVar(&name, "name", "", "container name")
	cmd.Flags().StringVar(&launcher, "launcher", "/vagrant/bin/aic-launcher", "host path of the launcher binary")
	cmd.Flags().StringVar(&failpoint, "failpoint", "", "AIC_FAILPOINT value inside the container")
	cmd.Flags().StringSliceVar(&capDrop, "cap-drop", nil, "capabilities to drop")
	return cmd
}

func newHello() *cobra.Command {
	var id string
	var epoch uint64
	cmd := &cobra.Command{
		Use: "hello",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, _ *broker.Attach) error {
				reply, err := sess.Hello(ctx, epoch)
				if err != nil {
					return err
				}
				return printResult(result{ContainerID: id, InstanceID: sess.InstanceID(), Status: fmt.Sprintf("epoch %d", reply.GetCurrentEpoch())})
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	return cmd
}

func newLaunch() *cobra.Command {
	var id, attempt, workdir string
	var epoch, uid, gid, logMax uint64
	var hold bool
	var env []string
	cmd := &cobra.Command{
		Use: "launch -- argv...",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return printErr(fmt.Errorf("argv is empty"))
			}
			launch := &launcherv1.Launch{
				EnvironmentId:     "spike",
				RuntimeGeneration: 1,
				JobId:             "spike-job",
				AttemptId:         attempt,
				Argv:              args,
				WorkingDirectory:  workdir,
				Uid:               uint32(uid),
				Gid:               uint32(gid),
				LogMaxBytes:       logMax,
			}
			for _, item := range env {
				key, val, ok := splitEnv(item)
				if !ok {
					return printErr(fmt.Errorf("env %q is not KEY=VALUE", item))
				}
				launch.Env = append(launch.Env, &launcherv1.EnvVar{Key: key, Value: val})
			}
			if err := requireRunning(id); err != nil {
				return printErr(err)
			}
			stored, hasStored, err := readStoredInstance(id)
			if err != nil {
				return printErr(err)
			}
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, att *broker.Attach) error {
				if _, err := sess.Hello(ctx, epoch); err != nil {
					return err
				}
				observed, ok := sess.ObservedInstance()
				if !ok {
					return fmt.Errorf("launcher instance id is missing")
				}
				if err := launcherclient.RejectChanged(hasStored, stored, observed); err != nil {
					return err
				}
				if !hasStored {
					if err := writeStoredInstance(id, observed); err != nil {
						return err
					}
				}
				if os.Getenv("AIC_FAILPOINT") == "after_launch_send" {
					frame := &launcherv1.ClientFrame{
						SessionEpoch: epoch,
						RequestId:    "launch-" + attempt,
						Body:         &launcherv1.ClientFrame_Launch{Launch: launch},
					}
					buf, err := launcherclient.Encode(frame)
					if err != nil {
						return err
					}
					if _, err := att.Stdin.Write(buf); err != nil {
						return err
					}
					os.Exit(99)
				}
				reply, err := sess.Launch(ctx, "launch-"+attempt, launch)
				if err != nil {
					return err
				}
				if err := waitFailpoint(sess); err != nil {
					return err
				}
				if err := printResult(observationResult(id, sess.InstanceID(), reply.GetDuplicate(), reply.GetObservation())); err != nil {
					return err
				}
				if hold {
					select {}
				}
				return nil
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	cmd.Flags().StringVar(&attempt, "attempt", "a1", "attempt id")
	cmd.Flags().Uint64Var(&uid, "uid", 0, "job uid")
	cmd.Flags().Uint64Var(&gid, "gid", 0, "job gid")
	cmd.Flags().Uint64Var(&logMax, "log-max", 1<<20, "maximum job log bytes")
	cmd.Flags().StringVar(&workdir, "workdir", "", "job working directory")
	cmd.Flags().StringSliceVar(&env, "env", nil, "KEY=VALUE for the job environment")
	cmd.Flags().BoolVar(&hold, "hold", false, "stay attached after the launch reply")
	return cmd
}

func newInspect() *cobra.Command {
	var id, attempt string
	var epoch uint64
	cmd := &cobra.Command{
		Use: "inspect",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, _ *broker.Attach) error {
				if _, err := sess.Hello(ctx, epoch); err != nil {
					return err
				}
				reply, err := sess.Inspect(ctx, "inspect-"+attempt, attempt)
				if err != nil {
					return err
				}
				out := observationResult(id, sess.InstanceID(), false, reply.GetObservation())
				out.Present = reply.GetPresent()
				return printResult(out)
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	cmd.Flags().StringVar(&attempt, "attempt", "", "attempt id, empty for the active slot")
	return cmd
}

func newCancel() *cobra.Command {
	var id, attempt string
	var epoch, grace uint64
	cmd := &cobra.Command{
		Use: "cancel",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, _ *broker.Attach) error {
				if _, err := sess.Hello(ctx, epoch); err != nil {
					return err
				}
				reply, err := sess.Cancel(ctx, "cancel-"+attempt, attempt, grace)
				if err != nil {
					return err
				}
				return printResult(observationResult(id, sess.InstanceID(), false, reply.GetObservation()))
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	cmd.Flags().StringVar(&attempt, "attempt", "a1", "attempt id")
	cmd.Flags().Uint64Var(&grace, "grace", 500, "caller-supplied grace period in milliseconds")
	return cmd
}

func newShutdown() *cobra.Command {
	var id string
	var epoch uint64
	cmd := &cobra.Command{
		Use: "shutdown",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, _ *broker.Attach) error {
				if _, err := sess.Hello(ctx, epoch); err != nil {
					return err
				}
				reply, err := sess.Shutdown(ctx, "shutdown")
				if err != nil {
					return err
				}
				return printResult(result{ContainerID: id, InstanceID: sess.InstanceID(), GroupEmpty: reply.GetSlotEmpty(), EscapedPIDs: reply.GetEscapedPids()})
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	return cmd
}

func newRemove() *cobra.Command {
	var id string
	cmd := &cobra.Command{
		Use: "rm",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			cli, err := broker.New()
			if err != nil {
				return printErr(err)
			}
			defer cli.Close()
			if err := cli.Remove(ctx, id); err != nil {
				return printErr(err)
			}
			return printResult(result{ContainerID: id, Status: "removed"})
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "container id")
	return cmd
}

func newState() *cobra.Command {
	var id string
	cmd := &cobra.Command{
		Use: "state",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			cli, err := broker.New()
			if err != nil {
				return printErr(err)
			}
			defer cli.Close()
			st, err := cli.Inspect(ctx, id)
			if err != nil {
				return printErr(err)
			}
			return printResult(result{ContainerID: id, Running: st.Running, Status: st.Status})
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "container id")
	return cmd
}

func newCompete() *cobra.Command {
	var id string
	cmd := &cobra.Command{
		Use: "compete",
		RunE: func(cmd *cobra.Command, args []string) error {
			return compete(id)
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "container id")
	return cmd
}

// compete holds the owning attach open, attaches a second client, and checks
// that an older epoch cannot take the session.
func compete(id string) error {
	if id == "" {
		return printErr(fmt.Errorf("container id is empty"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cli, err := broker.New()
	if err != nil {
		return printErr(err)
	}
	defer cli.Close()

	owner, err := openHeld(ctx, cli, id)
	if err != nil {
		return printErr(err)
	}
	defer owner.Close()
	if _, err := owner.sess.Hello(ctx, 2); err != nil {
		return printErr(err)
	}
	launch := &launcherv1.Launch{
		EnvironmentId:     "spike",
		RuntimeGeneration: 1,
		JobId:             "spike-job",
		AttemptId:         "hold3",
		Argv:              []string{"sleep", "600"},
		LogMaxBytes:       1 << 20,
	}
	if _, err := owner.sess.Launch(ctx, "launch-hold3", launch); err != nil {
		return printErr(err)
	}

	other, err := openHeld(ctx, cli, id)
	if err != nil {
		return printErr(err)
	}
	defer other.Close()
	_, err = other.sess.Hello(ctx, 1)
	if err == nil {
		return printErr(fmt.Errorf("older epoch was accepted"))
	}
	var stale *launcherclient.StatusError
	if !errors.As(err, &stale) || stale.Code != launcherv1.ErrorCode_ERROR_CODE_STALE_SESSION {
		return printErr(err)
	}
	secondError := err.Error()

	whileOpen, err := owner.sess.Inspect(ctx, "inspect-hold3-open", "hold3")
	if err != nil {
		return printErr(err)
	}
	if whileOpen.GetObservation().GetPhase() != launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING {
		return printErr(fmt.Errorf("owner inspect while the second client is attached: %s", whileOpen.GetObservation().GetPhase()))
	}

	other.Close()

	afterDrop, err := owner.sess.Inspect(ctx, "inspect-hold3-drop", "hold3")
	if err != nil {
		return printErr(err)
	}
	if afterDrop.GetObservation().GetPhase() != launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING {
		return printErr(fmt.Errorf("owner inspect after the second client dropped: %s", afterDrop.GetObservation().GetPhase()))
	}

	owner.Close()
	st, err := cli.Inspect(ctx, id)
	if err != nil {
		return printErr(err)
	}
	if !st.Running {
		return printErr(fmt.Errorf("container stopped after both clients detached"))
	}
	out := observationResult(id, owner.sess.InstanceID(), false, afterDrop.GetObservation())
	out.Running = true
	out.Status = st.Status
	out.SecondError = secondError
	return printResult(out)
}

func newEOF() *cobra.Command {
	var id, attempt string
	var epoch uint64
	cmd := &cobra.Command{
		Use: "eof",
		RunE: func(cmd *cobra.Command, args []string) error {
			if id == "" {
				return printErr(fmt.Errorf("container id is empty"))
			}
			if err := requireRunning(id); err != nil {
				return printErr(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cli, err := broker.New()
			if err != nil {
				return printErr(err)
			}
			defer cli.Close()
			att, err := cli.Attach(ctx, id)
			if err != nil {
				return printErr(err)
			}
			go io.Copy(io.Discard, att.Stderr)
			sess := launcherclient.New(att.Stdout, att.Stdin)
			if _, err := sess.Hello(ctx, epoch); err != nil {
				att.Close()
				return printErr(err)
			}
			launch := &launcherv1.Launch{
				EnvironmentId:     "spike",
				RuntimeGeneration: 1,
				JobId:             "spike-job",
				AttemptId:         attempt,
				Argv:              []string{"sleep", "600"},
				LogMaxBytes:       1 << 20,
			}
			if _, err := sess.Launch(ctx, "launch-"+attempt, launch); err != nil {
				att.Close()
				return printErr(err)
			}
			closer, ok := att.Stdin.(interface{ CloseWrite() error })
			if !ok {
				att.Close()
				return printErr(fmt.Errorf("attach stdin cannot close only the write side"))
			}
			if err := closer.CloseWrite(); err != nil {
				att.Close()
				return printErr(err)
			}
			time.Sleep(500 * time.Millisecond)
			st, err := cli.Inspect(ctx, id)
			if err != nil {
				att.Close()
				return printErr(err)
			}
			att.Close()
			if !st.Running {
				return printErr(fmt.Errorf("container stopped after stdin EOF"))
			}
			return withSession(id, func(ctx context.Context, sess *launcherclient.Session, _ *broker.Attach) error {
				if _, err := sess.Hello(ctx, epoch+1); err != nil {
					return err
				}
				inspected, err := sess.Inspect(ctx, "inspect-eof", attempt)
				if err != nil {
					return err
				}
				if !inspected.GetPresent() || inspected.GetObservation().GetPhase() != launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING {
					return fmt.Errorf("inspect after stdin EOF: present=%v phase=%s", inspected.GetPresent(), inspected.GetObservation().GetPhase())
				}
				canceled, err := sess.Cancel(ctx, "cancel-eof", attempt, 500)
				if err != nil {
					return err
				}
				after, err := cli.Inspect(ctx, id)
				if err != nil {
					return err
				}
				if !after.Running {
					return fmt.Errorf("container stopped after cancel")
				}
				out := observationResult(id, sess.InstanceID(), false, canceled.GetObservation())
				out.Running = after.Running
				out.Status = after.Status
				return printResult(out)
			})
		},
	}
	addSessionFlags(cmd, &id, &epoch)
	cmd.Flags().StringVar(&attempt, "attempt", "eof1", "attempt id")
	return cmd
}

type heldAttach struct {
	att    *broker.Attach
	sess   *launcherclient.Session
	closed bool
}

func openHeld(ctx context.Context, cli *broker.Client, id string) (*heldAttach, error) {
	att, err := cli.Attach(ctx, id)
	if err != nil {
		return nil, err
	}
	go io.Copy(io.Discard, att.Stderr)
	return &heldAttach{att: att, sess: launcherclient.New(att.Stdout, att.Stdin)}, nil
}

func (h *heldAttach) Close() {
	if h != nil && !h.closed {
		h.closed = true
		h.att.Close()
	}
}

func addSessionFlags(cmd *cobra.Command, id *string, epoch *uint64) {
	cmd.Flags().StringVar(id, "id", "", "container id")
	cmd.Flags().Uint64Var(epoch, "epoch", 1, "broker session epoch")
}

func withSession(id string, fn func(context.Context, *launcherclient.Session, *broker.Attach) error) error {
	if id == "" {
		return printErr(fmt.Errorf("container id is empty"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cli, err := broker.New()
	if err != nil {
		return printErr(err)
	}
	defer cli.Close()
	att, err := cli.Attach(ctx, id)
	if err != nil {
		return printErr(err)
	}
	defer att.Close()
	go io.Copy(io.Discard, att.Stderr)
	sess := launcherclient.New(att.Stdout, att.Stdin)
	if err := fn(ctx, sess, att); err != nil {
		return printErr(err)
	}
	return nil
}

func waitFailpoint(sess *launcherclient.Session) error {
	switch os.Getenv("AIC_FAILPOINT") {
	case "after_accepted":
		return waitPhase(sess, launcherv1.AttemptPhase_ATTEMPT_PHASE_ACCEPTED)
	case "after_started":
		return waitPhase(sess, launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING)
	default:
		return nil
	}
}

func waitPhase(sess *launcherclient.Session, want launcherv1.AttemptPhase) error {
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-sess.Events():
			if ev.GetObservation().GetPhase() == want {
				os.Exit(99)
			}
		case <-deadline:
			return fmt.Errorf("failpoint did not observe %s", want.String())
		}
	}
}

func observationResult(id, instance string, duplicate bool, obs *launcherv1.AttemptObservation) result {
	out := result{ContainerID: id, InstanceID: instance, Duplicate: duplicate, Present: obs != nil}
	if obs == nil {
		return out
	}
	out.Phase = obs.GetPhase().String()
	out.AttemptID = obs.GetAttemptId()
	out.GroupEmpty = obs.GetGroupEmpty()
	out.EscapedPIDs = obs.GetEscapedPids()
	out.StartError = obs.GetStartError()
	switch obs.GetExit().(type) {
	case *launcherv1.AttemptObservation_ExitCode:
		code := obs.GetExitCode()
		out.ExitCode = &code
	case *launcherv1.AttemptObservation_TermSignal:
		sig := obs.GetTermSignal()
		out.TermSignal = &sig
	}
	return out
}

func printResult(r result) error {
	enc := json.NewEncoder(os.Stdout)
	return enc.Encode(r)
}

func printErr(err error) error {
	_ = printResult(result{Error: err.Error()})
	return err
}

func requireRunning(containerID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cli, err := broker.New()
	if err != nil {
		return launcherclient.ErrLauncherUnreachable
	}
	defer cli.Close()
	st, err := cli.Inspect(ctx, containerID)
	if err != nil || !st.Running {
		return launcherclient.ErrLauncherUnreachable
	}
	return nil
}

func instanceStateDir() string {
	if dir := os.Getenv("AIC_M1_INSTANCE_DIR"); dir != "" {
		return dir
	}
	return "/tmp/aic-m1"
}

func instancePath(containerID string) (string, error) {
	if !validContainerID(containerID) {
		return "", fmt.Errorf("container id is invalid")
	}
	return filepath.Join(instanceStateDir(), containerID), nil
}

func validContainerID(id string) bool {
	if id == "" || len(id) > 128 || strings.Contains(id, "..") {
		return false
	}
	for _, c := range id {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func readStoredInstance(containerID string) (launcherclient.InstanceID, bool, error) {
	path, err := instancePath(containerID)
	if err != nil {
		return launcherclient.InstanceID{}, false, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return launcherclient.InstanceID{}, false, nil
	}
	if err != nil {
		return launcherclient.InstanceID{}, false, err
	}
	id, err := launcherclient.ParseInstanceID(string(raw))
	if err != nil {
		return launcherclient.InstanceID{}, false, err
	}
	return id, true, nil
}

func writeStoredInstance(containerID string, id launcherclient.InstanceID) error {
	path, err := instancePath(containerID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(instanceStateDir(), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return os.WriteFile(path, []byte(id.String()+"\n"), 0o600)
}

func splitEnv(item string) (string, string, bool) {
	for i := 0; i < len(item); i++ {
		if item[i] == '=' {
			if i == 0 {
				return "", "", false
			}
			return item[:i], item[i+1:], true
		}
	}
	return "", "", false
}

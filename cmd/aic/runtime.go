package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func addRuntime(root *cobra.Command, socketPath *string) {
	root.AddCommand(jobCmd(socketPath))
}

func jobCmd(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{Use: "job", Short: "Submit and inspect one managed job"}
	var projectID, envName string
	var logMax int64
	var workDir string
	var envPairs []string
	cmd.AddCommand(
		&cobra.Command{
			Use:  "run ARGV...",
			Args: cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key, _ := cmd.Flags().GetString("idempotency-key")
				spec := &apiv1.LaunchSpec{Argv: args, WorkingDirectory: workDir}
				for _, pair := range envPairs {
					keyName, value, ok := splitEnv(pair)
					if !ok {
						return fmt.Errorf("environment variable %q", pair)
					}
					spec.Env = append(spec.Env, &apiv1.EnvVar{Key: keyName, Value: value})
				}
				return withJob(*socketPath, func(ctx context.Context, client apiv1.JobServiceClient) error {
					resp, err := client.Submit(ctx, &apiv1.SubmitRequest{
						IdempotencyKey: key, ProjectId: projectID, EnvironmentName: envName,
						LaunchSpec: spec, LogMaxBytes: logMax,
					})
					if err != nil {
						return err
					}
					fmt.Println(resp.GetJob().GetId())
					return nil
				})
			},
		},
		&cobra.Command{
			Use:  "get ID",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withJob(*socketPath, func(ctx context.Context, client apiv1.JobServiceClient) error {
					resp, err := client.Get(ctx, &apiv1.GetRequest{Id: args[0]})
					if err != nil {
						return err
					}
					row := resp.GetJob()
					fmt.Printf("%s\t%s\n", row.GetId(), row.GetStatus())
					return nil
				})
			},
		},
		&cobra.Command{
			Use:  "cancel ID",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key, _ := cmd.Flags().GetString("idempotency-key")
				return withJob(*socketPath, func(ctx context.Context, client apiv1.JobServiceClient) error {
					resp, err := client.Cancel(ctx, &apiv1.CancelRequest{IdempotencyKey: key, Id: args[0]})
					if err != nil {
						return err
					}
					fmt.Printf("%s\t%s\n", resp.GetJob().GetId(), resp.GetJob().GetStatus())
					return nil
				})
			},
		},
		logsCmd(socketPath),
	)
	cmd.PersistentFlags().StringVar(&projectID, "project", "", "Project id")
	cmd.PersistentFlags().StringVar(&envName, "env", "", "Environment name")
	cmd.PersistentFlags().Int64Var(&logMax, "log-max-bytes", 0, "Maximum captured log bytes")
	cmd.PersistentFlags().StringVar(&workDir, "workdir", "", "Working directory inside the environment")
	cmd.PersistentFlags().StringArrayVar(&envPairs, "env-var", nil, "KEY=VALUE passed to the job")
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key")
	return cmd
}

func logsCmd(socketPath *string) *cobra.Command {
	var follow bool
	var maxBytes uint64
	var offset uint64
	cmd := &cobra.Command{
		Use:  "logs ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if maxBytes == 0 {
				maxBytes = 64 * 1024
			}
			return withJobLong(*socketPath, func(ctx context.Context, client apiv1.JobServiceClient) error {
				reportedTruncation := false
				for {
					resp, err := client.ReadLog(ctx, &apiv1.ReadLogRequest{JobId: args[0], Offset: offset, MaxBytes: maxBytes})
					if err != nil {
						if follow && attemptNotReady(err) && !jobTerminal(ctx, client, args[0]) {
							select {
							case <-ctx.Done():
								return ctx.Err()
							case <-time.After(200 * time.Millisecond):
							}
							continue
						}
						return err
					}
					if len(resp.GetData()) > 0 {
						if _, err := os.Stdout.Write(resp.GetData()); err != nil {
							return err
						}
					}
					if resp.GetTruncated() && !reportedTruncation {
						fmt.Fprintln(os.Stderr, "truncated")
						reportedTruncation = true
					}
					offset = resp.GetNextOffset()
					if resp.GetComplete() || !follow {
						return nil
					}
					if len(resp.GetData()) == 0 {
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-time.After(200 * time.Millisecond):
						}
					}
				}
			})
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Repeat the offset read until the attempt is complete")
	cmd.Flags().Uint64Var(&offset, "offset", 0, "Byte offset for this read")
	cmd.Flags().Uint64Var(&maxBytes, "max-bytes", 64*1024, "Bytes to ask for in one read")
	return cmd
}

func envConfigCmd(socketPath, projectID *string) *cobra.Command {
	var image string
	var cpu, memory, pids int64
	cmd := &cobra.Command{
		Use:  "config NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withEnv(*socketPath, func(ctx context.Context, client apiv1.EnvironmentServiceClient) error {
				resp, err := client.SetConfig(ctx, &apiv1.SetConfigRequest{
					IdempotencyKey: key, ProjectId: *projectID, Name: args[0], Image: image,
					CpuMillis: cpu, MemoryBytes: memory, Pids: pids,
				})
				if err != nil {
					return err
				}
				printEnv(resp.GetEnvironment())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&image, "image", "", "Local image reference")
	cmd.Flags().Int64Var(&cpu, "cpu-millis", 0, "CPU limit in milliseconds of one CPU")
	cmd.Flags().Int64Var(&memory, "memory-bytes", 0, "Memory limit in bytes")
	cmd.Flags().Int64Var(&pids, "pids", 0, "Process limit")
	return cmd
}

func envRecreateCmd(socketPath, projectID *string) *cobra.Command {
	var image string
	var cpu, memory, pids int64
	cmd := &cobra.Command{
		Use:  "recreate NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withEnv(*socketPath, func(ctx context.Context, client apiv1.EnvironmentServiceClient) error {
				resp, err := client.Recreate(ctx, &apiv1.RecreateRequest{
					IdempotencyKey: key, ProjectId: *projectID, Name: args[0], Image: image,
					CpuMillis: cpu, MemoryBytes: memory, Pids: pids,
				})
				if err != nil {
					return err
				}
				printEnv(resp.GetEnvironment())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&image, "image", "", "Local image reference")
	cmd.Flags().Int64Var(&cpu, "cpu-millis", 0, "CPU limit in milliseconds of one CPU")
	cmd.Flags().Int64Var(&memory, "memory-bytes", 0, "Memory limit in bytes")
	cmd.Flags().Int64Var(&pids, "pids", 0, "Process limit")
	return cmd
}

func envActionCmd(socketPath, projectID *string, action string) *cobra.Command {
	return &cobra.Command{
		Use:  action + " NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withEnv(*socketPath, func(ctx context.Context, client apiv1.EnvironmentServiceClient) error {
				switch action {
				case "start":
					resp, err := client.Start(ctx, &apiv1.StartRequest{IdempotencyKey: key, ProjectId: *projectID, Name: args[0]})
					if err != nil {
						return err
					}
					printEnv(resp.GetEnvironment())
				case "stop":
					resp, err := client.Stop(ctx, &apiv1.StopRequest{IdempotencyKey: key, ProjectId: *projectID, Name: args[0]})
					if err != nil {
						return err
					}
					printEnv(resp.GetEnvironment())
				case "delete":
					resp, err := client.Delete(ctx, &apiv1.DeleteRequest{IdempotencyKey: key, ProjectId: *projectID, Name: args[0]})
					if err != nil {
						return err
					}
					printEnv(resp.GetEnvironment())
				}
				return nil
			})
		},
	}
}

func envStatusCmd(socketPath, projectID *string) *cobra.Command {
	return &cobra.Command{
		Use:  "status NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withEnv(*socketPath, func(ctx context.Context, client apiv1.EnvironmentServiceClient) error {
				resp, err := client.Status(ctx, &apiv1.StatusRequest{ProjectId: *projectID, Name: args[0]})
				if err != nil {
					return err
				}
				printEnv(resp.GetEnvironment())
				if job := resp.GetJob(); job != nil && job.GetId() != "" {
					fmt.Printf("job\t%s\t%s\n", job.GetId(), job.GetStatus())
				}
				for _, mount := range resp.GetMounts() {
					fmt.Printf("mount\t%s\t%s\t%s\t%s\n", mount.GetBindingId(), mount.GetResourceId(), mount.GetMountTarget(), mount.GetAccess())
				}
				return nil
			})
		},
	}
}

func attemptNotReady(err error) bool {
	st, ok := status.FromError(err)
	return ok && st.Code() == codes.FailedPrecondition && strings.Contains(st.Message(), "no attempt")
}

func jobTerminal(ctx context.Context, client apiv1.JobServiceClient, id string) bool {
	resp, err := client.Get(ctx, &apiv1.GetRequest{Id: id})
	if err != nil {
		return false
	}
	switch resp.GetJob().GetStatus() {
	case "SUCCEEDED", "FAILED", "CANCELED", "TIMED_OUT", "LOST":
		return true
	default:
		return false
	}
}

func printEnv(row *apiv1.Environment) {
	fmt.Printf("%s\t%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetDesiredState(), row.GetObservedState())
	state := "disconnected"
	if row.GetSupervisorConnected() {
		state = "connected"
	}
	fmt.Printf("supervisor\t%s\tepoch\t%d\n", state, row.GetSupervisorEpoch())
	if row.GetAdmissionClass() != "" {
		fmt.Printf("admission\t%s\n", row.GetAdmissionClass())
	}
	if row.GetStoppedReason() != "" {
		fmt.Printf("stopped\t%s\n", row.GetStoppedReason())
	}
}

func withEnv(socketPath string, fn func(context.Context, apiv1.EnvironmentServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := fn(ctx, apiv1.NewEnvironmentServiceClient(conn)); err != nil {
		return err
	}
	return nil
}

func splitEnv(pair string) (string, string, bool) {
	for i := 0; i < len(pair); i++ {
		if pair[i] == '=' {
			if i == 0 {
				return "", "", false
			}
			return pair[:i], pair[i+1:], true
		}
	}
	return "", "", false
}

func withJob(socketPath string, fn func(context.Context, apiv1.JobServiceClient) error) error {
	return withJobTimeout(socketPath, 5*time.Second, fn)
}

func withJobLong(socketPath string, fn func(context.Context, apiv1.JobServiceClient) error) error {
	return withJobTimeout(socketPath, 0, fn)
}

func withJobTimeout(socketPath string, timeout time.Duration, fn func(context.Context, apiv1.JobServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx := context.Background()
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := fn(ctx, apiv1.NewJobServiceClient(conn)); err != nil {
		return err
	}
	return nil
}

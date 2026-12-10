package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func addCatalog(root *cobra.Command, socketPath *string) {
	root.AddCommand(workspaceCmd(socketPath), projectCmd(socketPath), envCmd(socketPath))
}

func workspaceCmd(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{Use: "workspace", Short: "Create and inspect workspaces"}
	cmd.AddCommand(
		&cobra.Command{
			Use:  "create NAME",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key, _ := cmd.Flags().GetString("idempotency-key")
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.CreateWorkspace(ctx, &apiv1.CreateWorkspaceRequest{IdempotencyKey: key, Name: args[0]})
					if err != nil {
						return err
					}
					fmt.Printf("%s\t%s\n", resp.GetWorkspace().GetId(), resp.GetWorkspace().GetName())
					return nil
				})
			},
		},
		&cobra.Command{
			Use:  "get ID",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.GetWorkspace(ctx, &apiv1.GetWorkspaceRequest{Id: args[0]})
					if err != nil {
						return err
					}
					row := resp.GetWorkspace()
					fmt.Printf("%s\t%s\n", row.GetId(), row.GetName())
					return nil
				})
			},
		},
		&cobra.Command{
			Use: "list",
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.ListWorkspaces(ctx, &apiv1.ListWorkspacesRequest{})
					if err != nil {
						return err
					}
					for _, row := range resp.GetWorkspaces() {
						fmt.Printf("%s\t%s\n", row.GetId(), row.GetName())
					}
					return nil
				})
			},
		},
	)
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key for create")
	return cmd
}

func projectCmd(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{Use: "project", Short: "Create and inspect projects"}
	var workspaceID string
	cmd.AddCommand(
		&cobra.Command{
			Use:  "create NAME",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key, _ := cmd.Flags().GetString("idempotency-key")
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.CreateProject(ctx, &apiv1.CreateProjectRequest{
						IdempotencyKey: key, WorkspaceId: workspaceID, Name: args[0],
					})
					if err != nil {
						return err
					}
					fmt.Printf("%s\t%s\n", resp.GetProject().GetId(), resp.GetProject().GetName())
					return nil
				})
			},
		},
		&cobra.Command{
			Use:  "get ID",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.GetProject(ctx, &apiv1.GetProjectRequest{Id: args[0]})
					if err != nil {
						return err
					}
					row := resp.GetProject()
					fmt.Printf("%s\t%s\t%s\n", row.GetId(), row.GetWorkspaceId(), row.GetName())
					return nil
				})
			},
		},
		projectBudgetCmd(socketPath),
		&cobra.Command{
			Use: "list",
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.ListProjects(ctx, &apiv1.ListProjectsRequest{WorkspaceId: workspaceID})
					if err != nil {
						return err
					}
					for _, row := range resp.GetProjects() {
						fmt.Printf("%s\t%s\n", row.GetId(), row.GetName())
					}
					return nil
				})
			},
		},
	)
	cmd.PersistentFlags().StringVar(&workspaceID, "workspace", "", "Workspace id")
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key for create")
	return cmd
}

func envCmd(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{Use: "env", Short: "Create and inspect environments"}
	var projectID string
	cmd.AddCommand(
		&cobra.Command{
			Use:  "create NAME",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				key, _ := cmd.Flags().GetString("idempotency-key")
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.CreateEnvironment(ctx, &apiv1.CreateEnvironmentRequest{
						IdempotencyKey: key, ProjectId: projectID, Name: args[0],
					})
					if err != nil {
						return err
					}
					row := resp.GetEnvironment()
					fmt.Printf("%s\t%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetDesiredState(), row.GetObservedState())
					return nil
				})
			},
		},
		&cobra.Command{
			Use:  "get ID",
			Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.GetEnvironment(ctx, &apiv1.GetEnvironmentRequest{Id: args[0]})
					if err != nil {
						return err
					}
					row := resp.GetEnvironment()
					fmt.Printf("%s\t%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetDesiredState(), row.GetObservedState())
					return nil
				})
			},
		},
		&cobra.Command{
			Use: "list",
			RunE: func(cmd *cobra.Command, args []string) error {
				return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
					resp, err := client.ListEnvironments(ctx, &apiv1.ListEnvironmentsRequest{ProjectId: projectID})
					if err != nil {
						return err
					}
					for _, row := range resp.GetEnvironments() {
						fmt.Printf("%s\t%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetDesiredState(), row.GetObservedState())
					}
					return nil
				})
			},
		},
		envConfigCmd(socketPath, &projectID),
		envActionCmd(socketPath, &projectID, "start"),
		envActionCmd(socketPath, &projectID, "stop"),
		envRecreateCmd(socketPath, &projectID),
		envActionCmd(socketPath, &projectID, "delete"),
		envStatusCmd(socketPath, &projectID),
		envCancelAdmissionCmd(socketPath, &projectID),
		envBindCmd(socketPath, &projectID),
		envUnbindCmd(socketPath, &projectID),
		envBindingsCmd(socketPath, &projectID),
	)
	cmd.PersistentFlags().StringVar(&projectID, "project", "", "Project id")
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key for create")
	return cmd
}

func projectBudgetCmd(socketPath *string) *cobra.Command {
	var weight, cpu, memory, pids, swap, bytes, inodes int64
	cmd := &cobra.Command{
		Use:  "budget PROJECT_ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req := &apiv1.SetProjectBudgetRequest{ProjectId: args[0], Weight: weight}
			if cmd.Flags().Changed("cpu-millis") {
				req.CpuMillis = &cpu
			}
			if cmd.Flags().Changed("memory-bytes") {
				req.MemoryBytes = &memory
			}
			if cmd.Flags().Changed("pids") {
				req.Pids = &pids
			}
			if cmd.Flags().Changed("swap-bytes") {
				req.SwapBytes = &swap
			}
			if cmd.Flags().Changed("storage-bytes") {
				req.StorageBytes = &bytes
			}
			if cmd.Flags().Changed("storage-inodes") {
				req.StorageInodes = &inodes
			}
			return withCatalog(*socketPath, func(ctx context.Context, client apiv1.CatalogServiceClient) error {
				resp, err := client.SetProjectBudget(ctx, req)
				if err != nil {
					return err
				}
				row := resp.GetBudget()
				fmt.Printf("%s\tweight\t%d\tgeneration\t%d\n", row.GetProjectId(), row.GetWeight(), row.GetBudgetGeneration())
				return nil
			})
		},
	}
	cmd.Flags().Int64Var(&weight, "weight", 1, "Project weight")
	cmd.Flags().Int64Var(&cpu, "cpu-millis", 0, "Optional CPU budget")
	cmd.Flags().Int64Var(&memory, "memory-bytes", 0, "Optional memory budget")
	cmd.Flags().Int64Var(&pids, "pids", 0, "Optional process budget")
	cmd.Flags().Int64Var(&swap, "swap-bytes", 0, "Optional swap budget")
	cmd.Flags().Int64Var(&bytes, "storage-bytes", 0, "Optional storage byte budget")
	cmd.Flags().Int64Var(&inodes, "storage-inodes", 0, "Optional storage inode budget")
	return cmd
}

func envCancelAdmissionCmd(socketPath, projectID *string) *cobra.Command {
	return &cobra.Command{
		Use:  "admission-cancel NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withEnv(*socketPath, func(ctx context.Context, client apiv1.EnvironmentServiceClient) error {
				status, err := client.Status(ctx, &apiv1.StatusRequest{ProjectId: *projectID, Name: args[0]})
				if err != nil {
					return err
				}
				_, err = client.CancelAdmission(ctx, &apiv1.CancelAdmissionRequest{
					ProjectId: *projectID, EnvironmentId: status.GetEnvironment().GetId(),
				})
				return err
			})
		},
	}
}

func withCatalog(socketPath string, fn func(context.Context, apiv1.CatalogServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := fn(ctx, apiv1.NewCatalogServiceClient(conn)); err != nil {
		fmt.Fprintf(os.Stderr, "aic: %v\n", err)
		return err
	}
	return nil
}

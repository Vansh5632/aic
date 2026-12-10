package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func addStorage(root *cobra.Command, socketPath *string) {
	cmd := &cobra.Command{Use: "storage", Short: "Create and inspect project storage"}
	var projectID string
	cmd.PersistentFlags().StringVar(&projectID, "project", "", "Project id")
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key")
	cmd.AddCommand(
		storageCreate(socketPath, &projectID),
		storageGet(socketPath),
		storageList(socketPath, &projectID),
		storageDelete(socketPath, &projectID),
		storageChown(socketPath, &projectID),
	)
	root.AddCommand(cmd)
}

func storageCreate(socketPath, projectID *string) *cobra.Command {
	var kind, importPath, gitURL string
	var bytes, inodes int64
	cmd := &cobra.Command{
		Use:  "create",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.CreateResource(ctx, &apiv1.CreateResourceRequest{
					IdempotencyKey: key, ProjectId: *projectID, Kind: kind, ImportPath: importPath, GitUrl: gitURL,
					ByteQuota: bytes, InodeQuota: inodes,
				})
				if err != nil {
					return err
				}
				printResource(resp.GetResource())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "SOURCE_TREE or DATA")
	cmd.Flags().StringVar(&importPath, "import", "", "Directory under the daemon import root")
	cmd.Flags().StringVar(&gitURL, "git", "", "Anonymous git URL")
	cmd.Flags().Int64Var(&bytes, "bytes", 0, "Byte quota, a positive multiple of 512")
	cmd.Flags().Int64Var(&inodes, "inodes", 0, "Inode quota")
	_ = cmd.MarkFlagRequired("bytes")
	_ = cmd.MarkFlagRequired("inodes")
	return cmd
}

func storageGet(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "get ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.GetResource(ctx, &apiv1.GetResourceRequest{Id: args[0]})
				if err != nil {
					return err
				}
				printResource(resp.GetResource())
				return nil
			})
		},
	}
}

func storageList(socketPath, projectID *string) *cobra.Command {
	return &cobra.Command{
		Use: "list",
		RunE: func(cmd *cobra.Command, args []string) error {
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.ListResources(ctx, &apiv1.ListResourcesRequest{ProjectId: *projectID})
				if err != nil {
					return err
				}
				for _, row := range resp.GetResources() {
					printResource(row)
				}
				return nil
			})
		},
	}
}

func storageDelete(socketPath, projectID *string) *cobra.Command {
	var generation int64
	var discard bool
	cmd := &cobra.Command{
		Use:  "delete ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.DeleteResource(ctx, &apiv1.DeleteResourceRequest{
					IdempotencyKey: key, ProjectId: *projectID, ResourceId: args[0],
					ExpectedGeneration: generation, DiscardLocalHistory: discard,
				})
				if err != nil {
					return err
				}
				printResource(resp.GetResource())
				return nil
			})
		},
	}
	cmd.Flags().Int64Var(&generation, "generation", 0, "Expected resource generation")
	cmd.Flags().BoolVar(&discard, "discard-local-history", false, "Discard a source tree without inspecting it")
	return cmd
}

func storageChown(socketPath, projectID *string) *cobra.Command {
	var generation int64
	cmd := &cobra.Command{
		Use:  "chown ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.ChangeOwner(ctx, &apiv1.ChangeOwnerRequest{
					IdempotencyKey: key, ProjectId: *projectID, ResourceId: args[0], ExpectedGeneration: generation,
				})
				if err != nil {
					return err
				}
				printResource(resp.GetResource())
				return nil
			})
		},
	}
	cmd.Flags().Int64Var(&generation, "generation", 0, "Expected resource generation")
	return cmd
}

func envBindCmd(socketPath, projectID *string) *cobra.Command {
	var resource, target, mode string
	var generation int64
	cmd := &cobra.Command{
		Use:  "bind ENVIRONMENT_ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.Bind(ctx, &apiv1.BindRequest{
					IdempotencyKey: key, ProjectId: *projectID, EnvironmentId: args[0], ResourceId: resource,
					MountTarget: target, AccessMode: mode, ExpectedResourceGeneration: generation,
				})
				if err != nil {
					return err
				}
				printBinding(resp.GetBinding())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&resource, "resource", "", "Storage resource id")
	cmd.Flags().StringVar(&target, "target", "", "Absolute mount target")
	cmd.Flags().StringVar(&mode, "mode", "", "READ_ONLY or EXCLUSIVE_RW")
	cmd.Flags().Int64Var(&generation, "generation", 0, "Expected resource generation")
	return cmd
}

func envUnbindCmd(socketPath, projectID *string) *cobra.Command {
	var generation int64
	cmd := &cobra.Command{
		Use:  "unbind BINDING_ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.Unbind(ctx, &apiv1.UnbindRequest{
					IdempotencyKey: key, ProjectId: *projectID, BindingId: args[0], ExpectedBindingGeneration: generation,
				})
				if err != nil {
					return err
				}
				printBinding(resp.GetBinding())
				return nil
			})
		},
	}
	cmd.Flags().Int64Var(&generation, "generation", 0, "Expected binding generation")
	return cmd
}

func envBindingsCmd(socketPath, projectID *string) *cobra.Command {
	return &cobra.Command{
		Use:  "bindings ENVIRONMENT_ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withStorage(*socketPath, func(ctx context.Context, client apiv1.StorageServiceClient) error {
				resp, err := client.ListBindings(ctx, &apiv1.ListBindingsRequest{ProjectId: *projectID, EnvironmentId: args[0]})
				if err != nil {
					return err
				}
				for _, row := range resp.GetBindings() {
					printBinding(row)
				}
				return nil
			})
		},
	}
}

func printResource(row *apiv1.StorageResource) {
	if row == nil {
		return
	}
	fmt.Printf("%s\t%s\t%s\t%d\n", row.GetId(), row.GetKind(), row.GetState(), row.GetGeneration())
}

func printBinding(row *apiv1.StorageBinding) {
	if row == nil {
		return
	}
	fmt.Printf("%s\t%s\t%s\t%s\t%d\n", row.GetId(), row.GetResourceId(), row.GetMountTarget(), row.GetState(), row.GetGeneration())
}

func withStorage(socketPath string, fn func(context.Context, apiv1.StorageServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := fn(context.Background(), apiv1.NewStorageServiceClient(conn)); err != nil {
		fmt.Fprintf(os.Stderr, "aic: %v\n", err)
		return err
	}
	return nil
}

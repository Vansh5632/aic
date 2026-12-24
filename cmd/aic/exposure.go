package main

import (
	"context"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func addExposure(root *cobra.Command, socketPath *string) {
	var projectID, networkID, key string
	var hostPort int64
	expose := &cobra.Command{
		Use:   "expose <alias> <port>",
		Short: "Expose an existing service on a local loopback port",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return err
			}
			return withExposure(*socketPath, func(ctx context.Context, client apiv1.ExposureServiceClient) error {
				resp, err := client.Expose(ctx, &apiv1.ExposeRequest{
					IdempotencyKey: key, ProjectId: projectID, Alias: args[0], ContainerPort: port,
					NetworkId: networkID, HostPort: hostPort,
				})
				if err != nil {
					return err
				}
				printExposure(resp.GetExposure())
				return nil
			})
		},
	}
	expose.Flags().StringVar(&projectID, "project", "", "Project id")
	expose.Flags().StringVar(&networkID, "network", "", "Network id when the alias is ambiguous")
	expose.Flags().Int64Var(&hostPort, "host-port", 0, "Requested host port")
	expose.Flags().StringVar(&key, "idempotency-key", "", "Idempotency key")
	root.AddCommand(expose)

	cmd := &cobra.Command{Use: "exposure", Short: "Inspect and retire exposures"}
	cmd.AddCommand(exposureList(socketPath), exposureGet(socketPath), exposureDisable(socketPath), exposureDelete(socketPath))
	root.AddCommand(cmd)
}

func exposureList(socketPath *string) *cobra.Command {
	var projectID string
	cmd := &cobra.Command{
		Use:  "list",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withExposure(*socketPath, func(ctx context.Context, client apiv1.ExposureServiceClient) error {
				resp, err := client.ListExposures(ctx, &apiv1.ListExposuresRequest{ProjectId: projectID})
				if err != nil {
					return err
				}
				for _, row := range resp.GetExposures() {
					printExposure(row)
				}
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&projectID, "project", "", "Project id")
	return cmd
}

func exposureGet(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "get <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withExposure(*socketPath, func(ctx context.Context, client apiv1.ExposureServiceClient) error {
				resp, err := client.GetExposure(ctx, &apiv1.GetExposureRequest{Id: args[0]})
				if err != nil {
					return err
				}
				printExposure(resp.GetExposure())
				return nil
			})
		},
	}
}

func exposureDisable(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:  "disable <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withExposure(*socketPath, func(ctx context.Context, client apiv1.ExposureServiceClient) error {
				resp, err := client.DisableExposure(ctx, &apiv1.DisableExposureRequest{Id: args[0], IdempotencyKey: key})
				if err != nil {
					return err
				}
				printExposure(resp.GetExposure())
				return nil
			})
		},
	}
	cmd.Flags().String("idempotency-key", "", "Idempotency key")
	return cmd
}

func exposureDelete(socketPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:  "delete <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withExposure(*socketPath, func(ctx context.Context, client apiv1.ExposureServiceClient) error {
				resp, err := client.DeleteExposure(ctx, &apiv1.DeleteExposureRequest{Id: args[0], IdempotencyKey: key})
				if err != nil {
					return err
				}
				printExposure(resp.GetExposure())
				return nil
			})
		},
	}
	cmd.Flags().String("idempotency-key", "", "Idempotency key")
	return cmd
}

func printExposure(row *apiv1.ServiceExposure) {
	fmt.Printf("%s %s %s %s:%d\n", row.GetId(), row.GetDesiredState(), row.GetObservedState(), row.GetBindAddr(), row.GetHostPort())
}

func withExposure(socketPath string, fn func(context.Context, apiv1.ExposureServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	return fn(context.Background(), apiv1.NewExposureServiceClient(conn))
}

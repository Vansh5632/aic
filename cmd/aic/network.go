package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func addNetwork(root *cobra.Command, socketPath *string) {
	cmd := &cobra.Command{Use: "network", Short: "Create, bind, and inspect project networks"}
	var projectID string
	cmd.PersistentFlags().StringVar(&projectID, "project", "", "Project id")
	cmd.PersistentFlags().String("idempotency-key", "", "Idempotency key")
	cmd.AddCommand(networkCreate(socketPath, &projectID), networkDelete(socketPath), networkRecover(socketPath), networkBind(socketPath, &projectID), networkUnbind(socketPath, &projectID), networkInspect(socketPath), serviceDeclare(socketPath, &projectID))
	root.AddCommand(cmd)
}

func networkCreate(socketPath, projectID *string) *cobra.Command {
	var name, profile string
	cmd := &cobra.Command{
		Use:  "create",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.CreateNetwork(ctx, &apiv1.CreateNetworkRequest{
					IdempotencyKey: key, ProjectId: *projectID, Name: name, Profile: profile,
				})
				if err != nil {
					return err
				}
				fmt.Printf("%s %s %s\n", resp.GetNetwork().GetId(), resp.GetNetwork().GetState(), resp.GetNetwork().GetProfile())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Network name")
	cmd.Flags().StringVar(&profile, "profile", "", "INTERNAL or INTERNET_ENABLED")
	return cmd
}

func networkDelete(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "delete <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.DeleteNetwork(ctx, &apiv1.DeleteNetworkRequest{Id: args[0], IdempotencyKey: key})
				if err != nil {
					return err
				}
				fmt.Printf("%s %s\n", resp.GetNetwork().GetId(), resp.GetNetwork().GetState())
				return nil
			})
		},
	}
}

func networkRecover(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "recover <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, _ := cmd.Flags().GetString("idempotency-key")
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.RecoverNetwork(ctx, &apiv1.RecoverNetworkRequest{Id: args[0], IdempotencyKey: key})
				if err != nil {
					return err
				}
				n := resp.GetNetwork()
				fmt.Printf("%s %s generation=%d quarantined=%v\n", n.GetId(), n.GetState(), n.GetGeneration(), n.GetQuarantined())
				return nil
			})
		},
	}
}

func networkBind(socketPath, projectID *string) *cobra.Command {
	var envID, networkID, role string
	cmd := &cobra.Command{
		Use:  "bind",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.BindNetwork(ctx, &apiv1.BindNetworkRequest{
					ProjectId: *projectID, EnvironmentId: envID, NetworkId: networkID, Role: role,
				})
				if err != nil {
					return err
				}
				fmt.Printf("%s %s\n", resp.GetId(), resp.GetState())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&envID, "env", "", "Environment id")
	cmd.Flags().StringVar(&networkID, "network", "", "Network id")
	cmd.Flags().StringVar(&role, "role", "", "PRIVATE or SHARED")
	return cmd
}

func networkUnbind(socketPath, projectID *string) *cobra.Command {
	var envID, networkID string
	cmd := &cobra.Command{
		Use:  "unbind",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.UnbindNetwork(ctx, &apiv1.UnbindNetworkRequest{
					ProjectId: *projectID, EnvironmentId: envID, NetworkId: networkID,
				})
				if err != nil {
					return err
				}
				fmt.Printf("%s %s\n", resp.GetId(), resp.GetState())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&envID, "env", "", "Environment id")
	cmd.Flags().StringVar(&networkID, "network", "", "Network id")
	return cmd
}

func networkInspect(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "inspect <id>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.InspectNetwork(ctx, &apiv1.InspectNetworkRequest{Id: args[0]})
				if err != nil {
					return err
				}
				n := resp.GetNetwork()
				fmt.Printf("%s %s %s generation=%d quarantined=%v\n", n.GetId(), n.GetName(), n.GetState(), n.GetGeneration(), n.GetQuarantined())
				return nil
			})
		},
	}
}

func serviceDeclare(socketPath, projectID *string) *cobra.Command {
	var envID, networkID, protocol, path, alias string
	var port, status int64
	cmd := &cobra.Command{
		Use:  "service",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withNetwork(*socketPath, func(ctx context.Context, client apiv1.NetworkServiceClient) error {
				resp, err := client.DeclareService(ctx, &apiv1.DeclareServiceRequest{
					ProjectId: *projectID, EnvironmentId: envID, NetworkId: networkID,
					Port: port, Protocol: protocol, Path: path, Alias: alias, SuccessStatus: status,
				})
				if err != nil {
					return err
				}
				fmt.Printf("%s %s\n", resp.GetId(), resp.GetAlias())
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&envID, "env", "", "Environment id")
	cmd.Flags().StringVar(&networkID, "network", "", "Network id")
	cmd.Flags().StringVar(&protocol, "protocol", "", "Protocol")
	cmd.Flags().StringVar(&path, "path", "", "Readiness path")
	cmd.Flags().StringVar(&alias, "alias", "", "Alias")
	cmd.Flags().Int64Var(&port, "port", 0, "Port")
	cmd.Flags().Int64Var(&status, "success-status", 0, "HTTP status that counts as ready")
	return cmd
}

func withNetwork(socketPath string, fn func(context.Context, apiv1.NetworkServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := fn(context.Background(), apiv1.NewNetworkServiceClient(conn)); err != nil {
		return err
	}
	return nil
}

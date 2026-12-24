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

func addBackup(root *cobra.Command, socketPath *string) {
	cmd := &cobra.Command{Use: "backup", Short: "Create and inspect whole-platform exports"}
	cmd.AddCommand(backupCreate(socketPath), backupList(socketPath), backupGet(socketPath))
	root.AddCommand(cmd)
}

func backupCreate(socketPath *string) *cobra.Command {
	var accept []string
	cmd := &cobra.Command{
		Use:  "create NAME",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withBackup(*socketPath, func(ctx context.Context, client apiv1.BackupServiceClient) error {
				resp, err := client.CreateBackup(ctx, &apiv1.CreateBackupRequest{Name: args[0], AcceptMissing: accept})
				if err != nil {
					return err
				}
				id := resp.GetExport().GetId()
				for {
					got, err := client.GetBackup(ctx, &apiv1.GetBackupRequest{Id: id})
					if err != nil {
						return err
					}
					state := got.GetExport().GetState()
					if state == "AVAILABLE" {
						fmt.Printf("%s\t%s\n", id, state)
						return nil
					}
					if state == "FAILED" {
						return fmt.Errorf("export failed: %s", got.GetExport().GetFailure())
					}
					time.Sleep(200 * time.Millisecond)
				}
			})
		},
	}
	cmd.Flags().StringArrayVar(&accept, "accept-missing", nil, "Damaged resource id accepted as an omission")
	return cmd
}

func backupList(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "list",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return withBackup(*socketPath, func(ctx context.Context, client apiv1.BackupServiceClient) error {
				resp, err := client.ListBackups(ctx, &apiv1.ListBackupsRequest{})
				if err != nil {
					return err
				}
				for _, row := range resp.GetExports() {
					fmt.Printf("%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetState())
				}
				return nil
			})
		},
	}
}

func backupGet(socketPath *string) *cobra.Command {
	return &cobra.Command{
		Use:  "get ID",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withBackup(*socketPath, func(ctx context.Context, client apiv1.BackupServiceClient) error {
				resp, err := client.GetBackup(ctx, &apiv1.GetBackupRequest{Id: args[0]})
				if err != nil {
					return err
				}
				row := resp.GetExport()
				fmt.Printf("%s\t%s\t%s\t%s\n", row.GetId(), row.GetName(), row.GetState(), row.GetFailure())
				return nil
			})
		},
	}
}

func withBackup(socketPath string, fn func(context.Context, apiv1.BackupServiceClient) error) error {
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := fn(context.Background(), apiv1.NewBackupServiceClient(conn)); err != nil {
		fmt.Fprintf(os.Stderr, "aic: %v\n", err)
		return err
	}
	return nil
}

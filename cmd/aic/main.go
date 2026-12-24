package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	apiv1 "github.com/vansh5632/aic/gen/go/api/v1"
	"github.com/vansh5632/aic/internal/buildinfo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	if err := newRoot().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRoot() *cobra.Command {
	var socketPath string
	root := &cobra.Command{
		Use:           "aic",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&socketPath, "socket", "/run/aic/aicd.sock", "Unix socket of the running aicd")
	addCatalog(root, &socketPath)
	addRuntime(root, &socketPath)
	addStorage(root, &socketPath)
	addNetwork(root, &socketPath)
	addExposure(root, &socketPath)
	addBackup(root, &socketPath)
	root.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the client version and the daemon version",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := printVersion(socketPath); err != nil {
				fmt.Fprintf(os.Stderr, "aic: %v\n", err)
				return err
			}
			return nil
		},
	})
	return root
}

func printVersion(socketPath string) error {
	if socketPath == "" {
		return fmt.Errorf("socket path is empty")
	}
	conn, err := grpc.NewClient("unix://"+socketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial aicd: %w", err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := apiv1.NewAicServiceClient(conn).Version(ctx, &apiv1.VersionRequest{})
	if err != nil {
		return fmt.Errorf("version call: %w", err)
	}

	fmt.Printf("client %s\n", buildinfo.Version)
	fmt.Printf("daemon %s (%s)\n", resp.GetVersion(), resp.GetCommit())
	return nil
}

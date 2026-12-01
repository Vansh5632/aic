package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/vansh5632/aic/internal/admission"
	"github.com/vansh5632/aic/internal/api"
	"github.com/vansh5632/aic/internal/buildinfo"
	"github.com/vansh5632/aic/internal/store"
)

func main() {
	socketPath := flag.String("socket", "/run/aic/aicd.sock", "Unix socket to listen on")
	dbPath := flag.String("db", "/var/lib/aic/aic.db", "SQLite database path")
	migrationsDir := flag.String("migrations", "migrations", "Directory of SQL migrations")
	flag.Parse()
	if err := run(*socketPath, *dbPath, *migrationsDir); err != nil {
		log.Fatal(err)
	}
}

func run(socketPath, dbPath, migrationsDir string) error {
	if socketPath == "" {
		return errors.New("socket path is empty")
	}
	if err := prepareSocket(socketPath); err != nil {
		return err
	}

	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if err := os.Chmod(socketPath, 0o660); err != nil {
		_ = lis.Close()
		return fmt.Errorf("chmod socket: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		_ = lis.Close()
		return fmt.Errorf("create database directory: %w", err)
	}
	db, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		_ = lis.Close()
		return err
	}
	defer db.Close()
	catalog := admission.New(db)
	if err := catalog.ReconcileIncomplete(context.Background()); err != nil {
		_ = lis.Close()
		return err
	}
	srv := api.NewGRPCServer(api.BuildInfo{Version: buildinfo.Version, Commit: buildinfo.Commit}, catalog)
	log.Printf("listening on %s", socketPath)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(lis)
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	case <-sig:
		srv.GracefulStop()
		return nil
	}
}

// prepareSocket creates the socket directory and removes a leftover socket.
// A non-socket file at the same path is left in place and reported.
func prepareSocket(socketPath string) error {
	dir := filepath.Dir(socketPath)
	_, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create socket directory: %w", err)
		}
		// MkdirAll applies the process umask. Chmod the directory this call
		// created. An existing parent, such as /tmp, is left unchanged.
		if dir != "." {
			if err := os.Chmod(dir, 0o750); err != nil {
				return fmt.Errorf("chmod socket directory: %w", err)
			}
		}
	case err != nil:
		return fmt.Errorf("stat socket directory: %w", err)
	}
	info, err := os.Lstat(socketPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", socketPath)
	}
	if err := os.Remove(socketPath); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}

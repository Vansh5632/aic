package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/vansh5632/aic/internal/backup"
	"github.com/vansh5632/aic/internal/storage"
)

func runRestore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	from := fs.String("from", "", "Export directory")
	db := fs.String("db", "", "Database path to create")
	migrations := fs.String("migrations", "", "Directory of SQL migrations")
	storageRoot := fs.String("storage-root", "", "Host directory that will hold project storage")
	caDir := fs.String("ca-dir", "", "Directory of the host certificate authority")
	socket := fs.String("socket", "", "Unix socket a running daemon would answer on")
	remapUser := fs.String("remap-user", "", "Subordinate user, or none")
	uidBase := fs.Uint("project-uid-base", 0, "First container user id allocated to a project")
	gidBase := fs.Uint("project-gid-base", 0, "First container group id allocated to a project")
	idCount := fs.Uint("project-id-count", 0, "How many container user and group ids may be allocated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *db == "" || *migrations == "" || *storageRoot == "" || *caDir == "" || *socket == "" || *remapUser == "" || *uidBase == 0 || *gidBase == 0 || *idCount == 0 {
		return fmt.Errorf("restore flags are required")
	}
	remap, err := loadRemap(*remapUser)
	if err != nil {
		return err
	}
	return backup.Restore(context.Background(), backup.RestoreInput{
		From: *from, DB: *db, Migrations: *migrations, StorageRoot: *storageRoot,
		CADir: *caDir, Socket: *socket,
		Remap: storage.OwnerMap{
			Enabled: remap.Enabled, SubuidStart: remap.SubuidStart, SubuidCount: remap.SubuidCount,
			SubgidStart: remap.SubgidStart, SubgidCount: remap.SubgidCount,
		},
		UIDBase: uint32(*uidBase), GIDBase: uint32(*gidBase), IDCount: uint32(*idCount),
	})
}

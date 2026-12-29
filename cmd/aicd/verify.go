package main

import (
	"flag"
	"fmt"

	"github.com/vansh5632/aic/internal/backup"
)

func runVerifyBackup(args []string) error {
	fs := flag.NewFlagSet("verify-backup", flag.ContinueOnError)
	from := fs.String("from", "", "Export directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" {
		return fmt.Errorf("verify-backup --from is required")
	}
	man, err := backup.Verify(*from)
	if err != nil {
		return err
	}
	fmt.Printf("export %s verified\n", man.GetExportId())
	return nil
}

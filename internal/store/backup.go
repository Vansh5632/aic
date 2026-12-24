package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"

	"github.com/mattn/go-sqlite3"
)

// BackupTo copies this database to dest with the Online Backup API, then
// switches the copy out of WAL so dest is one file. The pool has one
// connection, so this must not run inside another query.
func (db *DB) BackupTo(ctx context.Context, dest string) error {
	if dest == "" {
		return fmt.Errorf("backup destination is empty")
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("backup destination %s already exists", dest)
	}
	src, err := db.SQL.Conn(ctx)
	if err != nil {
		return err
	}
	defer src.Close()
	dstSQL, err := sql.Open(driverName, dest)
	if err != nil {
		return err
	}
	dstSQL.SetMaxOpenConns(1)
	defer dstSQL.Close()
	dst, err := dstSQL.Conn(ctx)
	if err != nil {
		return err
	}
	err = src.Raw(func(srcRaw any) error {
		return dst.Raw(func(dstRaw any) error {
			srcConn := srcRaw.(*sqlite3.SQLiteConn)
			dstConn := dstRaw.(*sqlite3.SQLiteConn)
			bk, err := dstConn.Backup("main", srcConn, "main")
			if err != nil {
				return err
			}
			for {
				done, err := bk.Step(64)
				if err != nil {
					_ = bk.Finish()
					return err
				}
				if done {
					break
				}
			}
			if err := bk.Finish(); err != nil {
				return err
			}
			if _, err := dstConn.Exec("PRAGMA wal_checkpoint(TRUNCATE)", nil); err != nil {
				return err
			}
			_, err = dstConn.Exec("PRAGMA journal_mode=DELETE", nil)
			return err
		})
	})
	_ = dst.Close()
	if err != nil {
		_ = os.Remove(dest)
		return err
	}
	_ = os.Remove(dest + "-wal")
	_ = os.Remove(dest + "-shm")
	return nil
}

// SealCopy checkpoints path and switches it out of WAL so it is one file.
func SealCopy(path string) error {
	sqlDB, err := sql.Open(driverName, path)
	if err != nil {
		return err
	}
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(raw any) error {
		c := raw.(*sqlite3.SQLiteConn)
		if _, err := c.Exec("PRAGMA wal_checkpoint(TRUNCATE)", nil); err != nil {
			return err
		}
		_, err := c.Exec("PRAGMA journal_mode=DELETE", nil)
		return err
	})
}

// AppliedMigrations returns the migration filenames recorded in the database.
func (db *DB) AppliedMigrations(ctx context.Context) ([]string, error) {
	rows, err := db.SQL.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

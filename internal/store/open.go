// Package store owns the SQLite connection, migrations, and generated queries.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mattn/go-sqlite3"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// DuplicateNamesError is returned when migration 002 would index two live names.
type DuplicateNamesError struct {
	Pairs []string
}

func (e *DuplicateNamesError) Error() string {
	return "duplicate environment names: " + strings.Join(e.Pairs, ", ")
}

const driverName = "sqlite3_aic"

func init() {
	sql.Register(driverName, &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			pragmas := []string{
				"PRAGMA journal_mode=WAL",
				"PRAGMA synchronous=FULL",
				"PRAGMA foreign_keys=ON",
				"PRAGMA busy_timeout=5000",
			}
			for _, pragma := range pragmas {
				if _, err := conn.Exec(pragma, nil); err != nil {
					return fmt.Errorf("%s: %w", pragma, err)
				}
			}
			return verifyPragmas(conn)
		},
	})
}

func verifyPragmas(conn *sqlite3.SQLiteConn) error {
	mode, err := pragmaValue(conn, "PRAGMA journal_mode")
	if err != nil {
		return err
	}
	if !strings.EqualFold(fmt.Sprint(mode), "wal") {
		return fmt.Errorf("journal_mode = %v, want wal", mode)
	}
	sync, err := pragmaValue(conn, "PRAGMA synchronous")
	if err != nil {
		return err
	}
	if fmt.Sprint(sync) != "2" {
		return fmt.Errorf("synchronous = %v, want 2 (FULL)", sync)
	}
	fk, err := pragmaValue(conn, "PRAGMA foreign_keys")
	if err != nil {
		return err
	}
	if fmt.Sprint(fk) != "1" {
		return fmt.Errorf("foreign_keys = %v, want 1", fk)
	}
	busy, err := pragmaValue(conn, "PRAGMA busy_timeout")
	if err != nil {
		return err
	}
	if fmt.Sprint(busy) != "5000" {
		return fmt.Errorf("busy_timeout = %v, want 5000", busy)
	}
	return nil
}

func pragmaValue(conn *sqlite3.SQLiteConn, query string) (driver.Value, error) {
	rows, err := conn.Query(query, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", query, err)
	}
	defer rows.Close()
	dest := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(dest); err != nil {
		return nil, fmt.Errorf("%s: %w", query, err)
	}
	return dest[0], nil
}

// DB is the process-wide metadata connection.
type DB struct {
	SQL *sql.DB
}

// Open opens path and applies migrations from dir. Startup fails when a
// required SQLite setting did not apply, or when the database records a
// migration that dir does not contain.
func Open(path, migrationsDir string) (*DB, error) {
	if path == "" {
		return nil, fmt.Errorf("database path is empty")
	}
	if migrationsDir == "" {
		return nil, fmt.Errorf("migrations directory is empty")
	}
	sqlDB, err := sql.Open(driverName, path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	db := &DB{SQL: sqlDB}
	if err := db.migrate(context.Background(), migrationsDir); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return db, nil
}

// Close closes the connection.
func (db *DB) Close() error {
	return db.SQL.Close()
}

// Queries returns queries bound to the pool.
func (db *DB) Queries() *sqlcgen.Queries {
	return sqlcgen.New(db.SQL)
}

// WithTx runs fn inside one transaction.
func (db *DB) WithTx(ctx context.Context, fn func(*sqlcgen.Queries) error) error {
	tx, err := db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(sqlcgen.New(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// WithImmediateTx runs fn inside BEGIN IMMEDIATE so writers serialize before the body reads.
func (db *DB) WithImmediateTx(ctx context.Context, fn func(*sqlcgen.Queries) error) error {
	conn, err := db.SQL.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := fn(sqlcgen.New(conn)); err != nil {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func (db *DB) migrate(ctx context.Context, dir string) error {
	if _, err := db.SQL.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	known := make(map[string]bool, len(names))
	for _, name := range names {
		known[name] = true
	}
	applied, err := db.AppliedMigrations(ctx)
	if err != nil {
		return err
	}
	for _, name := range applied {
		if !known[name] {
			return fmt.Errorf("unknown migration %s", name)
		}
	}
	for _, name := range names {
		var present int
		if err := db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if err := db.precheck(ctx, name); err != nil {
			return err
		}
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if err := db.applyMigration(ctx, name, string(body)); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) precheck(ctx context.Context, name string) error {
	if name != "002_m3.sql" {
		return nil
	}
	rows, err := db.SQL.QueryContext(ctx, `
		SELECT project_id, name FROM environments
		WHERE NOT (desired_state = 'DELETED' AND observed_state = 'ABSENT')
		GROUP BY project_id, name
		HAVING COUNT(*) > 1
		ORDER BY project_id, name`)
	if err != nil {
		return fmt.Errorf("name precheck: %w", err)
	}
	defer rows.Close()
	var pairs []string
	for rows.Next() {
		var projectID, envName string
		if err := rows.Scan(&projectID, &envName); err != nil {
			return err
		}
		pairs = append(pairs, projectID+"/"+envName)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(pairs) > 0 {
		return &DuplicateNamesError{Pairs: pairs}
	}
	return nil
}

func (db *DB) applyMigration(ctx context.Context, name, script string) error {
	if strings.ContainsAny(name, "'\n\r;") {
		return fmt.Errorf("migration name %q is not safe to embed", name)
	}
	wrapped := "BEGIN;\n" + script + "\nINSERT INTO schema_migrations (version, applied_at) VALUES ('" + name + "', datetime('now'));\nCOMMIT;\n"
	conn, err := db.SQL.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(raw any) error {
		sqliteConn := raw.(*sqlite3.SQLiteConn)
		if _, err := sqliteConn.Exec(wrapped, nil); err != nil {
			_, _ = sqliteConn.Exec("ROLLBACK;", nil)
			return fmt.Errorf("migrate %s: %w", name, err)
		}
		return nil
	})
}

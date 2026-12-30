// Package db holds the schema of Giteon's own database. It never touches Forgejo's.
package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var embedded embed.FS

// Any number, as long as every giteond uses the same.
const migrationLock = 0x67697465

// Migrate brings the database up to this program's schema, all of it or nothing. It refuses a database that a
// newer program has changed, and one whose migrations differ from this program's.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	files, err := fs.Sub(embedded, "migrations")
	if err != nil {
		return err
	}
	return migrate(ctx, pool, files)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, files fs.FS) error {
	names, err := fs.Glob(files, "*.sql") // sorted
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS migrations (
			name text PRIMARY KEY, sha256 bytea NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT name, sha256 FROM migrations ORDER BY name")
		if err != nil {
			return err
		}
		type migration struct {
			Name   string
			SHA256 []byte
		}
		applied, err := pgx.CollectRows(rows, pgx.RowToStructByPos[migration])
		if err != nil {
			return err
		}
		if len(applied) > len(names) {
			return fmt.Errorf("the database has the migration %s, which this program doesn't know", applied[len(names)].Name)
		}
		for i, name := range names {
			sql, err := fs.ReadFile(files, name)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(sql)
			if i < len(applied) {
				if applied[i].Name != name || !bytes.Equal(applied[i].SHA256, sum[:]) {
					return fmt.Errorf("the migration %s differs from the database's %s", name, applied[i].Name)
				}
				continue
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO migrations (name, sha256) VALUES ($1, $2)", name, sum[:]); err != nil {
				return err
			}
		}
		return nil
	})
}

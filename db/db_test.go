package db

import (
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/internal/pgtest"
)

func TestMain(m *testing.M) { pgtest.Run(m) }

func tables(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var names string
	if err := pool.QueryRow(t.Context(), "SELECT coalesce(string_agg(tablename, ' ' ORDER BY tablename), '') FROM pg_tables WHERE schemaname = 'public'").Scan(&names); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestMigrate(t *testing.T) {
	pool := pgtest.New(t)
	// Several at the same time, as when two giteonds start.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := Migrate(t.Context(), pool); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := tables(t, pool); got != "agent_access agent_use agents changes followed grants leases migrations pull_requests records refs sessions task_agents tasks" {
		t.Errorf("tables = %q", got)
	}
}

func TestMigrateRefuses(t *testing.T) {
	one := &fstest.MapFile{Data: []byte("CREATE TABLE a (); CREATE TABLE b ();")}
	two := &fstest.MapFile{Data: []byte("CREATE TABLE c ();")}
	start := fstest.MapFS{"0001.sql": one, "0002.sql": two}
	for name, tc := range map[string]struct {
		next         fstest.MapFS
		want, tables string
	}{
		"control: one more": {fstest.MapFS{"0001.sql": one, "0002.sql": two, "0003.sql": {Data: []byte("CREATE TABLE d ();")}}, "", "a b c d migrations"},
		"an older program":  {fstest.MapFS{"0001.sql": one}, "0002.sql, which this program doesn't know", "a b c migrations"},
		"a changed file":    {fstest.MapFS{"0001.sql": one, "0002.sql": one}, "0002.sql differs", "a b c migrations"},
		"a file in between": {fstest.MapFS{"0001.sql": one, "00015.sql": two, "0002.sql": two}, "differs", "a b c migrations"},
		// Nothing of a failed update stays, so the older program still works.
		"a broken second one": {fstest.MapFS{"0001.sql": one, "0002.sql": two, "0003.sql": {Data: []byte("CREATE TABLE d ();")}, "0004.sql": {Data: []byte("CREATE TABEL e ();")}}, "0004.sql", "a b c migrations"},
	} {
		t.Run(name, func(t *testing.T) {
			pool := pgtest.New(t)
			if err := migrate(t.Context(), pool, start); err != nil {
				t.Fatal(err)
			}
			err := migrate(t.Context(), pool, tc.next)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if got := tables(t, pool); got != tc.tables {
				t.Errorf("tables = %q, want %q", got, tc.tables)
			}
		})
	}
}

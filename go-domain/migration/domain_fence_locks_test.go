package migration

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Installations provisioned before the grant policy included the selector
// fence locks must be repaired by an ordinary schema migration on upgrade.
func TestDomainFenceLocksMigrationRepairsExistingInstall(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const role = "news_domain_runtime"
	var exists bool
	if err = admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, role).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Skip("news_domain_runtime already exists on this server; refusing to modify a shared role")
	}
	schema := fmt.Sprintf("fence_locks_%d", time.Now().UnixNano())
	ident := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	if _, err = admin.Exec(ctx, "CREATE ROLE "+ident(role)+" NOLOGIN NOINHERIT; CREATE SCHEMA "+ident(schema)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+ident(schema)+" CASCADE")
		// Other packages migrate their own schemas against the same server in
		// parallel; while this role exists, migration 030 grants to it there
		// too. Retry until those concurrent grants have been revoked.
		var err error
		for attempt := 0; attempt < 20; attempt++ {
			if _, err = admin.Exec(ctx, "DROP OWNED BY "+ident(role)+"; DROP ROLE "+ident(role)); err == nil {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
		t.Errorf("drop fixture role: %v", err)
	}()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	granted := func() bool {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT has_column_privilege($1, $2, 'id', 'UPDATE') AND has_column_privilege($1, $3, 'id', 'UPDATE')`,
			role, schema+".article_ingestion_runs", schema+".sources").Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	ran := func(r Result) bool {
		for _, item := range r.MigrationsRun {
			if item["id"] == "030_domain_fence_locks" {
				return true
			}
		}
		return false
	}
	first, err := Run(ctx, pool, true, false)
	if err != nil || len(first.Errors) > 0 || !ran(first) || !granted() {
		t.Fatalf("fresh migration must grant fence locks: ran=%v err=%v %+v", ran(first), err, first.Errors)
	}
	// Simulate an installation provisioned by an older release.
	if _, err = pool.Exec(ctx, "REVOKE UPDATE (id) ON "+ident(schema)+".article_ingestion_runs FROM "+ident(role)); err != nil {
		t.Fatal(err)
	}
	upgrade, err := Run(ctx, pool, true, false)
	if err != nil || len(upgrade.Errors) > 0 || !ran(upgrade) || !granted() {
		t.Fatalf("upgrade must repair fence locks: ran=%v err=%v %+v", ran(upgrade), err, upgrade.Errors)
	}
	again, err := Run(ctx, pool, true, false)
	if err != nil || ran(again) {
		t.Fatalf("repaired grants must not rerun: %+v %v", again, err)
	}
}

package main

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-tools/managedsetup"
	"github.com/jackc/pgx/v5"
)

func TestWithoutExistingRolesKeepsEverythingElse(t *testing.T) {
	dir := t.TempDir()
	dump := strings.Join([]string{
		`\restrict abc`,
		`CREATE ROLE news_owner;`,
		`ALTER ROLE news_owner WITH SUPERUSER LOGIN PASSWORD 'SCRAM-SHA-256$fixture';`,
		`CREATE ROLE news_web_runtime;`,
		`CREATE ROLE "Mixed Case";`,
		`\connect newsdb`,
		`CREATE ROLE news_owner;`,
		`SELECT 1;`,
	}, "\n")
	in, out := filepath.Join(dir, "in.sql"), filepath.Join(dir, "out.sql")
	if err := os.WriteFile(in, []byte(dump), 0600); err != nil {
		t.Fatal(err)
	}
	if err := withoutExistingRoles(in, out, map[string]bool{"news_owner": true, `"Mixed Case"`: true}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`\restrict abc`,
		`ALTER ROLE news_owner WITH SUPERUSER LOGIN PASSWORD 'SCRAM-SHA-256$fixture';`,
		`CREATE ROLE news_web_runtime;`,
		`\connect newsdb`,
		`CREATE ROLE news_owner;`,
		`SELECT 1;`,
	}, "\n")
	if string(got) != want {
		t.Fatalf("filtered dump:\n%s", got)
	}
	if err = withoutExistingRoles(in, filepath.Join(dir, "again.sql"), map[string]bool{"someone_else": true}); err == nil {
		t.Fatal("dump without the installer owner accepted")
	}
}

// TestPostgresUpgradePostgresFixture provisions a complete managed
// installation on a disposable PostgreSQL 17 server, upgrades it into a
// disposable, freshly initialised PostgreSQL 18 server and checks that the
// installation runs there unchanged. Both servers must be dedicated fixtures:
// the test creates and drops the fixed installation roles and databases.
func TestPostgresUpgradePostgresFixture(t *testing.T) {
	sourceURL, targetURL := os.Getenv("NEWS_PG_UPGRADE_TEST_SOURCE_URL"), os.Getenv("NEWS_PG_UPGRADE_TEST_TARGET_URL")
	if sourceURL == "" || targetURL == "" {
		t.Skip("dedicated PostgreSQL 17 and 18 upgrade fixtures not configured")
	}
	src, err := url.Parse(sourceURL)
	if err != nil || src.Path != "/postgres" {
		t.Fatal("upgrade source fixture must name its postgres database")
	}
	dst, err := url.Parse(targetURL)
	if err != nil || dst.Hostname() != "127.0.0.1" || dst.Path != "/postgres" {
		t.Fatal("upgrade target fixture must be an explicit loopback postgres database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	admins := map[string]*pgx.Conn{}
	for name, dsn := range map[string]string{"source": sourceURL, "target": targetURL} {
		conn, e := pgx.Connect(ctx, dsn)
		if e != nil {
			t.Fatalf("%s fixture: %v", name, e)
		}
		defer conn.Close(context.Background())
		var major int
		var clean bool
		if e = conn.QueryRow(ctx, `SELECT current_setting('server_version_num')::integer/10000, NOT EXISTS(SELECT 1 FROM pg_database WHERE datname NOT IN ('postgres','template0','template1')) AND NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname !~ '^pg_' AND oid <> 10)`).Scan(&major, &clean); e != nil || !clean {
			t.Fatalf("%s fixture must be a clean disposable server", name)
		}
		if want := map[string]int{"source": 17, "target": 18}[name]; major != want {
			t.Fatalf("%s fixture runs PostgreSQL %d, want %d", name, major, want)
		}
		admins[name] = conn
	}
	dir := t.TempDir()
	l := managedsetup.Layout{Setup: filepath.Join(dir, "setup"), Web: filepath.Join(dir, "web"), Domain: filepath.Join(dir, "domain"), Background: filepath.Join(dir, "background"), Extractor: filepath.Join(dir, "extractor"), Postgres: filepath.Join(dir, "pg"), LegacyPostgres: filepath.Join(dir, "pg-legacy"), PostgresSecrets: filepath.Join(dir, "pg-secret"), WebUID: -1, DomainUID: -1, BackgroundUID: -1, ExtractorUID: -1}
	for _, path := range []string{l.Postgres, l.LegacyPostgres} {
		if err = os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = managedsetup.Prepare(l, "https://fixture.invalid"); err != nil {
		t.Fatal(err)
	}
	s, err := managedsetup.ReadState(l.Setup)
	if err != nil {
		t.Fatal(err)
	}
	for name, conn := range admins {
		var statement string
		if err = conn.QueryRow(ctx, `SELECT format('CREATE ROLE news_owner LOGIN SUPERUSER PASSWORD %L',$1::text)`, s.Passwords["owner"]).Scan(&statement); err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s owner creation failed", name)
		}
	}
	defer func() {
		cleanup, c := context.WithTimeout(context.Background(), 20*time.Second)
		defer c()
		for name, conn := range admins {
			for _, db := range []string{"newsdb", "schedulerdb"} {
				if _, e := conn.Exec(cleanup, "DROP DATABASE IF EXISTS "+pgx.Identifier{db}.Sanitize()+" WITH (FORCE)"); e != nil {
					t.Errorf("%s database cleanup failed", name)
				}
			}
			for _, role := range []string{"news_web_runtime", "news_domain_runtime", "news_worker_runtime", "news_execution_runtime", "news_ingestion_runtime", "news_processing_runtime", "scheduler_runtime", "news_ingestion_fence_owner", "news_processing_fence_owner", "news_owner"} {
				if _, e := conn.Exec(cleanup, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()); e != nil {
					t.Errorf("%s role cleanup failed: %s", name, role)
				}
			}
		}
	}()
	if err = provisionAt(ctx, l, src.Host); err != nil {
		t.Fatalf("PostgreSQL 17 provision: %v", err)
	}
	news17, err := connectAt(ctx, s, "newsdb", src.Host)
	if err != nil {
		t.Fatal(err)
	}
	const sentinel = `CREATE TABLE public.upgrade_sentinel(id bigserial PRIMARY KEY, body text NOT NULL, payload jsonb NOT NULL);
INSERT INTO public.upgrade_sentinel(body,payload) SELECT 'Вечерние новости ' || g, jsonb_build_object('n', g) FROM generate_series(1,250) g;`
	if _, err = news17.Exec(ctx, sentinel); err != nil {
		t.Fatal(err)
	}
	news17.Close()

	// The PostgreSQL 17 image initialised the old volume; the PostgreSQL 18
	// image has initialised the new one. Prepare must hold the install back.
	if err = os.WriteFile(filepath.Join(l.LegacyPostgres, "PG_VERSION"), []byte("17\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = managedsetup.Prepare(l, s.Site); err == nil {
		t.Fatal("PostgreSQL 18 provisioning allowed before the upgrade")
	}
	if err = provisionAt(ctx, l, dst.Host); err == nil {
		t.Fatal("fresh PostgreSQL 18 provisioning allowed over PostgreSQL 17 data")
	}
	runtime, err := pgx.Connect(ctx, roleDSN(src, "news_web_runtime", s.Passwords["web"], "newsdb", true))
	if err != nil {
		t.Fatal(err)
	}
	if err = upgradePostgres(ctx, l, src.Host, dst.Host); err == nil {
		t.Fatal("upgrade ran while a runtime was connected")
	}
	runtime.Close(ctx)
	time.Sleep(200 * time.Millisecond)

	if err = upgradePostgres(ctx, l, src.Host, dst.Host); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(l.Setup, "postgres-upgrade.json"))
	if err != nil {
		t.Fatal("upgrade not recorded")
	}
	var record managedsetup.PostgresUpgradeRecord
	if err = json.Unmarshal(raw, &record); err != nil || record.FromMajor != "17" || record.ToMajor != "18" || record.Rows < 250 || record.Databases < 3 {
		t.Fatalf("upgrade record %s", raw)
	}
	if err = upgradePostgres(ctx, l, src.Host, dst.Host); err == nil {
		t.Fatal("second upgrade accepted")
	}
	if _, err = managedsetup.Prepare(l, s.Site); err != nil {
		t.Fatalf("prepare after upgrade: %v", err)
	}
	if err = provisionAt(ctx, l, dst.Host); err != nil {
		t.Fatalf("provision on PostgreSQL 18 after upgrade: %v", err)
	}
	for key, role := range roleNames {
		db := "newsdb"
		if key == "scheduler" {
			db = "schedulerdb"
		}
		conn, e := pgx.Connect(ctx, roleDSN(dst, role, s.Passwords[key], db, key != "scheduler"))
		if e != nil {
			t.Fatalf("runtime role %s cannot log in to PostgreSQL 18", key)
		}
		if key == "web" {
			if _, e = conn.Exec(ctx, `SELECT * FROM integration_credentials`); e == nil {
				t.Error("web runtime gained access to integration credentials")
			}
		}
		conn.Close(ctx)
	}
	news18, err := connectAt(ctx, s, "newsdb", dst.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer news18.Close()
	var rows, next int64
	var body string
	if err = news18.QueryRow(ctx, `SELECT count(*), max(body) FILTER (WHERE id=7) FROM public.upgrade_sentinel`).Scan(&rows, &body); err != nil || rows != 250 || body != "Вечерние новости 7" {
		t.Fatalf("sentinel rows %d %q %v", rows, body, err)
	}
	if err = news18.QueryRow(ctx, `INSERT INTO public.upgrade_sentinel(body,payload) VALUES('next','{}') RETURNING id`).Scan(&next); err != nil || next != 251 {
		t.Fatalf("sequence not carried over: %d %v", next, err)
	}
	var id string
	var complete bool
	if err = news18.QueryRow(ctx, `SELECT installation_id, provisioning_complete FROM news.installation_state WHERE id=1`).Scan(&id, &complete); err != nil || id != s.InstallationID || !complete {
		t.Fatal("installation identity not carried over")
	}
	var sourceRows int64
	news17, err = connectAt(ctx, s, "newsdb", src.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer news17.Close()
	if err = news17.QueryRow(ctx, `SELECT count(*) FROM public.upgrade_sentinel`).Scan(&sourceRows); err != nil || sourceRows != 250 {
		t.Fatal("PostgreSQL 17 source changed")
	}
}

func roleDSN(base *url.URL, role, password, db string, newsSchema bool) string {
	v := *base
	v.User = url.UserPassword(role, password)
	v.Path = "/" + db
	q := v.Query()
	if newsSchema {
		q.Set("search_path", "news")
	}
	v.RawQuery = q.Encode()
	return v.String()
}

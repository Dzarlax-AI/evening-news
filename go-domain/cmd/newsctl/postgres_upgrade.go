package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-tools/managedsetup"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Endpoints of docker-compose.managed.yml during `make managed-postgres-upgrade`.
const (
	legacyPostgresEndpoint  = "postgres-legacy:5432"
	currentPostgresEndpoint = "postgres:5432"
	runtimeSessionsQuery    = `SELECT count(*) FROM pg_stat_activity WHERE usename IN ('news_web_runtime','news_domain_runtime','news_worker_runtime','news_execution_runtime','news_ingestion_runtime','news_processing_runtime','scheduler_runtime')`
)

func upgradePostgresCommand(l managedsetup.Layout, args []string) error {
	switch {
	case len(args) == 0:
		return upgradePostgres(context.Background(), l, legacyPostgresEndpoint, currentPostgresEndpoint)
	case len(args) == 1 && args[0] == "--check":
		if _, err := managedsetup.CheckPostgresUpgrade(l); err != nil {
			return err
		}
		fmt.Println("PostgreSQL " + managedsetup.LegacyPostgresMajor + " data found; ready to upgrade to PostgreSQL " + managedsetup.CurrentPostgresMajor)
		return nil
	default:
		return errors.New("usage: newsctl upgrade-postgres [--check]")
	}
}

// upgradePostgres copies the whole PostgreSQL 17 cluster (roles with their
// password hashes, both databases, ownership and grants) into a fresh
// PostgreSQL 18 cluster with pg_dumpall/psql of the newer major, as the
// PostgreSQL documentation recommends, then compares every table's row count,
// every sequence and every role before recording the upgrade. The source
// volume is only read; a failed run leaves it as it was.
func upgradePostgres(ctx context.Context, l managedsetup.Layout, sourceEndpoint, targetEndpoint string) error {
	s, err := managedsetup.CheckPostgresUpgrade(l)
	if err != nil {
		return err
	}
	source, err := connectAt(ctx, s, "postgres", sourceEndpoint)
	if err != nil {
		return errors.New("PostgreSQL " + managedsetup.LegacyPostgresMajor + " server unavailable; start the postgres-legacy service")
	}
	defer source.Close()
	target, err := connectAt(ctx, s, "postgres", targetEndpoint)
	if err != nil {
		return errors.New("PostgreSQL " + managedsetup.CurrentPostgresMajor + " server unavailable; start the postgres service")
	}
	defer target.Close()
	sourceVersion, err := serverMajor(ctx, source, managedsetup.LegacyPostgresMajor)
	if err != nil {
		return err
	}
	targetVersion, err := serverMajor(ctx, target, managedsetup.CurrentPostgresMajor)
	if err != nil {
		return err
	}
	if err = requireNoRuntimeSessions(ctx, source, target); err != nil {
		return err
	}
	if err = requireSourceInstallation(ctx, s, sourceEndpoint); err != nil {
		return err
	}
	existingRoles, err := requireEmptyTarget(ctx, target)
	if err != nil {
		return err
	}
	dumpall, err := postgresTool("pg_dumpall", managedsetup.CurrentPostgresMajor)
	if err != nil {
		return err
	}
	psql, err := postgresTool("psql", managedsetup.CurrentPostgresMajor)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp("", "news-pg-upgrade-")
	if err != nil {
		return errors.New("private staging unavailable")
	}
	defer os.RemoveAll(stage)
	dump := filepath.Join(stage, "cluster.sql")
	fmt.Println("Dumping PostgreSQL " + sourceVersion + " (read-only)...")
	if err = runPostgresTool(ctx, s, dumpall, sourceEndpoint, dump, nil); err != nil {
		return errors.New("PostgreSQL " + managedsetup.LegacyPostgresMajor + " dump failed; nothing was changed")
	}
	script := filepath.Join(stage, "restore.sql")
	if err = withoutExistingRoles(dump, script, existingRoles); err != nil {
		return err
	}
	fmt.Println("Restoring into PostgreSQL " + targetVersion + "...")
	if err = runPostgresTool(ctx, s, psql, targetEndpoint, "", []string{"-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", "postgres", "-f", script}); err != nil {
		return errors.New("restore into PostgreSQL " + managedsetup.CurrentPostgresMajor + " failed; the PostgreSQL " + managedsetup.LegacyPostgresMajor +
			" volume is unchanged. Remove only the new managed_pgcluster volume before retrying (docs/managed-postgres-upgrade.md)")
	}
	record, err := compareClusters(ctx, s, sourceEndpoint, targetEndpoint)
	if err != nil {
		return errors.New("PostgreSQL upgrade verification failed: " + err.Error() + "; the PostgreSQL " + managedsetup.LegacyPostgresMajor + " volume is unchanged")
	}
	if err = requireNoRuntimeSessions(ctx, source, target); err != nil {
		return err
	}
	record.FromMajor, record.ToMajor = managedsetup.LegacyPostgresMajor, managedsetup.CurrentPostgresMajor
	record.SourceVersion, record.TargetVersion = sourceVersion, targetVersion
	record.CompletedAt = time.Now().UTC()
	if err = managedsetup.RecordPostgresUpgrade(l, record); err != nil {
		return err
	}
	fmt.Printf("PostgreSQL upgrade verified: %d databases, %d tables, %d rows copied. The PostgreSQL %s volume was kept unchanged.\n",
		record.Databases, record.Tables, record.Rows, managedsetup.LegacyPostgresMajor)
	return nil
}

func serverMajor(ctx context.Context, pool *pgxpool.Pool, want string) (string, error) {
	var version string
	var num int
	if pool.QueryRow(ctx, `SELECT current_setting('server_version'), current_setting('server_version_num')::integer`).Scan(&version, &num) != nil {
		return "", errors.New("database version unavailable")
	}
	if strconv.Itoa(num/10000) != want {
		return "", fmt.Errorf("expected PostgreSQL %s, found %s", want, version)
	}
	return version, nil
}

func requireNoRuntimeSessions(ctx context.Context, pools ...*pgxpool.Pool) error {
	for _, pool := range pools {
		var active int
		if pool.QueryRow(ctx, runtimeSessionsQuery).Scan(&active) != nil || active != 0 {
			return errors.New("stop web, background and executor before upgrading PostgreSQL")
		}
	}
	return nil
}

func requireSourceInstallation(ctx context.Context, s managedsetup.State, endpoint string) error {
	news, err := connectAt(ctx, s, "newsdb", endpoint)
	if err != nil {
		return errors.New("PostgreSQL " + managedsetup.LegacyPostgresMajor + " installation database unavailable")
	}
	defer news.Close()
	var id string
	var complete bool
	if news.QueryRow(ctx, `SELECT installation_id,provisioning_complete FROM news.installation_state WHERE id=1`).Scan(&id, &complete) != nil || id != s.InstallationID || !complete {
		return errors.New("PostgreSQL " + managedsetup.LegacyPostgresMajor + " data does not belong to this installation")
	}
	return nil
}

// requireEmptyTarget accepts only a freshly initialised cluster: the three
// default databases and no roles besides the bootstrap superuser and the
// installer owner. It returns those existing roles, quoted as pg_dumpall
// quotes them.
func requireEmptyTarget(ctx context.Context, target *pgxpool.Pool) (map[string]bool, error) {
	var databases int
	if target.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname NOT IN ('postgres','template0','template1')`).Scan(&databases) != nil {
		return nil, errors.New("database inspection failed")
	}
	var foreign int
	if target.QueryRow(ctx, `SELECT count(*) FROM pg_roles WHERE rolname !~ '^pg_' AND oid <> 10 AND rolname <> current_user`).Scan(&foreign) != nil {
		return nil, errors.New("database inspection failed")
	}
	var tables int
	if target.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_toast'`).Scan(&tables) != nil {
		return nil, errors.New("database inspection failed")
	}
	if databases != 0 || foreign != 0 || tables != 0 {
		return nil, errors.New("PostgreSQL " + managedsetup.CurrentPostgresMajor + " target is not empty; a previous attempt may have failed. Remove only the new managed_pgcluster volume and retry (docs/managed-postgres-upgrade.md)")
	}
	rows, err := target.Query(ctx, `SELECT quote_ident(rolname) FROM pg_roles WHERE rolname !~ '^pg_'`)
	if err != nil {
		return nil, errors.New("database inspection failed")
	}
	defer rows.Close()
	roles := map[string]bool{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			return nil, errors.New("database inspection failed")
		}
		roles[name] = true
	}
	return roles, rows.Err()
}

// withoutExistingRoles drops pg_dumpall's `CREATE ROLE x;` for roles that
// the fresh cluster already has (its bootstrap superuser). pg_dumpall emits
// that statement expecting it to fail and follows it with `ALTER ROLE x WITH
// ...`, which still applies the source attributes and password hash. Dropping
// it lets the restore run with ON_ERROR_STOP, so any other error aborts.
func withoutExistingRoles(input, output string, existing map[string]bool) error {
	in, err := os.Open(input)
	if err != nil {
		return errors.New("PostgreSQL dump unavailable")
	}
	defer in.Close()
	out, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("private staging unavailable")
	}
	defer out.Close()
	reader := bufio.NewReaderSize(in, 1<<20)
	writer := bufio.NewWriterSize(out, 1<<20)
	globals, removed := true, 0
	for {
		line, e := reader.ReadString('\n')
		if globals && strings.HasPrefix(line, `\connect `) {
			globals = false
		}
		skip := false
		if globals && strings.HasPrefix(line, "CREATE ROLE ") && strings.HasSuffix(strings.TrimRight(line, "\n"), ";") {
			name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimRight(line, "\n"), "CREATE ROLE "), ";")
			if existing[name] {
				skip = true
				removed++
			}
		}
		if !skip {
			if _, we := writer.WriteString(line); we != nil {
				return errors.New("private staging unavailable")
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return errors.New("PostgreSQL dump unavailable")
		}
	}
	if removed == 0 {
		return errors.New("unexpected PostgreSQL dump format: installer owner role missing")
	}
	if err = writer.Flush(); err != nil {
		return errors.New("private staging unavailable")
	}
	return out.Close()
}

var toolMajor = regexp.MustCompile(`\(PostgreSQL\) (\d+)`)

// postgresTool prefers the Alpine multi-version path of the executor image
// and otherwise uses PATH; either way the client major must match.
func postgresTool(name, major string) (string, error) {
	binary := name
	candidate := filepath.Join("/usr/libexec", "postgresql"+major, name)
	if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
		binary = candidate
	} else if found, err := exec.LookPath(name); err == nil {
		binary = found
	} else {
		return "", fmt.Errorf("%s %s client unavailable", name, major)
	}
	raw, err := exec.Command(binary, "--version").Output()
	if m := toolMajor.FindSubmatch(raw); err != nil || m == nil || string(m[1]) != major {
		return "", fmt.Errorf("%s %s client unavailable", name, major)
	}
	return binary, nil
}

// runPostgresTool runs a client as the installer owner. Output goes to a new
// private file or is discarded; stderr is discarded because PostgreSQL error
// context can quote role password hashes.
func runPostgresTool(ctx context.Context, s managedsetup.State, binary, endpoint, output string, args []string) error {
	cfg, err := pgx.ParseConfig(ownerDSNAt(s, "postgres", endpoint))
	if err != nil {
		return errors.New("database configuration unavailable")
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{"-h", cfg.Host, "-p", strconv.Itoa(int(cfg.Port)), "-U", cfg.User, "-w"}, args...)...)
	cmd.Env = append(cleanPasswordEnv(), "PGPASSWORD="+cfg.Password)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	if output != "" {
		out, e := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return errors.New("private staging unavailable")
		}
		defer out.Close()
		cmd.Stdout = out
		if err = cmd.Run(); err != nil {
			return err
		}
		return out.Close()
	}
	cmd.Stdout = io.Discard
	return cmd.Run()
}

type clusterSnapshot struct {
	roles     map[string]string
	tables    map[string]int64
	sequences map[string]string
}

func snapshotCluster(ctx context.Context, s managedsetup.State, endpoint string, databases []string) (clusterSnapshot, error) {
	snap := clusterSnapshot{roles: map[string]string{}, tables: map[string]int64{}, sequences: map[string]string{}}
	admin, err := connectAt(ctx, s, "postgres", endpoint)
	if err != nil {
		return snap, err
	}
	defer admin.Close()
	rows, err := admin.Query(ctx, `SELECT rolname, concat_ws('|', rolsuper, rolinherit, rolcreaterole, rolcreatedb, rolcanlogin, rolreplication, rolbypassrls, coalesce(rolpassword,'')) FROM pg_authid WHERE rolname !~ '^pg_'`)
	if err != nil {
		return snap, errors.New("role inspection failed")
	}
	for rows.Next() {
		var name, attrs string
		if rows.Scan(&name, &attrs) != nil {
			rows.Close()
			return snap, errors.New("role inspection failed")
		}
		snap.roles[name] = attrs
	}
	rows.Close()
	for _, db := range databases {
		pool, e := connectAt(ctx, s, db, endpoint)
		if e != nil {
			return snap, fmt.Errorf("database %s unavailable", db)
		}
		e = snapshotDatabase(ctx, pool, db, snap)
		pool.Close()
		if e != nil {
			return snap, e
		}
	}
	return snap, nil
}

func snapshotDatabase(ctx context.Context, pool *pgxpool.Pool, db string, snap clusterSnapshot) error {
	rows, err := pool.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_toast' ORDER BY 1`)
	if err != nil {
		return errors.New("table inspection failed")
	}
	var tables []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			rows.Close()
			return errors.New("table inspection failed")
		}
		tables = append(tables, name)
	}
	rows.Close()
	for _, table := range tables {
		var count int64
		// The name comes from format('%I.%I'), so it is already quoted.
		if pool.QueryRow(ctx, "SELECT count(*) FROM ONLY "+table).Scan(&count) != nil {
			return fmt.Errorf("count of %s.%s failed", db, table)
		}
		snap.tables[db+"/"+table] = count
	}
	rows, err = pool.Query(ctx, `SELECT format('%I.%I', schemaname, sequencename), coalesce(last_value::text,'') FROM pg_sequences`)
	if err != nil {
		return errors.New("sequence inspection failed")
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if rows.Scan(&name, &value) != nil {
			return errors.New("sequence inspection failed")
		}
		snap.sequences[db+"/"+name] = value
	}
	return rows.Err()
}

func compareClusters(ctx context.Context, s managedsetup.State, sourceEndpoint, targetEndpoint string) (managedsetup.PostgresUpgradeRecord, error) {
	var record managedsetup.PostgresUpgradeRecord
	source, err := connectAt(ctx, s, "postgres", sourceEndpoint)
	if err != nil {
		return record, err
	}
	rows, err := source.Query(ctx, `SELECT datname FROM pg_database WHERE NOT datistemplate AND datallowconn ORDER BY 1`)
	if err != nil {
		source.Close()
		return record, errors.New("database inspection failed")
	}
	var databases []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			rows.Close()
			source.Close()
			return record, errors.New("database inspection failed")
		}
		databases = append(databases, name)
	}
	rows.Close()
	source.Close()
	before, err := snapshotCluster(ctx, s, sourceEndpoint, databases)
	if err != nil {
		return record, err
	}
	after, err := snapshotCluster(ctx, s, targetEndpoint, databases)
	if err != nil {
		return record, err
	}
	if len(before.roles) != len(after.roles) {
		return record, errors.New("role set differs")
	}
	for name, attrs := range before.roles {
		if after.roles[name] != attrs {
			return record, fmt.Errorf("role %s differs", name)
		}
	}
	if len(before.tables) != len(after.tables) {
		return record, errors.New("table set differs")
	}
	for name, count := range before.tables {
		got, ok := after.tables[name]
		if !ok || got != count {
			return record, fmt.Errorf("table %s differs", name)
		}
		record.Rows += count
	}
	if len(before.sequences) != len(after.sequences) {
		return record, errors.New("sequence set differs")
	}
	for name, value := range before.sequences {
		if after.sequences[name] != value {
			return record, fmt.Errorf("sequence %s differs", name)
		}
	}
	for _, db := range databases {
		pool, e := connectAt(ctx, s, db, targetEndpoint)
		if e != nil {
			return record, fmt.Errorf("database %s unavailable", db)
		}
		_, e = pool.Exec(ctx, `ANALYZE`)
		pool.Close()
		if e != nil {
			return record, fmt.Errorf("analyze of %s failed", db)
		}
	}
	record.Databases, record.Tables = len(databases), len(before.tables)
	return record, nil
}

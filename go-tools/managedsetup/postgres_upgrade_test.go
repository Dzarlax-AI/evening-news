package managedsetup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCluster(t *testing.T, dir, major string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PG_VERSION"), []byte(major+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func upgradeLayout(t *testing.T) Layout {
	t.Helper()
	l := testLayout(t)
	l.LegacyPostgres = filepath.Join(filepath.Dir(l.Postgres), "pg-legacy")
	if err := os.Mkdir(l.LegacyPostgres, 0700); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPrepareRejectsNewInstallOverEitherDatabaseLayout(t *testing.T) {
	for name, place := range map[string]func(Layout) string{
		"legacy volume":     func(l Layout) string { return l.LegacyPostgres },
		"pg18 layout":       func(l Layout) string { return filepath.Join(l.Postgres, "18", "docker") },
		"legacy in pg path": func(l Layout) string { return l.Postgres },
	} {
		t.Run(name, func(t *testing.T) {
			l := upgradeLayout(t)
			writeCluster(t, place(l), "17")
			if _, err := Prepare(l, "http://localhost:8000"); err == nil {
				t.Fatal("existing database accepted as a fresh install")
			}
			if _, err := os.Stat(filepath.Join(l.Setup, "installation.json")); !os.IsNotExist(err) {
				t.Fatal("state written next to an existing database")
			}
		})
	}
}

func TestPrepareStopsPostgres17InstallUntilUpgradeIsRecorded(t *testing.T) {
	l := upgradeLayout(t)
	if _, err := Prepare(l, "http://localhost:8000"); err != nil {
		t.Fatal(err)
	}
	// The PostgreSQL 17 server initialised the legacy volume; then the
	// profile moved to PostgreSQL 18, which initialised an empty cluster.
	writeCluster(t, l.LegacyPostgres, "17")
	writeCluster(t, filepath.Join(l.Postgres, "18", "docker"), "18")
	if _, err := Prepare(l, "http://localhost:8000"); !errors.Is(err, ErrPostgresUpgradeRequired) {
		t.Fatalf("PostgreSQL 17 data not protected: %v", err)
	}
	if _, err := CheckPostgresUpgrade(l); err != nil {
		t.Fatalf("upgrade preflight: %v", err)
	}
	if err := RecordPostgresUpgrade(l, PostgresUpgradeRecord{FromMajor: "17", ToMajor: "18", CompletedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := RecordPostgresUpgrade(l, PostgresUpgradeRecord{}); err == nil {
		t.Fatal("upgrade record overwritten")
	}
	if _, err := Prepare(l, "http://localhost:8000"); err != nil {
		t.Fatalf("upgraded install rejected: %v", err)
	}
	if _, err := CheckPostgresUpgrade(l); err == nil {
		t.Fatal("second upgrade accepted")
	}
	if legacy, _ := os.ReadFile(filepath.Join(l.LegacyPostgres, "PG_VERSION")); string(legacy) != "17\n" {
		t.Fatal("PostgreSQL 17 volume modified")
	}
}

func TestPinnedPostgres17ProfileKeepsRunning(t *testing.T) {
	l := upgradeLayout(t)
	if _, err := Prepare(l, "http://localhost:8000"); err != nil {
		t.Fatal(err)
	}
	// docker-compose.managed.pg17.yml mounts the legacy volume in both places.
	writeCluster(t, l.LegacyPostgres, "17")
	l.Postgres = l.LegacyPostgres
	if _, err := Prepare(l, "http://localhost:8000"); err != nil {
		t.Fatalf("pinned PostgreSQL 17 rejected: %v", err)
	}
	if _, err := CheckPostgresUpgrade(l); err == nil {
		t.Fatal("upgrade accepted while the database mount is the PostgreSQL 17 volume")
	}
}

func TestPostgresUpgradePreflightNeedsPostgres17Data(t *testing.T) {
	l := upgradeLayout(t)
	if _, err := Prepare(l, "http://localhost:8000"); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckPostgresUpgrade(l); err == nil {
		t.Fatal("upgrade accepted without PostgreSQL 17 data")
	}
	writeCluster(t, l.LegacyPostgres, "16")
	if _, err := CheckPostgresUpgrade(l); err == nil {
		t.Fatal("upgrade accepted from an unsupported major")
	}
	if _, err := Prepare(l, "http://localhost:8000"); !errors.Is(err, ErrPostgresUpgradeRequired) {
		t.Fatalf("unknown legacy data not protected: %v", err)
	}
	noLegacy := l
	noLegacy.LegacyPostgres = ""
	if _, err := CheckPostgresUpgrade(noLegacy); err == nil {
		t.Fatal("upgrade accepted without a legacy mount")
	}
}

func TestRestoreRejectsPostgres17Data(t *testing.T) {
	source := testLayout(t)
	if _, err := Prepare(source, "http://localhost:8000"); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	for name, path := range map[string]string{"installation.json": filepath.Join(source.Setup, "installation.json"), "web.json": filepath.Join(source.Web, "runtime.json"), "domain.json": filepath.Join(source.Domain, "runtime.json"), "background.json": filepath.Join(source.Background, "runtime.json"), "extractor.json": filepath.Join(source.Extractor, "runtime.json"), "postgres-password": filepath.Join(source.PostgresSecrets, "postgres-password")} {
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(stage, name), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	target := upgradeLayout(t)
	writeCluster(t, target.LegacyPostgres, "17")
	if err := RestoreState(target, stage); err == nil {
		t.Fatal("restore accepted next to PostgreSQL 17 data")
	}
	if _, err := os.Stat(target.Setup); !os.IsNotExist(err) {
		t.Fatal("restore mutated state before rejecting")
	}
}

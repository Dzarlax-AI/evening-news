package managedsetup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PostgreSQL majors of the managed local profile. PostgreSQL 17 data lives in
// the legacy layout (PG_VERSION at the volume root, mounted at
// /var/lib/postgresql/data); PostgreSQL 18 images keep the cluster in
// <volume>/18/docker and mount the volume at /var/lib/postgresql.
const (
	LegacyPostgresMajor  = "17"
	CurrentPostgresMajor = "18"
	postgresUpgradeFile  = "postgres-upgrade.json"
)

// ErrPostgresUpgradeRequired stops the installer before PostgreSQL 18 can be
// provisioned next to an existing PostgreSQL 17 installation.
var ErrPostgresUpgradeRequired = errors.New("this installation still stores its data in PostgreSQL " + LegacyPostgresMajor +
	" (volume managed_postgres); PostgreSQL " + CurrentPostgresMajor + " will not be provisioned over it. " +
	"Run `make managed-postgres-upgrade`, or keep PostgreSQL " + LegacyPostgresMajor +
	" with docker-compose.managed.pg17.yml; see docs/managed-postgres-upgrade.md")

// PostgresUpgradeRecord is written once to the setup volume after a verified
// PostgreSQL 17 to 18 copy. The PostgreSQL 17 volume is never modified.
type PostgresUpgradeRecord struct {
	Version       int       `json:"version"`
	FromMajor     string    `json:"from_major"`
	ToMajor       string    `json:"to_major"`
	SourceVersion string    `json:"source_version"`
	TargetVersion string    `json:"target_version"`
	Databases     int       `json:"databases"`
	Tables        int       `json:"tables"`
	Rows          int64     `json:"rows"`
	CompletedAt   time.Time `json:"completed_at"`
}

// rootClusterMajor returns the major of a legacy-layout cluster whose
// PG_VERSION is at the root of path, or "" when there is none.
func rootClusterMajor(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(filepath.Join(path, "PG_VERSION"))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("database state unavailable")
	}
	return strings.TrimSpace(string(raw)), nil
}

// clusterPresent reports any PostgreSQL data directory in path, in either the
// legacy layout or the PostgreSQL 18+ <major>/docker layout.
func clusterPresent(path string) (bool, error) {
	if major, err := rootClusterMajor(path); err != nil || major != "" {
		return major != "", err
	}
	matches, err := filepath.Glob(filepath.Join(path, "*", "docker", "PG_VERSION"))
	if err != nil {
		return false, errors.New("database state unavailable")
	}
	return len(matches) > 0, nil
}

func postgresUpgradeRecorded(l Layout) (bool, error) {
	_, err := os.Lstat(filepath.Join(l.Setup, postgresUpgradeFile))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, errors.New("state unavailable")
}

// postgresUpgradeRequired is true when the legacy PostgreSQL 17 volume holds
// data, the database mount is not that legacy volume (the explicit
// docker-compose.managed.pg17.yml pin), and no verified upgrade was recorded.
func postgresUpgradeRequired(l Layout) (bool, error) {
	if l.LegacyPostgres == "" {
		return false, nil
	}
	legacy, err := rootClusterMajor(l.LegacyPostgres)
	if err != nil || legacy == "" {
		return false, err
	}
	pinned, err := rootClusterMajor(l.Postgres)
	if err != nil {
		return false, err
	}
	if pinned != "" {
		return false, nil
	}
	done, err := postgresUpgradeRecorded(l)
	if err != nil {
		return false, err
	}
	return !done, nil
}

// CheckPostgresUpgrade validates the private installation state and confirms
// that the volumes are in the one state from which an upgrade may start.
func CheckPostgresUpgrade(l Layout) (State, error) {
	s, err := ReadState(l.Setup)
	if err != nil {
		return s, err
	}
	if s.ExternalDB {
		return s, errors.New("external database installations manage their own PostgreSQL upgrades")
	}
	if _, err = verifyFiles(l, s.Site); err != nil {
		return s, err
	}
	if l.LegacyPostgres == "" {
		return s, errors.New("PostgreSQL " + LegacyPostgresMajor + " volume is not mounted")
	}
	done, err := postgresUpgradeRecorded(l)
	if err != nil {
		return s, err
	}
	if done {
		return s, errors.New("PostgreSQL upgrade already completed for this installation")
	}
	legacy, err := rootClusterMajor(l.LegacyPostgres)
	if err != nil {
		return s, err
	}
	if legacy != LegacyPostgresMajor {
		return s, errors.New("no PostgreSQL " + LegacyPostgresMajor + " data found in managed_postgres; nothing to upgrade")
	}
	if pinned, e := rootClusterMajor(l.Postgres); e != nil || pinned != "" {
		return s, errors.New("the database mount still points at the PostgreSQL " + LegacyPostgresMajor + " volume; run the upgrade without docker-compose.managed.pg17.yml")
	}
	return s, nil
}

// RecordPostgresUpgrade writes the completion record; it never overwrites one.
func RecordPostgresUpgrade(l Layout, r PostgresUpgradeRecord) error {
	r.Version = 1
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err = writeNew(filepath.Join(l.Setup, postgresUpgradeFile), raw, -1); err != nil {
		return errors.New("could not record PostgreSQL upgrade")
	}
	return nil
}

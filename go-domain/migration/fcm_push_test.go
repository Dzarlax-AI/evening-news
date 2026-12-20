package migration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFCMPushUpgrade(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	defer db.Close(ctx)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("transaction failed")
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `CREATE SCHEMA fcm_upgrade_fixture;
 SET LOCAL search_path=fcm_upgrade_fixture,pg_catalog;
 CREATE TABLE editorial_digest_editions(id uuid primary key);
 CREATE TABLE story_editions(revision text primary key);
 CREATE TABLE integration_credentials(provider text)`); err != nil {
		t.Fatal("fixture setup failed")
	}
	if schemaSQL(ctx, tx, pushSQL) != nil || schemaSQL(ctx, tx, storyPushSQL) != nil {
		t.Fatal("legacy schema failed")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO push_installations(installation_id,capability_hash,token_hash,locale,environment,state,subscription_version)
 VALUES(gen_random_uuid(),decode(repeat('ab',32),'hex'),decode(repeat('cd',32),'hex'),'ru','sandbox','active',1);
 INSERT INTO push_challenges(installation_id,subscription_version,environment,state,apns_id,expires_at)
 SELECT installation_id,1,'sandbox','pending',gen_random_uuid(),now()+interval '10 minutes' FROM push_installations;
 INSERT INTO push_deliveries(installation_id,subscription_version,environment,state,apns_id,locale,token_hash,kind,story_key,story_count)
 SELECT installation_id,1,'sandbox','pending',gen_random_uuid(),locale,token_hash,'story',1,1 FROM push_installations;
 UPDATE push_cutover SET sender_enabled=true`); err != nil {
		t.Fatal("legacy data failed")
	}
	m := fcmPushMigration()
	for i := 0; i < 2; i++ {
		if needed, err := m.Needed(ctx, tx); err != nil || needed != (i == 0) {
			t.Fatal("unexpected migration check")
		}
		if _, err := m.Apply(ctx, tx); err != nil {
			t.Fatal("upgrade failed")
		}
	}
	var ok bool
	if tx.QueryRow(ctx, `SELECT provider='apns' AND sender_enabled AND NOT fcm_enabled FROM push_installations CROSS JOIN push_cutover`).Scan(&ok) != nil || !ok {
		t.Fatal("upgrade changed legacy routing or enabled FCM")
	}
	for _, table := range []string{"push_installations", "push_challenges", "push_deliveries"} {
		sub, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal("savepoint failed")
		}
		_, err = sub.Exec(ctx, "UPDATE "+table+" SET provider='fcm'")
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != table+"_fcm_environment_check" {
			t.Fatalf("%s must reject sandbox FCM", table)
		}
		if sub.Rollback(ctx) != nil {
			t.Fatal("savepoint rollback failed")
		}
		if tag, err := tx.Exec(ctx, "UPDATE "+table+" SET provider='fcm',environment='production'"); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s rejected production FCM", table)
		}
	}
	if _, err := tx.Exec(ctx, "UPDATE push_installations SET provider='other'"); err == nil {
		t.Fatal("unsupported provider allowed")
	}
}

// A live transaction can hold a challenge lock and still need installations.
// The migration must yield without waiting while holding any other push locks.
func TestFCMPushMigrationYieldsToLiveChallengeWriter(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	live, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	defer live.Close(ctx)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("migration connection failed")
	}
	defer db.Close(ctx)
	schema := fmt.Sprintf("fcm_lock_%d", time.Now().UnixNano())
	if _, err = live.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("schema creation failed")
	}
	defer live.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	if _, err = live.Exec(ctx, "SET search_path="+schema+`;
 CREATE TABLE editorial_digest_editions(id uuid primary key);
 CREATE TABLE story_editions(revision text primary key);
 CREATE TABLE integration_credentials(provider text)`); err != nil {
		t.Fatal("fixture setup failed")
	}
	setup, err := live.Begin(ctx)
	if err != nil || schemaSQL(ctx, setup, pushSQL) != nil || schemaSQL(ctx, setup, storyPushSQL) != nil || setup.Commit(ctx) != nil {
		t.Fatal("legacy schema failed")
	}
	writer, err := live.Begin(ctx)
	if err != nil {
		t.Fatal("writer transaction failed")
	}
	defer writer.Rollback(ctx)
	if _, err = writer.Exec(ctx, "LOCK TABLE push_challenges IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal("challenge lock failed")
	}
	migrate, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("migration transaction failed")
	}
	defer migrate.Rollback(ctx)
	if _, err = migrate.Exec(ctx, "SET LOCAL search_path="+schema); err != nil {
		t.Fatal("schema selection failed")
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err = fcmPushMigration().Apply(bounded, migrate)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatal("expected immediate lock contention without a deadlock")
	}
	if _, err = writer.Exec(ctx, "LOCK TABLE push_installations IN ROW EXCLUSIVE MODE NOWAIT"); err != nil {
		t.Fatal("migration blocked live housekeeping")
	}
}

func TestFCMPushMigrationNumber(t *testing.T) {
	count := 0
	for _, m := range allMigrations() {
		if m.ID == "043_fcm_push" {
			count++
		}
	}
	if count != 1 {
		t.Fatal("expected one 043_fcm_push migration")
	}
}

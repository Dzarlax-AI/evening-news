package migration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestStoryPushMigration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	verifyLoopback(t, dsn)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	defer db.Close(ctx)
	schema := fmt.Sprintf("story_push_%d", time.Now().UnixNano())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, sql, args...); e != nil {
			t.Fatalf("fixture SQL failed: %v", e)
		}
	}
	fails := func(msg, sql string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, sql, args...); e == nil {
			t.Fatal(msg)
		}
	}
	apply := func(sql string) {
		t.Helper()
		exec(strings.NewReplacer("__SCHEMA_Q__", schema, "__SCHEMA_LITERAL__", "'"+schema+"'").Replace(sql))
	}
	exec("CREATE SCHEMA " + schema)
	defer db.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path=" + schema + ",pg_catalog,public")
	exec(`CREATE TABLE editorial_digest_editions(id uuid primary key);
CREATE TABLE integration_credentials(provider text);
CREATE TABLE story_editions(revision text primary key, active boolean not null default false);
INSERT INTO editorial_digest_editions VALUES('00000000-0000-4000-8000-000000000001');
INSERT INTO story_editions VALUES('r1',true)`)
	apply(pushSQL)

	const inst = "10000000-0000-4000-8000-000000000001"
	const inst2 = "10000000-0000-4000-8000-000000000002"
	const edition = "00000000-0000-4000-8000-000000000001"
	insertInstall := func(id string) {
		t.Helper()
		exec(`INSERT INTO push_installations(installation_id,capability_hash,token_hash,locale,environment,state,subscription_version)
			VALUES($1,decode($2,'hex'),decode($2,'hex'),'ru','production','active',1)`, id, strings.Repeat("ab", 32))
	}
	insertInstall(inst)
	exec(`INSERT INTO push_deliveries(installation_id,subscription_version,edition_id,edition_date,locale,token_hash,environment,kind,state,apns_id)
		VALUES($1,1,$2,'2026-12-17','ru',decode($3,'hex'),'production','digest','accepted',gen_random_uuid())`, inst, edition, strings.Repeat("ab", 32))

	needed := func() bool {
		t.Helper()
		tx, e := db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		ok, e := storyPushMigration().Needed(ctx, tx)
		if e != nil {
			t.Fatal(e)
		}
		return ok
	}
	if !needed() {
		t.Fatal("040 must be needed before it is applied")
	}
	apply(storyPushSQL)
	if needed() {
		t.Fatal("040 must not be needed after it is applied")
	}
	apply(storyPushSQL) // idempotent on rerun

	var kindChecks int
	db.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conrelid=to_regclass($1||'.push_deliveries') AND contype='c' AND pg_get_constraintdef(oid) ~ 'kind = ANY'`, schema).Scan(&kindChecks)
	if kindChecks != 1 {
		t.Fatalf("kind checks=%d", kindChecks)
	}

	var digest bool
	var rows int
	db.QueryRow(ctx, `SELECT digest FROM push_installations WHERE installation_id=$1`, inst).Scan(&digest)
	db.QueryRow(ctx, `SELECT count(*) FROM push_deliveries WHERE kind='digest' AND edition_id IS NOT NULL`).Scan(&rows)
	if !digest || rows != 1 {
		t.Fatalf("existing rows must survive: digest=%v deliveries=%d", digest, rows)
	}
	var storyEnabled bool
	exec(`INSERT INTO push_cutover(id) VALUES(1) ON CONFLICT DO NOTHING`)
	db.QueryRow(ctx, `SELECT story_enabled FROM push_cutover WHERE id=1`).Scan(&storyEnabled)
	if storyEnabled {
		t.Fatal("story_enabled must default to false")
	}

	const story = `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,apns_id,story_key,story_count)
		VALUES($1,1,'ru',decode($2,'hex'),'production','story','pending',gen_random_uuid(),$3,$4)`
	tokenHex := strings.Repeat("ab", 32)
	if _, e := db.Exec(ctx, story, inst, tokenHex, 7, 3); e != nil {
		t.Fatal("story delivery without edition fields must insert:", e)
	}
	if _, e := db.Exec(ctx, story, inst, tokenHex, 7, 1); e != nil {
		t.Fatal("several story deliveries per installation must be allowed:", e)
	}
	fails("story delivery with story_count 0 must fail", story, inst, tokenHex, 7, 0)
	fails("story delivery with key 0 must fail", story, inst, tokenHex, 0, 1)
	fails("story delivery without story fields must fail", `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,apns_id)
		VALUES($1,1,'ru',decode($2,'hex'),'production','story','pending',gen_random_uuid())`, inst, tokenHex)
	fails("digest delivery without edition fields must fail", `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,apns_id)
		VALUES($1,1,'ru',decode($2,'hex'),'production','digest','pending',gen_random_uuid())`, inst, tokenHex)
	fails("canary delivery without edition fields must fail", `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,apns_id)
		VALUES($1,1,'ru',decode($2,'hex'),'production','canary','pending',gen_random_uuid())`, inst, tokenHex)
	fails("unknown kind must fail", `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,apns_id)
		VALUES($1,1,'ru',decode($2,'hex'),'production','other','pending',gen_random_uuid())`, inst, tokenHex)

	exec(`INSERT INTO push_story_follows(installation_id,key) VALUES($1,5)`, inst)
	fails("duplicate follow must fail", `INSERT INTO push_story_follows(installation_id,key) VALUES($1,5)`, inst)
	fails("key 0 must fail", `INSERT INTO push_story_follows(installation_id,key) VALUES($1,0)`, inst)
	fails("negative seq must fail", `INSERT INTO push_story_follows(installation_id,key,seq) VALUES($1,6,-1)`, inst)
	fails("unknown revision must fail", `INSERT INTO push_story_follows(installation_id,key,revision) VALUES($1,6,'nope')`, inst)
	fails("follow without installation must fail", `INSERT INTO push_story_follows(installation_id,key) VALUES($1,6)`, inst2)
	exec(`INSERT INTO push_story_follows(installation_id,key,revision,seq) VALUES($1,6,'r1',4)`, inst)
	exec(`DELETE FROM story_editions WHERE revision='r1'`)
	var rev *string
	db.QueryRow(ctx, `SELECT revision FROM push_story_follows WHERE installation_id=$1 AND key=6`, inst).Scan(&rev)
	if rev != nil {
		t.Fatal("deleting an edition must null the follow revision")
	}

	insertInstall(inst2)
	exec(`INSERT INTO push_story_follows(installation_id,key) VALUES($1,5)`, inst2)
	exec(`DELETE FROM push_deliveries WHERE installation_id=$1`, inst)
	exec(`DELETE FROM push_installations WHERE installation_id=$1`, inst)
	var left, other int
	db.QueryRow(ctx, `SELECT count(*) FROM push_story_follows WHERE installation_id=$1`, inst).Scan(&left)
	db.QueryRow(ctx, `SELECT count(*) FROM push_story_follows WHERE installation_id=$1`, inst2).Scan(&other)
	if left != 0 || other != 1 {
		t.Fatalf("follows must cascade with the installation only: left=%d other=%d", left, other)
	}
}

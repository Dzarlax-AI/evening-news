package migration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exercise the actual embedded installer policy against a migrated, isolated
// schema. SET ROLE verifies denial even though the fixture connection is owner.
func TestManagedRolePrivileges(t *testing.T) {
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
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(nonce[:])
	schema := "managed_" + suffix
	ident := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+ident(schema)); err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	defer func() {
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+ident(schema)+" CASCADE")
		for _, role := range roles {
			if _, err := admin.Exec(ctx, "DROP ROLE "+ident(role)); err != nil {
				t.Error(err)
			}
		}
	}()
	for _, name := range []string{"news_web_runtime", "news_domain_runtime", "news_worker_runtime", "news_execution_runtime", "news_ingestion_runtime", "news_processing_runtime", "news_ingestion_fence_owner", "news_processing_fence_owner"} {
		role := "m_" + strings.TrimPrefix(name, "news_") + "_" + suffix
		if _, err = admin.Exec(ctx, "CREATE ROLE "+ident(role)+" NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS"); err != nil {
			t.Fatal(err)
		}
		roles[name] = role
	}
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
	if result, err := Run(ctx, pool, true, false); err != nil || len(result.Errors) > 0 {
		t.Fatalf("migrate: %v %+v", err, result.Errors)
	}
	_, here, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(here), "../../go-tools/managedsetup/grants.sql"))
	if err != nil {
		t.Fatal(err)
	}
	sql := strings.ReplaceAll(string(raw), "news.", ident(schema)+".")
	sql = strings.ReplaceAll(sql, "SCHEMA news ", "SCHEMA "+ident(schema)+" ")
	for name, role := range roles {
		sql = strings.ReplaceAll(sql, name, ident(role))
	}
	// Applying the same policy twice is required by idempotent provisioning.
	for i := 0; i < 2; i++ {
		if _, err = pool.Exec(ctx, sql); err != nil {
			t.Fatalf("policy application %d: %v", i, err)
		}
	}
	for name, role := range roles {
		var elevated bool
		if err = pool.QueryRow(ctx, `SELECT rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls OR rolinherit FROM pg_roles WHERE rolname=$1`, role).Scan(&elevated); err != nil || elevated {
			t.Fatalf("elevated role %s: %v", name, err)
		}
	}
	for name, queries := range map[string][]string{
		"news_web_runtime":        {"SELECT config_sha256 FROM article_ingestion_source_runs", "SELECT * FROM story_library_proposals", "SELECT * FROM story_library_runs", "SELECT * FROM story_library_items", "SELECT * FROM story_library_calls", "SELECT * FROM story_library_versions", "SELECT * FROM story_library_reviews", "SELECT * FROM story_archive", "SELECT * FROM story_archive_calls", "SELECT * FROM story_archive_items", "INSERT INTO media_assets(sha256,content_type,byte_size,bytes) VALUES (repeat('a',64),'image/png',1,'\\x00')", "SELECT * FROM media_persist_attempts", "SELECT * FROM topic_shadow_inputs", "SELECT * FROM topic_shadow_events", "SELECT * FROM related_news_feedback", "SELECT * FROM article_dedup_observations", "SELECT * FROM viber_test_receipts", "SELECT * FROM viber_digest_deliveries", "SELECT * FROM push_installations", "SELECT * FROM push_deliveries", "SELECT enqueue_viber_digest_delivery()", "SELECT * FROM integration_credentials", "UPDATE background_worker_status SET generation=99", "UPDATE articles SET content='changed'"},
		"news_domain_runtime":     {"INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES(now(),now()+interval '1h',0,0)", "UPDATE story_library_runs SET checkpoint_ok=true", "UPDATE story_library_runs SET catchup_done=true", "UPDATE story_library_runs SET current_run=true", "UPDATE story_library_runs SET live=true", "UPDATE story_library_runs SET stopped=false", "UPDATE story_library_runs SET abandoned=true", "UPDATE story_library_runs SET ends_at=now()", "UPDATE story_library_items SET summary='x'", "DELETE FROM story_library_calls", "UPDATE story_library_calls SET operation='x'", "UPDATE story_library_versions SET data='{}'", "DELETE FROM story_library_versions", "DELETE FROM story_library_proposals", "UPDATE story_library_proposals SET payload=payload", "INSERT INTO story_library_proposals DEFAULT VALUES", "UPDATE story_library_reviews SET action='x'", "DELETE FROM story_library_reviews", "UPDATE story_archive SET checkpoint_ok=true", "UPDATE story_archive SET stopped=false", "UPDATE story_archive SET total=100000", "UPDATE story_archive SET ends_at=now()", "UPDATE story_archive_items SET title='x'", "DELETE FROM story_archive_calls", "UPDATE story_archive_calls SET operation='x'", "DELETE FROM media_assets", "UPDATE media_assets SET byte_size=1", "DELETE FROM media_persist_attempts", "UPDATE topic_shadow_editions SET complete=true", "DELETE FROM topic_shadow_events", "DELETE FROM related_news_feedback", "UPDATE related_news_feedback SET similarity_score=0.5", "SELECT * FROM article_feed_duplicate_predecessors", "SELECT * FROM managed_admin", "SELECT * FROM setup_tokens", "UPDATE background_worker_status SET generation=99", "UPDATE background_jobs SET state='failed'", "DELETE FROM articles", "UPDATE article_ingestion_runs SET state='failed'", "UPDATE sources SET enabled=false"},
		"news_worker_runtime":     {"SELECT * FROM viber_test_receipts", "SELECT * FROM viber_digest_parts", "SELECT * FROM integration_credentials", "SELECT * FROM managed_admin", "UPDATE articles SET content='changed'"},
		"news_execution_runtime":  {"SELECT * FROM viber_digest_parts", "SELECT enqueue_viber_digest_delivery()", "SELECT * FROM integration_credentials", "UPDATE background_worker_status SET generation=99", "INSERT INTO articles(title,url) VALUES('x','https://fixture.invalid')"},
		"news_ingestion_runtime":  {"SELECT * FROM article_dedup_observations", "UPDATE articles SET completed_processing_claim=NULL", "SELECT * FROM integration_credentials", "UPDATE background_jobs SET state='failed'", "UPDATE articles SET summary='changed'"},
		"news_processing_runtime": {"UPDATE articles SET source_title=NULL", "SELECT * FROM integration_credentials", "UPDATE background_jobs SET state='failed'", "DELETE FROM articles"},
	} {
		for _, query := range queries {
			t.Run(name+"/"+query, func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles[name])); err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(ctx, query)
				requireDenied(t, err)
			})
		}
	}

	t.Run("domain/topic shadow isolation", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `INSERT INTO background_jobs(id,kind,payload,idempotency_key,state)
			VALUES ('10000000-0000-4000-8000-000000000001','news_processing','{}','topic-shadow-fixture','succeeded');
			INSERT INTO article_processing_runs(id,job_id,attempt_generation,envelope_sha256,owner_id,
				worker_generation,backend_pid,executor_instance_id,deadline_at)
			VALUES ('10000000-0000-4000-8000-000000000002','10000000-0000-4000-8000-000000000001',1,
				repeat('a',64),'10000000-0000-4000-8000-000000000003',1,1,
				'10000000-0000-4000-8000-000000000004','2026-11-26');
			INSERT INTO articles(id,title,summary,url,summary_processed,processing_state,is_advertisement,
				completed_processing_claim)
			VALUES (21,'Eligible','A public summary','https://fixture.invalid/a',true,'completed',false,
				'10000000-0000-4000-8000-000000000021'),
				(22,'Advertisement','Example ad','https://fixture.invalid/b',true,'completed',true,
				'10000000-0000-4000-8000-000000000022'),
				(23,'Reprocessed','New version','https://fixture.invalid/c',true,'completed',false,
				'10000000-0000-4000-8000-000000000023'),
				(24,'Legacy','Missing receipt','https://fixture.invalid/d',true,'completed',false,NULL);
			INSERT INTO article_processing_items(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,updated_at)
			VALUES ('10000000-0000-4000-8000-000000000002',21,1,repeat('a',64),
				'10000000-0000-4000-8000-000000000021','completed','2026-11-25 10:11:12'),
				('10000000-0000-4000-8000-000000000002',22,1,repeat('a',64),
				'10000000-0000-4000-8000-000000000022','completed','2026-11-25 10:11:12'),
				('10000000-0000-4000-8000-000000000002',23,1,repeat('a',64),
				'10000000-0000-4000-8000-000000000099','completed','2026-11-25 10:11:12');
			INSERT INTO article_localizations(article_id, locale, title, summary, input_fingerprint,
				prompt_version, model, status, updated_at)
			VALUES (21,'sr-Latn','Later','Later localization',repeat('a',64),'v1','fixture','completed',
				'2026-11-25 11:00:00')`); err != nil {
			t.Fatal("seed topic shadow fixture failed:", err)
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_domain_runtime"])); err != nil {
			t.Fatal(err)
		}
		var id, total int
		var correctTime, hiddenTranslation bool
		err = tx.QueryRow(ctx, `SELECT article_id, count(*) OVER (),
			ready_at = '2026-11-25 10:11:12Z'::timestamptz, serbian_summary IS NULL
			FROM topic_shadow_inputs LIMIT 1`).Scan(&id, &total, &correctTime, &hiddenTranslation)
		if err != nil || id != 21 || total != 1 || !correctTime || !hiddenTranslation {
			t.Fatalf("unexpected topic shadow input: id=%d count=%d ready=%v hidden_translation=%v err=%v",
				id, total, correctTime, hiddenTranslation, err)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO topic_shadow_checkpoints(policy_version,scan_after)
			VALUES ('test-v1','2026-11-25 10:00:00Z');
			INSERT INTO topic_shadow_decisions(policy_version,article_id,claim_token,ready_at,input)
			SELECT 'test-v1',article_id,claim_token,ready_at,'{}' FROM topic_shadow_inputs;
			INSERT INTO topic_shadow_editions(policy_version,cutoff_at,revision,created_at,complete,snapshot)
			VALUES ('test-v1','2026-11-25 12:00:00Z',1,now(),true,'{}')`); err != nil {
			t.Fatal("domain role could not persist isolated observations:", err)
		}
	})

	t.Run("domain/related news feedback and web delete cascade", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `INSERT INTO articles(id,title,url,processing_state) VALUES
			(811,'Source article','https://fixture.invalid/related/811','completed'),
			(812,'Related article','https://fixture.invalid/related/812','completed')`); err != nil {
			t.Fatal("seed related feedback fixture failed:", err)
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_domain_runtime"])); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `SELECT id FROM articles WHERE id IN (811,812) ORDER BY id FOR SHARE`); err != nil {
			t.Fatal("domain role could not lock feedback articles:", err)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO related_news_feedback(source_article_id,related_article_id,similarity_score)
			VALUES (811,812,0.82) ON CONFLICT (source_article_id,related_article_id) DO NOTHING;
			INSERT INTO related_news_feedback(source_article_id,related_article_id,similarity_score)
			VALUES (811,812,0.90) ON CONFLICT (source_article_id,related_article_id) DO NOTHING`); err != nil {
			t.Fatal("domain role could not insert related feedback:", err)
		}
		var score float64
		if err = tx.QueryRow(ctx, `SELECT similarity_score FROM related_news_feedback WHERE source_article_id=811 AND related_article_id=812`).Scan(&score); err != nil || score != 0.82 {
			t.Fatalf("domain role could not read related feedback: score=%v err=%v", score, err)
		}
		if _, err = tx.Exec(ctx, "RESET ROLE"); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_web_runtime"])); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `DELETE FROM articles WHERE id=812`); err != nil {
			t.Fatal("web role could not delete article referenced by related_news_feedback:", err)
		}
		if _, err = tx.Exec(ctx, "RESET ROLE"); err != nil {
			t.Fatal(err)
		}
		var remaining int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM related_news_feedback WHERE source_article_id=811 OR related_article_id=812`).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("expected cascade delete to remove feedback row, remaining=%d err=%v", remaining, err)
		}
	})

	t.Run("processing/dedup", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `INSERT INTO articles(id,title,source_title,url) VALUES(17,'Display title','Source title','https://fixture.invalid/dedup')`); err != nil {
			t.Fatal("seed dedup privilege fixture failed")
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_processing_runtime"])); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `UPDATE articles SET telegram_context='{}',completed_processing_claim='10000000-0000-4000-8000-000000000017' WHERE id=17;
			INSERT INTO article_dedup_observations(article_id,version,article_attempt,claim_token)
			SELECT id,1,1,completed_processing_claim FROM articles WHERE id=17 AND source_title='Source title';
			UPDATE article_dedup_observations SET article_attempt=2 WHERE article_id=17`); err != nil {
			t.Fatal("managed processing role could not record a dedup observation")
		}
		var attempt int
		if err = tx.QueryRow(ctx, `SELECT article_attempt FROM article_dedup_observations WHERE article_id=17`).Scan(&attempt); err != nil || attempt != 2 {
			t.Fatal("managed processing role could not read the updated dedup observation")
		}
	})

	t.Run("web/exact feed duplicate view", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `
			INSERT INTO sources(id,name,source_type,url)
			VALUES (701,'First publisher','telegram','https://fixture.invalid/first'),
			       (702,'Second publisher','telegram','https://fixture.invalid/second');
			INSERT INTO articles(id,source_id,title,url,published_at,fetched_at,processing_state,completed_processing_claim)
			SELECT 700+i, CASE WHEN i=3 THEN 702 ELSE 701 END,
			       'Title '||i, 'https://fixture.invalid/feed/'||i,
			       CASE WHEN i=7 THEN NULL ELSE timestamp '2026-11-19 11:31' + CASE WHEN i=4 THEN interval '1 minute' ELSE interval '0' END END,
			       timestamp '2026-11-19 11:32' + CASE WHEN i=2 THEN interval '20 minutes' ELSE interval '0' END,
			       'completed', md5(i::text)::uuid
			FROM generate_series(1,8) AS i;
			INSERT INTO article_dedup_observations(article_id,version,article_attempt,claim_token,exact_hash)
			SELECT 700+i,1,1,md5(CASE WHEN i=5 THEN 'stale' ELSE i::text END)::uuid,
			       decode(repeat(CASE WHEN i=6 THEN 'bb' ELSE 'aa' END,32),'hex')
			FROM generate_series(1,7) AS i;
		`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_web_runtime"])); err != nil {
			t.Fatal(err)
		}
		var pairs string
		err = tx.QueryRow(ctx, `SELECT string_agg(article_id || ':' || predecessor_id, ',' ORDER BY article_id)
			FROM article_feed_duplicate_predecessors`).Scan(&pairs)
		if err != nil || pairs != "702:701" {
			t.Fatalf("expected only the matching pair, got %q, %v", pairs, err)
		}
	})

	// Reserved snapshots are producer-owned even though web can edit settings.
	for _, prefix := range []string{"managed_digest_publication:", "managed_job_config:"} {
		protectedKey := prefix + "fixture"
		ordinaryKey := "ordinary_fixture_" + strings.TrimSuffix(prefix, ":")
		if _, err = pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,'{}'),($2,'{}')`, protectedKey, ordinaryKey); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, sql string
			args      []any
		}{
			{"insert", `INSERT INTO settings(key,value) VALUES($1,'{}')`, []any{prefix + "forged"}},
			{"update", `UPDATE settings SET value='{"forged":true}' WHERE key=$1`, []any{protectedKey}},
			{"delete", `DELETE FROM settings WHERE key=$1`, []any{protectedKey}},
			{"rename_from", `UPDATE settings SET key=$2 WHERE key=$1`, []any{protectedKey, ordinaryKey + "_renamed"}},
			{"rename_to", `UPDATE settings SET key=$2 WHERE key=$1`, []any{ordinaryKey, prefix + "renamed"}},
		} {
			t.Run("web/"+prefix+tc.name, func(t *testing.T) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_web_runtime"])); err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(ctx, tc.sql, tc.args...)
				requireDenied(t, err)
			})
		}
		t.Run("domain/"+prefix, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_domain_runtime"])); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES($1,'{}')`, prefix+"producer"); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, `UPDATE settings SET value='{"updated":true}' WHERE key=$1`, protectedKey); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, `DELETE FROM settings WHERE key=$1`, protectedKey); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("web/ordinary_settings_dml", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles["news_web_runtime"])); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES('ordinary_web_fixture','{}'); UPDATE settings SET value='{"ok":true}' WHERE key='ordinary_web_fixture'; DELETE FROM settings WHERE key='ordinary_web_fixture'`); err != nil {
			t.Fatal(err)
		}
	})
	for name, query := range map[string]string{
		"news_web_runtime":       "SELECT source_id,run_id,state,saved,fetched_at,error_code FROM article_ingestion_source_runs; SELECT * FROM managed_admin; SELECT * FROM installation_state; SELECT * FROM sources; SELECT * FROM editorial_digest_editions; SELECT j.id FROM background_jobs j JOIN background_job_idempotency_keys k ON k.job_id=j.id FOR UPDATE; SELECT occurrence_id FROM scheduler_occurrence_receipts FOR UPDATE",
		"news_domain_runtime":    "SELECT * FROM story_library_proposals; SELECT * FROM story_library_runs FOR UPDATE; UPDATE story_library_runs SET epoch=1,lease_until=now(),processed=0,reason='',through_at=now(),finished=true; UPDATE story_library_items SET embedding=NULL,decision=NULL,indexed=true; INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) SELECT id,1,1,now(),'{}' FROM story_library_runs; INSERT INTO story_library_reviews(run_id,story_id,article_id,revision,action) SELECT id,1,1,1,'test' FROM story_library_runs; INSERT INTO story_library_calls(run_id,operation,kind,nano) SELECT id,'test','responses',1 FROM story_library_runs; UPDATE story_library_calls SET unknown=false,rejected=false,result='{}'; SELECT * FROM story_archive FOR UPDATE; UPDATE story_archive SET lease_until=now(); UPDATE story_archive_items SET embedding=NULL,decision=NULL; INSERT INTO story_archive_calls(operation,kind,nano) VALUES('test','responses',1); UPDATE story_archive_calls SET unknown=false; SELECT * FROM viber_test_receipts; SELECT * FROM viber_digest_deliveries; SELECT * FROM viber_digest_parts; SELECT * FROM viber_channel_leases; SELECT * FROM push_installations; SELECT * FROM push_readiness_events; SELECT * FROM push_challenges; SELECT * FROM push_deliveries; SELECT * FROM push_rate_buckets; SELECT * FROM push_cutover; SELECT * FROM integration_credentials; SELECT * FROM topic_shadow_semantic_index; SELECT * FROM background_worker_status FOR UPDATE; SELECT * FROM article_processing_items FOR UPDATE; SELECT state FROM article_ingestion_runs FOR UPDATE; SELECT name FROM sources FOR SHARE",
		"news_worker_runtime":    "SELECT enqueue_viber_digest_delivery(); SELECT * FROM background_worker_status FOR UPDATE; SELECT * FROM background_jobs FOR UPDATE",
		"news_execution_runtime": "SELECT * FROM background_worker_status FOR UPDATE; SELECT * FROM background_jobs FOR UPDATE",
	} {
		t.Run(name+"/allowed", func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(ctx, "SET LOCAL ROLE "+ident(roles[name])); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(ctx, query); err != nil {
				t.Fatal(err)
			}
		})
	}
}

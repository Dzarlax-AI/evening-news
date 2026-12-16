package storyrouting

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestStreamRestoreAndResume(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("loopback PostgreSQL required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" {
		t.Fatal("loopback only")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("stream_%d", time.Now().UnixNano())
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
	exec := func(sql string) {
		if _, e := pool.Exec(ctx, sql); e != nil {
			t.Fatal(e)
		}
	}
	exec("create schema " + schema)
	defer exec("drop schema " + schema + " cascade")
	exec(`create table story_library_runs(id bigint primary key,ends_at timestamptz);insert into story_library_runs values(1,now()-interval '1 day');
 create table story_library_items(run_id bigint,article_id bigint,title text,summary text,embedding real[],decision jsonb);
 insert into story_library_items values(1,1,'first','first',array_fill(1::real,array[1536]),'{"anchors":["first"]}');
 create table articles(id bigint,completed_processing_claim text,processing_state text,is_advertisement boolean);
 create table topic_shadow_inputs(article_id bigint,claim_token text,ready_at timestamptz,title text,summary text);
 create table story_pilot_inputs(article_id bigint,claim_token text,embedding real[]);
 insert into articles values(2,'a','completed',false),(3,'b','completed',false),(4,'c','completed',false);
 insert into topic_shadow_inputs values(2,'a',now(),'second','second'),(3,'b',now(),'third','third'),(4,'c',now(),'fourth','fourth');
 insert into story_pilot_inputs values(2,'a',array_fill(2::real,array[1536])),(4,'c',array_fill(3::real,array[1536]))`)
	b, err := os.ReadFile("../migration/sql/037.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(string(b), "__SCHEMA_Q__", schema))
	exec(`insert into story_editions(revision,run_id,source_run,digest,active,streaming) values('demo',1,1,'fixture',true,true);
 insert into story_assignments values('demo',1,1,1,1,'standalone',now()-interval '2 days',true)`)
	ready := false
	for _, n := range []int{2, 4, 4} {
		var s stream
		err = s.cycle(ctx, pool, func(context.Context) error { return nil }, func(_ context.Context, id int64, _, _, _ string) ([]float32, error) {
			if id != 3 {
				t.Fatal("stored vector not reused")
			}
			if !ready {
				return nil, nil
			}
			v := make([]float32, 1536)
			v[0] = 1
			return v, nil
		})
		if err != nil || s.seq != n {
			t.Fatalf("seq=%d expected=%d err=%v", s.seq, n, err)
		}
		ready = true
	}
}

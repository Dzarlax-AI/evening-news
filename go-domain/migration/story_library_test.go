package migration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestStoryLibraryOperator(t *testing.T) {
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
	schema := fmt.Sprintf("library_test_%d", time.Now().UnixNano())
	exec := func(sql string) {
		t.Helper()
		if _, e := db.Exec(ctx, sql); e != nil {
			t.Fatalf("fixture SQL failed (%s)", libraryErrorCode(e))
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer func() { exec("ROLLBACK; DROP SCHEMA " + schema + " CASCADE") }()
	exec("SET search_path=" + schema + ",pg_catalog")
	exec(strings.ReplaceAll(storyArchiveSQL+storyLibrarySQL+libraryRecoverySQL, "__SCHEMA_Q__", schema))
	runID := "1"
	resumeAction := "checkpoint"
	script := func(action, cutoff string, allow bool) {
		t.Helper()
		dir := "../../scripts/"
		switch action {
		case "start", "catchup", "resume":
			dir = "testdata/"
		}
		b, e := os.ReadFile(dir + action + "_story_library.sql")
		if e != nil {
			t.Fatal(e)
		}
		sql := strings.NewReplacer("search_path=news", "search_path="+schema, ":'cutoff'", "'"+cutoff+" UTC'", ":'run_id'", runID, ":'action'", "'"+resumeAction+"'").Replace(string(b))
		_, e = db.Exec(ctx, sql)
		if !allow && libraryErrorCode(e) == "P0001" {
			exec("ROLLBACK")
			return
		}
		if e != nil || !allow {
			t.Fatalf("%s failed expectation (%s)", action, libraryErrorCode(e))
		}
	}
	check := func(query string) {
		t.Helper()
		var ok bool
		if e := db.QueryRow(ctx, query).Scan(&ok); e != nil || !ok {
			t.Fatalf("unexpected fixture state (%s)", libraryErrorCode(e))
		}
	}
	exec(`CREATE TABLE articles(id bigint PRIMARY KEY, fetched_at timestamp, title text DEFAULT 'fixture',summary text DEFAULT 'summary',
 processing_state text DEFAULT 'completed',processed boolean DEFAULT true,summary_processed boolean DEFAULT true,is_advertisement boolean DEFAULT false);
 CREATE TABLE topic_shadow_inputs(article_id bigint PRIMARY KEY,ready_at timestamptz);
 INSERT INTO articles(id,fetched_at) SELECT generate_series(1,7),'2020-01-01';
 UPDATE articles SET is_advertisement=true WHERE id=6;
 UPDATE articles SET summary=' ' WHERE id=7;
 INSERT INTO topic_shadow_inputs VALUES(1,'2020-01-02 UTC'),(5,'2020-02-01 UTC');
 INSERT INTO story_archive_items(seq,article_id,ready_at,approximate,title,summary,embedding,decision)
 SELECT id,id,now(),true,title,CASE WHEN id=2 THEN 'changed' ELSE summary END,array_fill(1::real,ARRAY[CASE WHEN id=3 THEN 1 ELSE 1536 END]),'{}'
 FROM articles WHERE id<=5;
 INSERT INTO story_archive_calls(operation,kind,nano,unknown) SELECT 'vector:'||id,'embeddings',1,id=4 FROM articles WHERE id<=5`)
	check("SELECT count(*)=0 FROM story_library_runs")
	script("start", "2020-02-01", true)
	script("start", "2020-02-01", false)
	check("SELECT total=4 AND approximate=3 AND NOT live AND NOT current_run AND NOT checkpoint_ok FROM story_library_runs")
	check("SELECT array_agg(article_id ORDER BY seq)=ARRAY[2,3,4,1]::bigint[] AND count(embedding)=1 AND max(article_id) FILTER(WHERE embedding IS NOT NULL)=1 AND count(decision)=0 FROM story_library_items")
	script("catchup", "2020-03-01", false)
	exec(`INSERT INTO articles(id,fetched_at) VALUES(8,'2020-01-03');
 UPDATE story_library_runs SET finished=true,processed=total;
 INSERT INTO story_library_calls(run_id,operation,kind,nano,unknown) VALUES(1,'test','responses',42,false)`)
	script("promote", "", false)
	script("catchup", "2020-03-01", true)
	check("SELECT total=6 AND processed=4 AND approximate=4 AND NOT finished AND catchup_done FROM story_library_runs")
	check("SELECT count(*)=2 AND count(embedding)=1 AND min(ready_at)='2020-02-01 UTC' FROM story_library_items WHERE seq>4")
	check("SELECT count(*)=1 AND sum(nano)=42 FROM story_library_calls")
	exec(`UPDATE story_library_runs SET finished=true,processed=total;
 UPDATE story_library_items SET indexed=true,decision='{}',embedding=array_fill(1::real,ARRAY[1536]);
 INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES(1,1,1,now(),'{}')`)
	script("catchup", "2020-04-01", false)
	script("promote", "", false)
	exec("UPDATE story_library_runs SET through_at=ends_at")
	script("promote", "", true)
	script("start", "2020-04-01", true)
	check("SELECT count(*)=2 AND count(*) FILTER(WHERE current_run AND id=1)=1 AND NOT bool_or(live) FROM story_library_runs")
	runID = "2"
	exec("UPDATE story_library_runs SET finished=true, processed=total, through_at=ends_at WHERE id=2")
	script("catchup", "2020-04-03", true)
	check("SELECT processed=total AND NOT finished AND catchup_done AND through_at<ends_at FROM story_library_runs WHERE id=2")
	script("abandon", "", false)
	exec("UPDATE story_library_runs SET stopped=true WHERE id=2")
	script("start", "2020-04-04", false)
	script("abandon", "", true)
	if _, e := db.Exec(ctx, "UPDATE story_library_runs SET stopped=false WHERE id=2"); libraryErrorCode(e) != "23514" {
		t.Fatal("abandoned run could be rearmed")
	}
	exec("INSERT INTO articles(id,fetched_at) SELECT generate_series(9,102),'2020-01-05'")
	script("start", "2020-04-04", true)
	runID = "3"
	exec(`UPDATE story_library_runs SET processed=total,finished=true,through_at=ends_at WHERE id=3;
 UPDATE story_library_items SET indexed=true,decision='{}',embedding=array_fill(1::real,ARRAY[1536]) WHERE run_id=3;
 INSERT INTO story_library_versions(run_id,story_id,revision,available_at,data) VALUES(3,1,1,now(),'{}')`)
	script("catchup", "2020-04-05", false)
	exec("UPDATE story_library_runs SET catchup_done=true WHERE id=3")
	script("promote", "", false)
	exec(`UPDATE story_library_runs SET finished=false,reason='Первые 100 материалов обработаны. Ожидается проверка.' WHERE id=3;
 INSERT INTO story_library_calls(run_id,operation,kind,nano) VALUES(3,'test','responses',42)`)
	script("resume", "", false)
	exec(`UPDATE story_library_calls SET nano=0,unknown=false,rejected=true WHERE run_id=3;
 INSERT INTO story_library_calls(run_id,operation,kind,nano) VALUES(3,'test','responses',42);
 UPDATE story_library_calls SET unknown=false,result='{}' WHERE run_id=3 AND unknown`)
	if _, e := db.Exec(ctx, "INSERT INTO story_library_calls(run_id,operation,kind,nano) VALUES(3,'test','responses',42)"); libraryErrorCode(e) != "23505" {
		t.Fatal("settled operation accepted twice")
	}
	script("resume", "", true)
	script("resume", "", false)
	check("SELECT checkpoint_ok AND reason='' AND total=100 FROM story_library_runs WHERE id=3")
	exec("UPDATE story_library_runs SET reason='Проверьте индекс библиотеки.' WHERE id=3")
	resumeAction = "config"
	script("resume", "", false)
	resumeAction = "index"
	script("resume", "", true)
	exec("UPDATE story_library_runs SET reason='Проверьте профиль AI библиотеки.' WHERE id=3")
	resumeAction = "config"
	script("resume", "", true)
	exec("UPDATE story_library_runs SET finished=true WHERE id=3")
	script("promote", "", true)
	check("SELECT current_run AND NOT live FROM story_library_runs WHERE id=3")
}

func libraryErrorCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return "no SQLSTATE"
}

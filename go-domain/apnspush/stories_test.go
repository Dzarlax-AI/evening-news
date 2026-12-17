package apnspush

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
	"github.com/jackc/pgx/v5/pgxpool"
)

type storyFixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	service *Service
	key     []byte
	nextArt int64
	nextSeq int64
	nextRun int64
}

func newStoryFixture(t *testing.T) *storyFixture {
	t.Helper()
	pool := pushTestDB(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	f := &storyFixture{t: t, pool: pool, key: key, nextArt: 100, nextSeq: 1, nextRun: 1}
	f.service = &Service{Pool: pool, Key: key, KeyID: "fixture-key", InstallationID: "domain-fixture", IPHashKey: key}
	f.exec(`INSERT INTO sources(id,name,source_type,url) VALUES(1,'S','rss','https://fixture.invalid/s')`)
	f.exec(`UPDATE push_cutover SET enabled=true,sender_enabled=true,story_enabled=true WHERE id=1`)
	f.edition("r1", true)
	return f
}

func (f *storyFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *storyFixture) edition(rev string, active bool) {
	f.t.Helper()
	f.exec(`INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES(now()-interval '1 day',now(),1,0)`)
	var run int64
	if err := f.pool.QueryRow(context.Background(), `SELECT max(id) FROM story_library_runs`).Scan(&run); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO story_editions(revision,run_id,source_run,digest,active,published) VALUES($1,$2,$2,'d',false,false)`, rev, run)
	if active {
		f.activate(rev)
	}
}

func (f *storyFixture) activate(rev string) {
	f.exec(`UPDATE story_editions SET active=false,published=false WHERE active`)
	f.exec(`UPDATE story_editions SET active=true,published=true WHERE revision=$1`, rev)
}

// article inserts an article and its assignment; root==0 makes it a story root.
func (f *storyFixture) article(rev string, root int64, title string) int64 {
	f.t.Helper()
	f.nextArt++
	id := f.nextArt
	f.exec(`INSERT INTO articles(id,source_id,title,summary,url,published_at,fetched_at,processing_state,summary_processed,is_advertisement) VALUES($1,1,$2,'sum',$3,now(),now(),'completed',true,false)`, id, title, fmt.Sprintf("https://fixture.invalid/%d", id))
	if root == 0 {
		root = id
	}
	f.exec(`INSERT INTO story_assignments(revision,seq,article_id,story_id,event_id,reason,ready_at,approximate) VALUES($1,$2,$3,$4,$3,'fixture',now(),false)`, rev, f.nextSeq, id, root)
	f.nextSeq++
	return id
}

func (f *storyFixture) translate(id int64, title string) {
	f.exec(`INSERT INTO article_localizations(article_id,locale,title,summary,input_fingerprint,prompt_version,model,status) VALUES($1,'sr-Latn',$2,'sazetak',repeat('a',64),'p','m','completed')`, id, title)
}

func (f *storyFixture) installation(n int, locale string, digest bool) (id string, token string) {
	f.t.Helper()
	id = fmt.Sprintf("%08x-1234-4234-8234-%012x", 900+n, 900+n)
	tok := []byte(fmt.Sprintf("story-token-%02d-0123456789abcdef", n))
	th := sha256.Sum256(tok)
	capHash := sha256.Sum256([]byte("cap" + id))
	env, err := credentialstore.Seal(f.key, "fixture-key", "domain-fixture", aadProvider(id, 1), tok)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`INSERT INTO push_installations(installation_id,capability_hash,token_hash,token_envelope_version,token_key_id,token_nonce,token_ciphertext,locale,environment,state,subscription_version,activated_at,version_changed_at,last_seen_at,digest) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'sandbox','active',1,now()-interval '1 minute',now()-interval '1 minute',now(),$9)`, id, capHash[:], th[:], env.Version, env.KeyID, env.Nonce, env.Ciphertext, locale, digest)
	return id, hex.EncodeToString(tok)
}

// follow subscribes at the current watermark of the active edition.
func (f *storyFixture) follow(inst string, key int64, rev string, seq int64) {
	f.t.Helper()
	f.exec(`INSERT INTO push_story_follows(installation_id,key,revision,seq) VALUES($1,$2,$3,$4)`, inst, key, rev, seq)
}

func (f *storyFixture) scan() {
	f.t.Helper()
	if err := f.service.scanStories(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *storyFixture) deliveries(inst string) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_deliveries WHERE kind='story' AND installation_id=$1`, inst).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *storyFixture) watermark(inst string, key int64) (rev string, seq int64, notified bool) {
	f.t.Helper()
	var r *string
	if err := f.pool.QueryRow(context.Background(), `SELECT revision,seq,notified_at IS NOT NULL FROM push_story_follows WHERE installation_id=$1 AND key=$2`, inst, key).Scan(&r, &seq, &notified); err != nil {
		f.t.Fatal(err)
	}
	if r != nil {
		rev = *r
	}
	return
}

func (f *storyFixture) rewind(inst string) {
	f.exec(`UPDATE push_story_follows SET notified_at=now()-interval '2 hours' WHERE installation_id=$1`, inst)
	f.exec(`UPDATE push_deliveries SET created_at=created_at-interval '2 hours' WHERE installation_id=$1 AND kind='story'`, inst)
}

type sentPush struct {
	path, collapse, pushType, priority string
	body                               map[string]any
}

func (f *storyFixture) sender(status int, sent *[]sentPush) *Sender {
	return &Sender{Credential: Credential{KeyID: "ABCDEFGHIJ", TeamID: "1234567890"}, Key: func() *ecdsa.PrivateKey { k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader); return k }(), Client: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		*sent = append(*sent, sentPush{path: r.URL.Path, collapse: r.Header.Get("apns-collapse-id"), pushType: r.Header.Get("apns-push-type"), priority: r.Header.Get("apns-priority"), body: m})
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}}
}

func TestStoryScanFlagOffCreatesNothing(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 0)
	f.exec(`UPDATE push_cutover SET story_enabled=false`)
	f.article("r1", root, "Second")
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("delivery created while flag off")
	}
}

func TestStoryScanCountsBatchesAndThrottles(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "One")
	f.scan()
	var count int
	if err := f.pool.QueryRow(context.Background(), `SELECT story_count FROM push_deliveries WHERE installation_id=$1`, inst).Scan(&count); err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	f.rewind(inst)
	for i := 0; i < 5; i++ {
		f.article("r1", root, fmt.Sprintf("More %d", i))
	}
	f.scan()
	if _, seq, _ := f.watermark(inst, root); seq != f.nextSeq-1 {
		t.Fatalf("watermark %d want %d", seq, f.nextSeq-1)
	}
	var latest int
	if err := f.pool.QueryRow(context.Background(), `SELECT story_count FROM push_deliveries WHERE installation_id=$1 ORDER BY created_at DESC LIMIT 1`, inst).Scan(&latest); err != nil || latest != 5 {
		t.Fatalf("five articles count=%d err=%v", latest, err)
	}
	// Within the hour nothing new is created.
	f.article("r1", root, "Later")
	f.scan()
	if f.deliveries(inst) != 2 {
		t.Fatalf("deliveries within the hour: %d", f.deliveries(inst))
	}
	f.rewind(inst)
	f.scan()
	if f.deliveries(inst) != 3 {
		t.Fatalf("after the hour: %d", f.deliveries(inst))
	}
}

func TestStoryScanThrottleOncePerMinute(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	clock := f.service.now()
	f.service.Now = func() time.Time { return clock }
	f.article("r1", root, "A")
	if err := f.service.scanStoriesThrottled(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.rewind(inst)
	f.article("r1", root, "B")
	if err := f.service.scanStoriesThrottled(context.Background()); err != nil || f.deliveries(inst) != 1 {
		t.Fatalf("second scan within a minute ran: %d %v", f.deliveries(inst), err)
	}
	clock = clock.Add(61 * time.Second)
	if err := f.service.scanStoriesThrottled(context.Background()); err != nil || f.deliveries(inst) != 2 {
		t.Fatalf("scan after a minute: %d %v", f.deliveries(inst), err)
	}
}

func TestStoryScanDailyCap(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	for i := 0; i < 6; i++ {
		f.article("r1", root, fmt.Sprintf("A%d", i))
		f.scan()
		f.rewind(inst)
	}
	if f.deliveries(inst) != 6 {
		t.Fatalf("expected 6 deliveries, got %d", f.deliveries(inst))
	}
	_, before, _ := f.watermark(inst, root)
	f.article("r1", root, "Seventh")
	f.scan()
	if f.deliveries(inst) != 6 {
		t.Fatal("seventh delivery in 24h created")
	}
	if _, after, _ := f.watermark(inst, root); after != before {
		t.Fatal("watermark moved on a capped scan")
	}
	f.exec(`UPDATE push_deliveries SET created_at=now()-interval '25 hours'`)
	f.scan()
	if f.deliveries(inst) != 7 {
		t.Fatal("news not delivered after the day rolled over")
	}
}

func TestStoryScanSerbianIgnoresUntranslated(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "sr-Latn", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	a := f.article("r1", root, "Bez prevoda")
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("untranslated article produced a push")
	}
	f.translate(a, "Sa prevodom")
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("translated article did not produce a push")
	}
}

func TestStoryScanEditionSwitchMovesWatermarkWithoutPush(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.edition("r2", false)
	f.nextSeq = 1
	r2root := f.article("r2", 0, "Root2")
	f.exec(`INSERT INTO story_keys(revision,story_id,key) VALUES('r2',$1,$2)`, r2root, root)
	f.article("r2", r2root, "In r2")
	f.activate("r2")
	f.scan()
	rev, seq, _ := f.watermark(inst, root)
	if rev != "r2" || seq != 2 || f.deliveries(inst) != 0 {
		t.Fatalf("rev=%s seq=%d deliveries=%d", rev, seq, f.deliveries(inst))
	}
	f.rewind(inst)
	f.article("r2", r2root, "New in r2")
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("new article in the new edition did not push")
	}
}

func TestStoryScanAliasIsRewrittenOrDropped(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	other, _ := f.installation(2, "ru", true)
	root := f.article("r1", 0, "Root")
	f.exec(`INSERT INTO story_keys(revision,story_id,key) VALUES('r1',$1,$2)`, root, root+5000)
	live := root + 5000
	// root (alias) -> live key in r1
	f.exec(`INSERT INTO story_key_aliases(alias,key,revision) VALUES($1,$2,'r1')`, root+9000, live)
	f.follow(inst, root+9000, "r1", 0)
	f.follow(other, root+9000, "r1", 0)
	f.follow(other, live, "r1", 0)
	f.article("r1", root, "Child")
	f.scan()
	if _, _, _ = f.watermark(inst, live); f.deliveries(inst) != 1 {
		t.Fatalf("aliased follow did not push under the live key: %d", f.deliveries(inst))
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_story_follows WHERE installation_id=$1 AND key=$2`, inst, root+9000).Scan(&n); err != nil || n != 0 {
		t.Fatalf("alias row left: %d %v", n, err)
	}
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_story_follows WHERE installation_id=$1`, other).Scan(&n); err != nil || n != 1 {
		t.Fatalf("duplicate alias follow not dropped: %d %v", n, err)
	}
}

func TestStoryScanIgnoresAdsUncompletedAndExcluded(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	ad := f.article("r1", root, "Ad")
	f.exec(`UPDATE articles SET is_advertisement=true WHERE id=$1`, ad)
	pending := f.article("r1", root, "Pending")
	f.exec(`UPDATE articles SET processing_state='pending' WHERE id=$1`, pending)
	f.article("r1", root, "   ")
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("invisible articles produced a push")
	}
	f.article("r1", root, "Visible")
	f.exec(`INSERT INTO story_exclusions(revision,story_id,reason) VALUES('r1',$1,'x')`, root)
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("excluded story produced a push")
	}
	f.exec(`DELETE FROM story_exclusions`)
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("visible article not pushed")
	}
	// Invisible ones were counted by the watermark, so they are not rescanned.
	if _, seq, _ := f.watermark(inst, root); seq != f.nextSeq-1 {
		t.Fatalf("watermark %d", seq)
	}
}

func TestStoryScanSkipsInactiveInstallations(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "x")
	f.exec(`UPDATE push_installations SET state='disabled',token_envelope_version=NULL,token_key_id=NULL,token_nonce=NULL,token_ciphertext=NULL`)
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("inactive installation got a push")
	}
}

func TestDigestFanoutSkipsDigestFalse(t *testing.T) {
	f := newStoryFixture(t)
	a, _ := f.installation(1, "ru", true)
	b, _ := f.installation(2, "ru", false)
	const editionID = "44444444-4444-4444-8444-444444444444"
	insertPushFixtureEdition(t, f.pool, editionID, "ru")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,now() FROM editorial_digest_editions WHERE id=$1`, editionID)
	if err := f.service.fanout(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	var na, nb int
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_deliveries WHERE kind='digest' AND installation_id=$1`, a).Scan(&na)
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_deliveries WHERE kind='digest' AND installation_id=$1`, b).Scan(&nb)
	if na != 1 || nb != 0 {
		t.Fatalf("digest=true got %d, digest=false got %d", na, nb)
	}
}

func TestStoryPayloadNameFallbackPluralsAndCollapse(t *testing.T) {
	f := newStoryFixture(t)
	inst, token := f.installation(1, "ru", false)
	root := f.article("r1", 0, "Корневая новость")
	f.follow(inst, root, "r1", 1)
	for i := 0; i < 2; i++ {
		f.article("r1", root, fmt.Sprintf("Новость %d", i))
	}
	f.scan()
	var sent []sentPush
	if err := f.service.Process(context.Background(), f.sender(200, &sent), 10); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d", len(sent))
	}
	p := sent[0]
	aps := p.body["aps"].(map[string]any)
	alert := aps["alert"].(map[string]any)
	if alert["title"] != "Корневая новость" || alert["body"] != "+2 новости · Новость 1" {
		t.Fatalf("fallback payload: %v", alert)
	}
	if aps["thread-id"] != fmt.Sprintf("story-%d", root) || aps["sound"] != "default" || p.body["type"] != "story_update" || p.body["version"] != float64(1) || p.body["key"] != float64(root) || p.body["locale"] != "ru" {
		t.Fatalf("payload: %v", p.body)
	}
	if p.collapse != fmt.Sprintf("story-%d-ru", root) || p.pushType != "alert" || p.priority != "5" || !strings.HasSuffix(p.path, token) {
		t.Fatalf("headers: %+v", p)
	}
	var state string
	if err := f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE kind='story'`).Scan(&state); err != nil || state != "accepted" {
		t.Fatalf("state %q %v", state, err)
	}
	// A stored name wins over the fallback.
	f.exec(`INSERT INTO story_names(key,locale,name,basis) VALUES($1,'ru','Имя сюжета',3)`, root)
	d := delivery{StoryKey: root, StoryCount: 1, Locale: "ru"}
	raw, _, found, err := f.service.storyPayload(context.Background(), d)
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	alert = m["aps"].(map[string]any)["alert"].(map[string]any)
	if alert["title"] != "Имя сюжета" || alert["body"] != "Новость 1" {
		t.Fatalf("named payload: %v", alert)
	}
}

func TestStoryPayloadSerbianAndMissingStory(t *testing.T) {
	f := newStoryFixture(t)
	root := f.article("r1", 0, "Koren")
	f.translate(root, "Koren sr")
	a := f.article("r1", root, "Ruski")
	f.translate(a, "Srpski naslov")
	raw, collapse, found, err := f.service.storyPayload(context.Background(), delivery{StoryKey: root, StoryCount: 3, Locale: "sr-Latn"})
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	alert := m["aps"].(map[string]any)["alert"].(map[string]any)
	if alert["title"] != "Koren sr" || alert["body"] != "+3 vesti · Srpski naslov" || collapse != fmt.Sprintf("story-%d-sr-Latn", root) {
		t.Fatalf("%v %s", alert, collapse)
	}
	if _, _, found, err = f.service.storyPayload(context.Background(), delivery{StoryKey: 999999, StoryCount: 1, Locale: "ru"}); err != nil || found {
		t.Fatalf("missing story found=%v err=%v", found, err)
	}
}

func TestStoryRejectedWithoutAPNsWhenStoryGone(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "x")
	f.scan()
	f.exec(`UPDATE articles SET title='' WHERE true`)
	var sent []sentPush
	if err := f.service.Process(context.Background(), f.sender(200, &sent), 10); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE kind='story'`).Scan(&state); err != nil || state != "rejected" || len(sent) != 0 {
		t.Fatalf("state=%q sent=%d err=%v", state, len(sent), err)
	}
}

func TestStory410InvalidatesAndRetriesOn429(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "x")
	f.scan()
	var sent []sentPush
	if err := f.service.Process(context.Background(), f.sender(429, &sent), 10); err != nil {
		t.Fatal(err)
	}
	var state string
	_ = f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE kind='story'`).Scan(&state)
	if state != "retry_wait" {
		t.Fatalf("429 state %q", state)
	}
	f.exec(`UPDATE push_deliveries SET next_attempt_at=now()-interval '1 second'`)
	if err := f.service.Process(context.Background(), f.sender(410, &sent), 10); err != nil {
		t.Fatal(err)
	}
	var inState string
	_ = f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE kind='story'`).Scan(&state)
	_ = f.pool.QueryRow(context.Background(), `SELECT state FROM push_installations WHERE installation_id=$1`, inst).Scan(&inState)
	if state != "rejected" || inState != "invalid" {
		t.Fatalf("410 delivery=%q installation=%q", state, inState)
	}
}

func TestStoryFollowExpiryAfterSixtyDays(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.follow(inst, root+1, "r1", 1)
	f.exec(`UPDATE push_story_follows SET last_activity_at=now()-interval '61 days' WHERE key=$1`, root+1)
	if err := f.service.housekeep(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_story_follows`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("follows left %d %v", n, err)
	}
}

func TestStoryBodyHelpers(t *testing.T) {
	for n, want := range map[int]string{1: "новость", 2: "новости", 4: "новости", 5: "новостей", 11: "новостей", 12: "новостей", 14: "новостей", 20: "новостей", 21: "новость", 22: "новости", 24: "новости", 25: "новостей", 111: "новостей"} {
		if got := russianNews(n); got != want {
			t.Errorf("%d: %s want %s", n, got, want)
		}
	}
	body := storyBody("ru", 5, strings.Repeat("я", 400))
	if utf8.RuneCountInString(body) != storyBodyMaxRunes || !utf8.ValidString(body) || !strings.HasSuffix(body, "…") {
		t.Fatalf("truncation: %d", utf8.RuneCountInString(body))
	}
	if storyBody("ru", 1, "Один") != "Один" || storyBody("sr-Latn", 2, "X") != "+2 vesti · X" {
		t.Fatal("body forms")
	}
}

// clone inserts another active installation with the same APNs token and
// environment, activated `ago` before now.
func (f *storyFixture) clone(from string, n int, ago string) string {
	f.t.Helper()
	id := fmt.Sprintf("%08x-1234-4234-8234-%012x", 900+n, 900+n)
	f.exec(`INSERT INTO push_installations(installation_id,capability_hash,token_hash,token_envelope_version,token_key_id,token_nonce,token_ciphertext,locale,environment,state,subscription_version,activated_at,version_changed_at,last_seen_at,digest)
 SELECT $2,capability_hash,token_hash,token_envelope_version,token_key_id,token_nonce,token_ciphertext,locale,environment,state,subscription_version,now()-$3::interval,version_changed_at,last_seen_at,digest FROM push_installations WHERE installation_id=$1`, from, id, ago)
	return id
}

func TestStorySharedTokenOnlyNewestInstallationGetsPush(t *testing.T) {
	f := newStoryFixture(t)
	old, _ := f.installation(1, "ru", true)
	newer := f.clone(old, 2, "10 seconds")
	root := f.article("r1", 0, "Root")
	f.follow(old, root, "r1", 1)
	f.follow(newer, root, "r1", 1)
	f.article("r1", root, "Second")
	f.scan()
	if f.deliveries(old) != 0 || f.deliveries(newer) != 1 {
		t.Fatalf("old=%d newer=%d", f.deliveries(old), f.deliveries(newer))
	}
}

func TestStoryDailyCapIsPerTokenNotPerInstallation(t *testing.T) {
	f := newStoryFixture(t)
	old, _ := f.installation(1, "ru", true)
	newer := f.clone(old, 2, "10 seconds")
	f.exec(`UPDATE push_installations SET state='disabled' WHERE installation_id=$1`, old)
	root := f.article("r1", 0, "Root")
	for i := 0; i < storyDailyCap; i++ {
		f.exec(`INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count)
 SELECT $1,1,'ru',token_hash,environment,'story','accepted',now()+interval '1 hour',gen_random_uuid(),$2,1 FROM push_installations WHERE installation_id=$1`, old, int64(i+1))
	}
	f.follow(newer, root, "r1", 0)
	f.article("r1", root, "Second")
	f.scan()
	if f.deliveries(newer) != 0 {
		t.Fatal("cap counted per installation instead of per token")
	}
}

func TestProcessContinuesWhenStoryScanFails(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	const editionID = "55555555-5555-4555-8555-555555555555"
	insertPushFixtureEdition(t, f.pool, editionID, "ru")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,now() FROM editorial_digest_editions WHERE id=$1`, editionID)
	f.exec(`ALTER TABLE story_editions RENAME TO story_editions_broken`)
	var sent []sentPush
	if err := f.service.Process(context.Background(), f.sender(200, &sent), 10); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("digest not sent after a failed scan: %d (installation %s)", len(sent), inst)
	}
}

func TestStoryPayloadSerbianTitleFallsBackToTranslatedMember(t *testing.T) {
	f := newStoryFixture(t)
	root := f.article("r1", 0, "Ruski koren")
	later := f.article("r1", root, "Ruski clan")
	f.translate(later, "Srpski clan")
	raw, _, found, err := f.service.storyPayload(context.Background(), delivery{StoryKey: root, StoryCount: 1, Locale: "sr-Latn"})
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if title := m["aps"].(map[string]any)["alert"].(map[string]any)["title"]; title != "Srpski clan" {
		t.Fatalf("title %v", title)
	}
	f.exec(`DELETE FROM article_localizations`)
	if _, _, found, err = f.service.storyPayload(context.Background(), delivery{StoryKey: root, StoryCount: 1, Locale: "sr-Latn"}); err != nil || found {
		t.Fatalf("no translation: found=%v err=%v", found, err)
	}
}

func TestStoryFlagOffStopsQueuedDeliveries(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", false)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "Second")
	f.scan()
	f.exec(`UPDATE push_cutover SET story_enabled=false`)
	var sent []sentPush
	if err := f.service.Process(context.Background(), f.sender(200, &sent), 10); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE kind='story'`).Scan(&state); err != nil || state != "pending" || len(sent) != 0 {
		t.Fatalf("state=%q sent=%d err=%v", state, len(sent), err)
	}
	f.exec(`UPDATE push_cutover SET story_enabled=true`)
	if err := f.service.Process(context.Background(), f.sender(200, &sent), 10); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d after re-enabling", len(sent))
	}
}

func TestUpdateDigestFalseCancelsQueuedDigests(t *testing.T) {
	f := newStoryFixture(t)
	inst, token := f.installation(1, "ru", true)
	capText := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	capHash, ok := capabilityHash(capText)
	if !ok {
		t.Fatal("capability")
	}
	f.exec(`UPDATE push_installations SET capability_hash=$2 WHERE installation_id=$1`, inst, capHash)
	const editionID = "66666666-6666-4666-8666-666666666666"
	insertPushFixtureEdition(t, f.pool, editionID, "ru")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,now() FROM editorial_digest_editions WHERE id=$1`, editionID)
	if err := f.service.fanout(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count)
 SELECT installation_id,1,'ru',token_hash,environment,'story','pending',now()+interval '1 hour',gen_random_uuid(),1,1 FROM push_installations WHERE installation_id=$1`, inst)
	no := false
	in := Registration{InstallationID: inst, DeviceToken: token, Locale: "ru", Environment: "sandbox", Digest: &no}
	if _, err := f.service.Update(context.Background(), inst, in, capText, "192.0.2.77", 1); err != nil {
		t.Fatal(err)
	}
	var digests, stories int
	_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE kind='digest' AND state IN ('pending','retry_wait')),count(*) FILTER (WHERE kind='story' AND state='pending') FROM push_deliveries WHERE installation_id=$1`, inst).Scan(&digests, &stories)
	if digests != 0 || stories != 1 {
		t.Fatalf("queued digests=%d stories=%d", digests, stories)
	}
}

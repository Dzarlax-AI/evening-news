package apnspush

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func (f *followFixture) queue(t *testing.T, kind, state string, key int64) {
	t.Helper()
	q := `INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count)
 SELECT installation_id,1,'ru',token_hash,environment,'story',$2,now()+interval '1 hour',gen_random_uuid(),$3,1 FROM push_installations WHERE installation_id=$1`
	if _, err := f.pool.Exec(context.Background(), q, f.id, state, key); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresUnfollowCancelsQueuedStoryDeliveries(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.60", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.60", 5000); err != nil {
		t.Fatal(err)
	}
	f.queue(t, "story", "pending", 100)
	f.queue(t, "story", "retry_wait", 555) // alias of 100
	f.queue(t, "story", "accepted", 100)
	f.queue(t, "story", "pending", 5000)
	if err := f.svc.Unfollow(ctx, f.id, f.cap, "192.0.2.60", 555); err != nil {
		t.Fatal(err)
	}
	rows, err := f.pool.Query(ctx, `SELECT story_key,state FROM push_deliveries WHERE kind='story' ORDER BY story_key,state`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var k int64
		var st string
		_ = rows.Scan(&k, &st)
		got = append(got, fmt.Sprintf("%d:%s", k, st))
	}
	want := []string{"100:accepted", "100:cancelled", "555:cancelled", "5000:pending"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("deliveries %v want %v", got, want)
	}
}

func TestPostgresStoredAliasFollowIsSeenByUnfollowAndFollow(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	const ip = "192.0.2.61"
	// A stored alias follow is removed by unfollowing the live key.
	f.exec(t, `INSERT INTO push_story_follows(installation_id,key,revision,seq) VALUES($1,555,'r1',7)`, f.id)
	if err := f.svc.Unfollow(ctx, f.id, f.cap, ip, 100); err != nil {
		t.Fatal(err)
	}
	if got := f.keys(t); len(got) != 0 {
		t.Fatalf("alias follow survived unfollow of live key: %v", got)
	}
	// Re-follow at the limit: the alias row becomes the live row, keeping its watermark.
	f.exec(t, `INSERT INTO push_story_follows(installation_id,key,revision,seq) VALUES($1,555,'r1',7)`, f.id)
	f.exec(t, `INSERT INTO push_story_follows(installation_id,key,revision,seq) SELECT $1,5000+i,'r1',1 FROM generate_series(0,198) i`, f.id)
	live, err := f.svc.Follow(ctx, f.id, f.cap, ip, 100)
	if err != nil || live != 100 {
		t.Fatalf("follow at limit: %d %v", live, err)
	}
	var n int
	var seq int64
	if err = f.pool.QueryRow(ctx, `SELECT count(*),(SELECT seq FROM push_story_follows WHERE installation_id=$1 AND key=100) FROM push_story_follows WHERE installation_id=$1`, f.id).Scan(&n, &seq); err != nil || n != 200 || seq != 7 {
		t.Fatalf("n=%d seq=%d err=%v", n, seq, err)
	}
	// Both rows present: the alias row is dropped, the live row kept.
	f.exec(t, `INSERT INTO push_story_follows(installation_id,key,revision,seq) VALUES($1,555,'r1',3)`, f.id)
	if _, err = f.svc.Follow(ctx, f.id, f.cap, ip, 555); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(ctx, `SELECT count(*) FROM push_story_follows WHERE installation_id=$1 AND key IN (100,555)`, f.id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows for story: %d %v", n, err)
	}
}

func (f *followFixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterDigestFalseCancelsQueuedDigestsOnly(t *testing.T) {
	f := newStoryFixture(t)
	inst, token := f.installation(1, "ru", true)
	capText := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	capHash, _ := capabilityHash(capText)
	f.exec(`UPDATE push_installations SET capability_hash=$2 WHERE installation_id=$1`, inst, capHash)
	const editionID = "77777777-7777-4777-8777-777777777777"
	insertPushFixtureEdition(t, f.pool, editionID, "ru")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,now() FROM editorial_digest_editions WHERE id=$1`, editionID)
	if err := f.service.fanout(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	queued := func() (n int) {
		_ = f.pool.QueryRow(context.Background(), `SELECT count(*) FROM push_deliveries WHERE installation_id=$1 AND kind='digest' AND state IN ('pending','retry_wait')`, inst).Scan(&n)
		return
	}
	if queued() != 1 {
		t.Fatalf("fixture digests=%d", queued())
	}
	in := Registration{InstallationID: inst, DeviceToken: token, Locale: "ru", Environment: "sandbox"}
	if _, status, err := f.service.Register(context.Background(), in, capText, "192.0.2.80"); err != nil || status != 200 || queued() != 1 {
		t.Fatalf("omitted: %d %v queued=%d", status, err, queued())
	}
	yes := true
	in.Digest = &yes
	if _, status, err := f.service.Register(context.Background(), in, capText, "192.0.2.80"); err != nil || status != 200 || queued() != 1 {
		t.Fatalf("true: %d %v queued=%d", status, err, queued())
	}
	no := false
	in.Digest = &no
	if _, status, err := f.service.Register(context.Background(), in, capText, "192.0.2.80"); err != nil || status != 200 || queued() != 0 {
		t.Fatalf("false: %d %v queued=%d", status, err, queued())
	}
}

func TestClaimCancelsStoryDeliveryOfOlderInstallation(t *testing.T) {
	f := newStoryFixture(t)
	old, _ := f.installation(1, "ru", true)
	newer := f.clone(old, 2, "10 seconds")
	for _, id := range []string{old, newer} {
		f.exec(`INSERT INTO push_deliveries(installation_id,subscription_version,locale,token_hash,environment,kind,state,expires_at,apns_id,story_key,story_count)
 SELECT installation_id,1,'ru',token_hash,environment,'story','pending',now()+interval '1 hour',gen_random_uuid(),5,1 FROM push_installations WHERE installation_id=$1`, id)
	}
	for i := 0; i < 3; i++ {
		d, ok, err := f.service.claim(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if ok && d.InstallationID != newer {
			t.Fatalf("claimed delivery of the older installation")
		}
	}
	var st string
	if err := f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE installation_id=$1`, old).Scan(&st); err != nil || st != "cancelled" {
		t.Fatalf("old state %q %v", st, err)
	}
	if err := f.pool.QueryRow(context.Background(), `SELECT state FROM push_deliveries WHERE installation_id=$1`, newer).Scan(&st); err != nil || st != "sending" {
		t.Fatalf("newer state %q %v", st, err)
	}
}

func TestStoryRootsUnmappedFallbackIgnoresKeyCarriedByAnotherStory(t *testing.T) {
	f := newStoryFixture(t)
	a := f.article("r1", 0, "A")
	b := f.article("r1", 0, "B")
	f.exec(`INSERT INTO story_keys(revision,story_id,key) VALUES('r1',$1,$2)`, b, a)
	rows, err := f.pool.Query(context.Background(), storyRoots, "r1", a)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		got = append(got, id)
	}
	if !reflect.DeepEqual(got, []int64{b}) {
		t.Fatalf("roots %v want [%d]", got, b)
	}
}

func TestStoryHourlyCooldownSurvivesRefollow(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "ru", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	f.article("r1", root, "Second")
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("first push missing")
	}
	f.exec(`DELETE FROM push_story_follows WHERE installation_id=$1`, inst)
	f.follow(inst, root, "r1", 1)
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("re-follow bypassed the hourly cooldown")
	}
	if _, seq, _ := f.watermark(inst, root); seq != 1 {
		t.Fatalf("watermark moved during cooldown: %d", seq)
	}
	f.exec(`UPDATE push_deliveries SET created_at=now()-interval '2 hours'`)
	f.scan()
	if f.deliveries(inst) != 2 {
		t.Fatal("no push after the cooldown")
	}
}

func lastCount(t *testing.T, f *storyFixture, inst string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT story_count FROM push_deliveries WHERE installation_id=$1 AND kind='story' ORDER BY created_at DESC LIMIT 1`, inst).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStoryScanSerbianTranslationGap(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "sr-Latn", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	a := f.article("r1", root, "A")
	b := f.article("r1", root, "B")
	f.translate(b, "B sr")
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("announced past a pending gap")
	}
	if _, seq, _ := f.watermark(inst, root); seq != 1 {
		t.Fatalf("watermark %d", seq)
	}
	// Out-of-order translation: both are announced, once.
	f.translate(a, "A sr")
	f.scan()
	if f.deliveries(inst) != 1 || lastCount(t, f, inst) != 2 {
		t.Fatalf("deliveries=%d", f.deliveries(inst))
	}
	f.rewind(inst)
	f.scan()
	if f.deliveries(inst) != 1 {
		t.Fatal("counted twice")
	}
	// Items before a gap are announced; the one after waits.
	c := f.article("r1", root, "C")
	d := f.article("r1", root, "D")
	e := f.article("r1", root, "E")
	f.translate(c, "C sr")
	f.translate(e, "E sr")
	f.rewind(inst)
	f.scan()
	if f.deliveries(inst) != 2 || lastCount(t, f, inst) != 1 {
		t.Fatalf("before gap: deliveries=%d", f.deliveries(inst))
	}
	if _, seq, _ := f.watermark(inst, root); seq != 4 {
		t.Fatalf("watermark %d, want just below the gap", seq)
	}
	f.translate(d, "D sr")
	f.rewind(inst)
	f.scan()
	if f.deliveries(inst) != 3 || lastCount(t, f, inst) != 2 {
		t.Fatalf("after gap: deliveries=%d count=%d", f.deliveries(inst), lastCount(t, f, inst))
	}
}

func TestStoryScanSerbianStuckItemStopsBlockingAfterTwoHours(t *testing.T) {
	f := newStoryFixture(t)
	inst, _ := f.installation(1, "sr-Latn", true)
	root := f.article("r1", 0, "Root")
	f.follow(inst, root, "r1", 1)
	stuck := f.article("r1", root, "Stuck")
	b := f.article("r1", root, "B")
	f.translate(b, "B sr")
	f.scan()
	if f.deliveries(inst) != 0 {
		t.Fatal("fresh gap did not block")
	}
	f.exec(`UPDATE story_assignments SET ready_at=now()-interval '3 hours' WHERE article_id=$1`, stuck)
	f.scan()
	if f.deliveries(inst) != 1 || lastCount(t, f, inst) != 1 {
		t.Fatalf("old gap still blocks: %d", f.deliveries(inst))
	}
	if _, seq, _ := f.watermark(inst, root); seq != 3 {
		t.Fatalf("watermark %d", seq)
	}
}

func TestStoryPayloadResolvesAliasAndLimits(t *testing.T) {
	f := newStoryFixture(t)
	root := f.article("r1", 0, strings.Repeat("Я", 300))
	f.article("r1", root, strings.Repeat("ж", 400))
	f.exec(`INSERT INTO story_key_aliases(alias,key,revision) VALUES(777,$1,'r1')`, root)
	raw, collapse, found, err := f.service.storyPayload(context.Background(), delivery{StoryKey: 777, StoryCount: 1, Locale: "ru"})
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	aps := m["aps"].(map[string]any)
	title := aps["alert"].(map[string]any)["title"].(string)
	if m["key"] != float64(root) || aps["thread-id"] != fmt.Sprintf("story-%d", root) || collapse != fmt.Sprintf("story-%d-ru", root) {
		t.Fatalf("alias not resolved: %v %q", m, collapse)
	}
	if utf8.RuneCountInString(title) != 120 || !strings.HasSuffix(title, "…") {
		t.Fatalf("title runes=%d", utf8.RuneCountInString(title))
	}
}

func TestBuildStoryPayloadFitsLimit(t *testing.T) {
	body := strings.Repeat("<&>", 5000)
	raw, err := buildStoryPayload("T", body, 5, "ru")
	if err != nil || len(raw) > storyPayloadMaxBytes {
		t.Fatalf("len=%d err=%v", len(raw), err)
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		t.Fatal("invalid json")
	}
	if got := m["aps"].(map[string]any)["alert"].(map[string]any)["body"].(string); got == "" {
		t.Fatal("body emptied needlessly")
	}
}

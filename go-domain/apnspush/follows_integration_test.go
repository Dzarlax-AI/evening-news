package apnspush

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

type followFixture struct {
	pool *pgxpool.Pool
	svc  *Service
	h    *Handler
	id   string
	cap  string
}

// newFollowFixture creates a pending installation plus an active published
// edition r1: live keys 100, 101->900 (story_keys), 5000..5299; alias 555->100.
func newFollowFixture(t *testing.T) *followFixture {
	t.Helper()
	ctx := context.Background()
	pool := pushTestDB(t)
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	svc := &Service{Pool: pool, Key: key, KeyID: "fixture-key", InstallationID: "domain-fixture", IPHashKey: key}
	f := &followFixture{pool: pool, svc: svc, h: &Handler{Service: svc, Token: "t"}, id: "d1234567-1234-4234-8234-123456789abc", cap: randomCapability(t)}
	in := Registration{InstallationID: f.id, DeviceToken: hex.EncodeToString([]byte("0123456789abcdef")), Locale: "ru", Environment: "sandbox"}
	if _, status, err := svc.Register(ctx, in, f.cap, "192.0.2.50"); err != nil || status != 202 {
		t.Fatalf("register: %d %v", status, err)
	}
	for _, q := range []string{
		`INSERT INTO story_library_runs(started_at,ends_at,total,approximate) VALUES(now()-interval '1 day',now(),0,0)`,
		`INSERT INTO story_editions(revision,run_id,source_run,digest,active,published) SELECT 'r1',id,id,'d',true,true FROM story_library_runs`,
		`INSERT INTO story_assignments(revision,seq,article_id,story_id,event_id,reason,ready_at,approximate) VALUES
 ('r1',1,100,100,100,'x',now(),false),('r1',2,101,101,101,'x',now(),false),('r1',3,102,100,100,'x',now(),false)`,
		`INSERT INTO story_assignments(revision,seq,article_id,story_id,event_id,reason,ready_at,approximate) SELECT 'r1',10+i,5000+i,5000+i,5000+i,'x',now(),false FROM generate_series(0,299) i`,
		`INSERT INTO story_keys(revision,story_id,key) VALUES('r1',101,900)`,
		`INSERT INTO story_key_aliases(alias,key,revision) VALUES(555,100,'r1'),(101,900,'r1')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("fixture %q: %v", q, err)
		}
	}
	return f
}

func (f *followFixture) keys(t *testing.T) []int64 {
	t.Helper()
	k, err := f.svc.Follows(context.Background(), f.id, f.cap, "192.0.2.51")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestPostgresFollowUnfollowAliasAndUnknown(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	const ip = "192.0.2.51"
	if got := f.keys(t); got == nil || len(got) != 0 {
		t.Fatalf("empty list = %#v, want []", got)
	}
	live, err := f.svc.Follow(ctx, f.id, f.cap, ip, 100)
	if err != nil || live != 100 {
		t.Fatalf("follow 100: %d %v", live, err)
	}
	var rev string
	var seq int64
	// Watermark: max(seq) of the active edition (10+299).
	if err = f.pool.QueryRow(ctx, `SELECT revision,seq FROM push_story_follows WHERE installation_id=$1 AND key=100`, f.id).Scan(&rev, &seq); err != nil || rev != "r1" || seq != 309 {
		t.Fatalf("watermark rev=%q seq=%d err=%v", rev, seq, err)
	}
	// A repeat changes nothing except activity, and keeps the original watermark.
	if _, err = f.pool.Exec(ctx, `UPDATE push_story_follows SET seq=1,last_activity_at=now()-interval '3 days'`); err != nil {
		t.Fatal(err)
	}
	if live, err = f.svc.Follow(ctx, f.id, f.cap, ip, 100); err != nil || live != 100 {
		t.Fatalf("repeat follow: %d %v", live, err)
	}
	var n int
	var fresh bool
	if err = f.pool.QueryRow(ctx, `SELECT count(*),bool_and(seq=1),bool_and(last_activity_at>now()-interval '1 hour') FROM push_story_follows`).Scan(&n, new(bool), &fresh); err != nil || n != 1 || !fresh {
		t.Fatalf("repeat: n=%d fresh=%v err=%v", n, fresh, err)
	}
	var keptSeq bool
	if err = f.pool.QueryRow(ctx, `SELECT seq=1 FROM push_story_follows`).Scan(&keptSeq); err != nil || !keptSeq {
		t.Fatalf("repeat reset the watermark: %v %v", keptSeq, err)
	}
	// Alias resolves to the live key; key 101 is only an alias (its story key is 900).
	if live, err = f.svc.Follow(ctx, f.id, f.cap, ip, 555); err != nil || live != 100 {
		t.Fatalf("alias follow: %d %v", live, err)
	}
	if live, err = f.svc.Follow(ctx, f.id, f.cap, ip, 101); err != nil || live != 900 {
		t.Fatalf("story_id behind a custom key must resolve through alias: %d %v", live, err)
	}
	if got := f.keys(t); !reflect.DeepEqual(got, []int64{100, 900}) {
		t.Fatalf("keys=%v", got)
	}
	for _, k := range []int64{424242, 102} { // unknown; 102 is a member, not a root
		if _, err = f.svc.Follow(ctx, f.id, f.cap, ip, k); !errors.Is(err, ErrNotFound) {
			t.Fatalf("follow %d = %v, want not found", k, err)
		}
	}
	// DELETE by alias removes the live follow; unknown or absent keys are fine.
	if err = f.svc.Unfollow(ctx, f.id, f.cap, ip, 555); err != nil {
		t.Fatal(err)
	}
	if got := f.keys(t); !reflect.DeepEqual(got, []int64{900}) {
		t.Fatalf("after alias delete keys=%v", got)
	}
	if err = f.svc.Unfollow(ctx, f.id, f.cap, ip, 900); err != nil {
		t.Fatal(err)
	}
	if err = f.svc.Unfollow(ctx, f.id, f.cap, ip, 31337); err != nil {
		t.Fatalf("unfollow of nothing: %v", err)
	}
	if got := f.keys(t); len(got) != 0 {
		t.Fatalf("keys=%v", got)
	}
}

func TestPostgresFollowLimit(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	for i := int64(0); i < MaxFollows; i++ {
		if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.52", 5000+i); err != nil {
			t.Fatalf("follow %d: %v", i, err)
		}
	}
	if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.52", 5000+MaxFollows); !errors.Is(err, ErrConflict) {
		t.Fatalf("201st follow = %v, want conflict", err)
	}
	if live, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.52", 5000); err != nil || live != 5000 {
		t.Fatalf("repeat at the limit must still succeed: %d %v", live, err)
	}
	if got := f.keys(t); len(got) != MaxFollows {
		t.Fatalf("count=%d", len(got))
	}
}

func TestPostgresFollowAuthMatchesExistingRoutes(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	wrong := randomCapability(t)
	const unknownID = "e1234567-1234-4234-8234-123456789abc"
	if _, err := f.svc.Follow(ctx, f.id, wrong, "192.0.2.53", 100); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong capability = %v", err)
	}
	if _, err := f.svc.Follow(ctx, unknownID, f.cap, "192.0.2.53", 100); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unknown installation = %v", err)
	}
	if _, err := f.svc.Follow(ctx, f.id, "malformed", "192.0.2.53", 100); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("malformed capability = %v", err)
	}
	// Even an unknown story key must not distinguish a wrong capability.
	if _, err := f.svc.Follow(ctx, f.id, wrong, "192.0.2.53", 424242); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong capability + unknown story = %v", err)
	}
	if err := f.svc.Unfollow(ctx, f.id, wrong, "192.0.2.53", 100); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unfollow wrong capability = %v", err)
	}
	if _, err := f.svc.Follows(ctx, f.id, wrong, "192.0.2.53"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("list wrong capability = %v", err)
	}
	// Same HTTP responses as the existing DELETE route.
	call := func(method, path, capability string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Push-Capability", capability)
		req.Header.Set("X-Canonical-Client-IP", "192.0.2.54")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		return w
	}
	base := "/internal/web/v1/push/installations/" + f.id
	existing := call(http.MethodDelete, "/internal/web/v1/push/installations/"+unknownID, wrong)
	for _, w := range []*httptest.ResponseRecorder{
		call(http.MethodPut, base+"/stories/100", wrong),
		call(http.MethodDelete, base+"/stories/100", wrong),
		call(http.MethodGet, base+"/stories", wrong),
		call(http.MethodPut, "/internal/web/v1/push/installations/"+unknownID+"/stories/100", f.cap),
	} {
		if w.Code != existing.Code || w.Body.String() != existing.Body.String() {
			t.Fatalf("story auth failure %d %q differs from existing route %d %q", w.Code, w.Body.String(), existing.Code, existing.Body.String())
		}
	}
}

func TestPostgresFollowHTTPShapes(t *testing.T) {
	f := newFollowFixture(t)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/internal/web/v1/push/installations/"+f.id+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Push-Capability", f.cap)
		req.Header.Set("X-Canonical-Client-IP", "192.0.2.55")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		return w
	}
	check := func(w *httptest.ResponseRecorder, code int, body string) {
		t.Helper()
		if w.Code != code || strings.TrimSpace(w.Body.String()) != body {
			t.Fatalf("got %d %q, want %d %q", w.Code, w.Body.String(), code, body)
		}
	}
	check(call(http.MethodPut, "/stories/555", ""), 200, `{"key":100}`)
	check(call(http.MethodPut, "/stories/200000", ""), 404, `{"error":"unknown story"}`)
	check(call(http.MethodPut, "/stories/100", `{}`), 400, `{"error":"invalid_request"}`)
	check(call(http.MethodPut, "/stories/0100", ""), 400, `{"error":"invalid_request"}`)
	check(call(http.MethodPut, "/stories/-1", ""), 400, `{"error":"invalid_request"}`)
	check(call(http.MethodGet, "/stories", ""), 200, `{"keys":[100]}`)
	check(call(http.MethodDelete, "/stories/555", ""), 204, ``)
	check(call(http.MethodGet, "/stories", ""), 200, `{"keys":[]}`)
	check(call(http.MethodPost, "/stories", ""), 404, `404 page not found`)
}

func TestPostgresFollowDisabledAndDeleteRemovesFollows(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t)
	for _, k := range []int64{100, 5000} {
		if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.56", k); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.Delete(ctx, f.id, f.cap, "192.0.2.56"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM push_story_follows`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("follows after disable = %d %v", n, err)
	}
	if _, err := f.svc.Follow(ctx, f.id, f.cap, "192.0.2.56", 100); !errors.Is(err, ErrConflict) {
		t.Fatalf("follow on disabled installation = %v", err)
	}
	if got := f.keys(t); len(got) != 0 {
		t.Fatalf("keys=%v", got)
	}
}

func TestPostgresDigestFlagRoundTripKeepsVersion(t *testing.T) {
	ctx := context.Background()
	f := newFollowFixture(t) // registered without digest -> true
	digest := func() (bool, int64, string) {
		var d bool
		var v int64
		var state string
		if err := f.pool.QueryRow(ctx, `SELECT digest,subscription_version,state FROM push_installations WHERE installation_id=$1`, f.id).Scan(&d, &v, &state); err != nil {
			t.Fatal(err)
		}
		return d, v, state
	}
	if d, v, _ := digest(); !d || v != 1 {
		t.Fatalf("default digest=%v version=%d", d, v)
	}
	// Digest-only update: no new challenge, no version bump, state kept.
	if _, err := f.pool.Exec(ctx, `UPDATE push_installations SET state='active' WHERE installation_id=$1`, f.id); err != nil {
		t.Fatal(err)
	}
	off, on := false, true
	in := Registration{InstallationID: f.id, DeviceToken: hex.EncodeToString([]byte("0123456789abcdef")), Locale: "ru", Environment: "sandbox", Digest: &off}
	st, err := f.svc.Update(ctx, f.id, in, f.cap, "192.0.2.57", 1)
	if err != nil || st.SubscriptionVersion != 1 || st.State != "active" {
		t.Fatalf("digest-only update: %+v %v", st, err)
	}
	if d, v, state := digest(); d || v != 1 || state != "active" {
		t.Fatalf("digest=%v version=%d state=%s", d, v, state)
	}
	var challenges int
	if err = f.pool.QueryRow(ctx, `SELECT count(*) FROM push_challenges WHERE installation_id=$1`, f.id).Scan(&challenges); err != nil || challenges != 1 {
		t.Fatalf("challenges=%d %v", challenges, err)
	}
	// Absent keeps the current value.
	in.Digest = nil
	if _, err = f.svc.Update(ctx, f.id, in, f.cap, "192.0.2.57", 1); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := digest(); d {
		t.Fatal("absent digest changed the stored value")
	}
	in.Digest = &on
	if _, err = f.svc.Update(ctx, f.id, in, f.cap, "192.0.2.57", 1); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := digest(); !d {
		t.Fatal("digest=true not stored")
	}
	// Creation with digest=false.
	id2 := "d2234567-1234-4234-8234-123456789abc"
	in2 := Registration{InstallationID: id2, DeviceToken: hex.EncodeToString([]byte("fedcba9876543210")), Locale: "ru", Environment: "sandbox", Digest: &off}
	if _, status, err := f.svc.Register(ctx, in2, randomCapability(t), "192.0.2.58"); err != nil || status != 202 {
		t.Fatalf("register digest=false: %d %v", status, err)
	}
	var d2 bool
	if err = f.pool.QueryRow(ctx, `SELECT digest FROM push_installations WHERE installation_id=$1`, id2).Scan(&d2); err != nil || d2 {
		t.Fatalf("created digest=%v %v", d2, err)
	}
}

func TestPostgresDigestStrictJSONOverHTTP(t *testing.T) {
	f := newFollowFixture(t)
	put := func(body string) int {
		req := httptest.NewRequest(http.MethodPut, "/internal/web/v1/push/installations/"+f.id, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer t")
		req.Header.Set("X-Push-Capability", f.cap)
		req.Header.Set("X-Canonical-Client-IP", "192.0.2.59")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		return w.Code
	}
	base := `"expected_version":1,"device_token":"30313233343536373839616263646566","locale":"ru","environment":"sandbox"`
	if c := put(`{` + base + `,"digest":null}`); c != 400 {
		t.Fatalf("digest null = %d", c)
	}
	if c := put(`{` + base + `,"digest":"yes"}`); c != 400 {
		t.Fatalf("digest string = %d", c)
	}
	if c := put(`{` + base + `,"digest":true,"digest":false}`); c != 400 {
		t.Fatalf("duplicate digest = %d", c)
	}
	if c := put(`{` + base + `,"digest":false}`); c != 200 {
		t.Fatalf("digest false = %d", c)
	}
	var d bool
	if err := f.pool.QueryRow(context.Background(), `SELECT digest FROM push_installations WHERE installation_id=$1`, f.id).Scan(&d); err != nil || d {
		t.Fatalf("digest=%v %v", d, err)
	}
}

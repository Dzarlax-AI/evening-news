package apnspush

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/credentialstore"
)

type fcmWire struct {
	Message struct {
		Token        string
		Data         map[string]string
		Notification map[string]string
		Android      struct {
			Notification map[string]string
			TTL          string
		}
	}
}

func TestPostgresMixedPushQueue(t *testing.T) {
	ctx := context.Background()
	f := newStoryFixture(t)
	apple, google := f.service, f.service.FCMWorker()
	const ios = "31111111-1111-4111-8111-111111111111"
	const android = "32222222-2222-4222-8222-222222222222"
	const edition = "33333333-3333-4333-8333-333333333333"
	const shared = "synthetic:shared-123"
	cap := randomCapability(t)
	handler := Handler{Service: apple, Token: "fixture"}
	call := func(method, path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "/internal/web/v1/push/installations"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("X-Push-Capability", cap)
		req.Header.Set("X-Canonical-Client-IP", "192.0.2.7")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s status %d, want %d", method, w.Code, want)
		}
	}
	fields := `"device_token":"` + hex.EncodeToString([]byte(shared)) + `","locale":"ru","environment":"production"`
	sandbox := strings.Replace(fields, "production", "sandbox", 1)
	call("POST", "", `{"installation_id":"`+android+`","platform":"android",`+sandbox+`}`, 400)
	call("POST", "", `{"installation_id":"`+ios+`",`+fields+`}`, 202)
	call("POST", "", `{"installation_id":"`+android+`","platform":"android",`+fields+`}`, 202)
	call("PUT", "/"+android, `{"expected_version":1,"platform":"android",`+sandbox+`}`, 400)
	call("PUT", "/"+android, `{"expected_version":1,`+fields+`}`, 409)
	call("PUT", "/"+android, `{"expected_version":1,"platform":"android",`+fields+`}`, 200)
	var apns []sentPush
	a := f.sender(200, &apns)
	messages := make(chan fcmWire, 10)
	release := make(chan struct{})
	g, _ := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
		var m fcmWire
		if json.NewDecoder(r.Body).Decode(&m) != nil || m.Message.Token != shared || m.Message.Android.TTL == "" {
			t.Error("bad FCM envelope")
		}
		messages <- m
		if m.Message.Data["type"] == "digest_ready" {
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				t.Error("APNs blocked by FCM")
			}
		}
		w.WriteHeader(200)
	})
	process := func(s *Service, sender PushSender) {
		t.Helper()
		if err := s.Process(ctx, sender, 1); err != nil {
			t.Fatal(err)
		}
	}
	next := func() fcmWire {
		t.Helper()
		select {
		case m := <-messages:
			return m
		case <-time.After(2 * time.Second):
			t.Fatal("missing message")
			return fcmWire{}
		}
	}
	if google.SenderEnabled(ctx) {
		t.Fatal("FCM defaulted on")
	}
	process(google, g)
	f.exec("UPDATE push_cutover SET sender_enabled=false,fcm_enabled=true")
	process(apple, a)
	process(google, nil)
	process(google, a)
	f.exec("UPDATE push_cutover SET sender_enabled=true")
	process(apple, &Sender{})
	process(apple, g)
	var attempts int
	if f.pool.QueryRow(ctx, "SELECT sum(attempts) FROM push_challenges").Scan(&attempts) != nil || attempts != 0 {
		t.Fatal("disabled or missing provider claimed a challenge")
	}
	process(google, g)
	challenge := next().Message
	if challenge.Notification != nil || challenge.Android.Notification != nil || challenge.Data["type"] != "installation_challenge" || challenge.Data["installation_id"] != android || challenge.Data["subscription_version"] != "1" {
		t.Fatal("expected data-only proof")
	}
	call("POST", "/"+android+"/activate", `{"subscription_version":1,"nonce":"`+challenge.Data["nonce"]+`"}`, 200)
	process(apple, a)
	if len(apns) != 1 || apns[0].body["installation_id"] != ios {
		t.Fatal("legacy APNs routing failed")
	}
	call("POST", "/"+ios+"/activate", `{"subscription_version":1,"nonce":"`+apns[0].body["nonce"].(string)+`"}`, 200)
	insertPushFixtureEdition(t, f.pool, edition, "ru")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,clock_timestamp() FROM editorial_digest_editions WHERE id=$1`, edition)
	for _, s := range []*Service{apple, google} {
		if err := s.fanoutBatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.exec("UPDATE push_cutover SET sender_enabled=false,fcm_enabled=false")
	process(apple, a)
	process(google, g)
	f.exec("UPDATE push_cutover SET sender_enabled=true,fcm_enabled=true")
	process(apple, nil)
	process(google, &FCMSender{})
	if f.pool.QueryRow(ctx, "SELECT sum(attempts) FROM push_deliveries").Scan(&attempts) != nil || attempts != 0 {
		t.Fatal("disabled or missing provider claimed a digest")
	}
	done := make(chan error, 1)
	go func() { done <- google.Process(ctx, g, 1) }()
	digest := next().Message
	process(apple, a)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(apns) != 2 || apns[1].body["edition_id"] != edition || digest.Data["edition_id"] != edition || digest.Data["locale"] != "ru" || digest.Notification["title"] == "" || digest.Android.Notification["channel_id"] != "digests" || digest.Android.Notification["tag"] == "" {
		t.Fatal("mixed digest routing or token deduplication failed")
	}
	root := f.article("r1", 0, "Root")
	for _, id := range []string{ios, android} {
		f.follow(id, root, "r1", 1)
	}
	f.article("r1", root, "Update")
	for _, s := range []*Service{apple, google} {
		if err := s.scanStories(ctx); err != nil {
			t.Fatal(err)
		}
	}
	process(google, g)
	process(apple, a)
	story := next().Message
	key := strconv.FormatInt(root, 10)
	if len(apns) != 3 || story.Data["key"] != key || story.Data["locale"] != "ru" || story.Notification["body"] != "Update" || story.Android.Notification["channel_id"] != "stories" || story.Android.Notification["tag"] != "story-"+key+"-ru" {
		t.Fatal("mixed story routing or cooldown failed")
	}
}

func TestPostgresFCMReceipts(t *testing.T) {
	f := newStoryFixture(t)
	ctx := context.Background()
	worker := f.service.FCMWorker()
	f.exec("UPDATE push_cutover SET fcm_enabled=true,sender_enabled=false")
	const edition = "33333333-3333-4333-8333-333333333333"
	insertPushFixtureEdition(t, f.pool, edition, "ru")
	platform := "android"
	var calls atomic.Int32
	type response struct {
		status             int
		body, after, state string
		invalid            bool
	}
	replies := make(chan response, 1)
	sender, _ := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var reply response
		select {
		case reply = <-replies:
		default:
			t.Error("unexpected replay")
			w.WriteHeader(500)
			return
		}
		if reply.status == 0 {
			var m fcmWire
			_ = json.NewDecoder(r.Body).Decode(&m)
			<-r.Context().Done()
			return
		}
		w.Header().Set("Retry-After", reply.after)
		w.WriteHeader(reply.status)
		fmt.Fprint(w, reply.body)
	})
	now := time.Now()
	sender.now = func() time.Time { return now }
	cases := []response{
		{400, badPayload, "", "rejected", false}, {400, badToken, "", "rejected", true}, {404, unregistered, "", "rejected", true},
		{404, "{}", "", "rejected", false}, {429, "", "3601", "retry_wait", false}, {503, "", "60", "retry_wait", false},
		{500, "", "60", "retry_wait", false}, {502, "", "45", "unknown", false}, {504, "", "45", "unknown", false},
		{403, senderMismatch, "", "rejected", false},
		{401, "", "", "retry_wait", false}, {403, "", "", "retry_wait", false}, {0, "", "", "unknown", false},
	}
	for i, tc := range cases {
		id, _ := newUUID()
		in := Registration{InstallationID: id, DeviceToken: hex.EncodeToString([]byte(fmt.Sprintf("fixture-%d", i))), Locale: "ru", Environment: "production", Platform: &platform}
		if _, _, err := f.service.Register(ctx, in, randomCapability(t), "192.0.2.7"); err != nil {
			t.Fatal(err)
		}
		f.exec("UPDATE push_installations SET state='active',activated_at=now() WHERE installation_id=$1", id)
		f.exec(`INSERT INTO push_deliveries(installation_id,provider,subscription_version,edition_id,edition_date,locale,token_hash,environment,kind,state,apns_id)
 SELECT installation_id,provider,1,$2,CURRENT_DATE,locale,token_hash,environment,'digest','pending',gen_random_uuid() FROM push_installations WHERE installation_id=$1`, id, edition)
		replies <- tc
		if tc.status == 0 {
			sender.client.Timeout = 150 * time.Millisecond
		}
		if err := worker.Process(ctx, sender, 1); err != nil {
			t.Fatal(err)
		}
		var state, installation string
		var delay float64
		var status int
		err := f.pool.QueryRow(ctx, `SELECT d.state,i.state,d.status_code,extract(epoch FROM d.next_attempt_at-d.updated_at)::float8 FROM push_deliveries d JOIN push_installations i USING(installation_id) WHERE d.installation_id=$1`, id).Scan(&state, &installation, &status, &delay)
		if err != nil || state != tc.state || status != tc.status || (installation == "invalid") != tc.invalid || (tc.body == senderMismatch && (installation != "active" || !sender.configuredFor("fcm"))) || (tc.status == 429 && delay < 3600) || (tc.status == 503 && delay < 59) {
			t.Fatalf("case %d: state %s installation %s delay %.2f", i, state, installation, delay)
		}
		now = now.Add(2 * time.Minute)
	}
	if err := worker.Process(ctx, sender, 1); err != nil || int(calls.Load()) != len(cases) {
		t.Fatal("ambiguous send replayed")
	}
}

func TestPostgresFCMCredential(t *testing.T) {
	f := newStoryFixture(t)
	ctx := context.Background()
	svc := f.service
	f.exec("INSERT INTO installation_state(id,installation_id) VALUES(1,$1)", svc.InstallationID)
	store := credentialstore.Store{Pool: f.pool, Key: svc.Key, KeyID: svc.KeyID, InstallationID: svc.InstallationID}
	raw := fixtureFCMCredential(t)
	for _, bad := range [][]byte{[]byte("{}"), bytes.Replace(raw, []byte("fixture-project"), []byte("../path"), -1), append([]byte(`{"token_uri":"https://fixture.invalid",`), raw[1:]...)} {
		if _, err := store.Put(ctx, "fcm", 0, bad); err != credentialstore.ErrInvalid {
			t.Fatal("accepted malformed credential")
		}
	}
	meta, err := store.Put(ctx, "fcm", 0, raw)
	if err != nil || !meta.Configured {
		t.Fatal("credential write failed")
	}
	got, _, err := store.Resolve(ctx, "fcm")
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatal("credential round trip failed")
	}
}

func TestPostgresFCMChallengeBackoffAndLateProof(t *testing.T) {
	ctx := context.Background()
	f := newStoryFixture(t)
	worker := f.service.FCMWorker()
	f.exec("UPDATE push_cutover SET fcm_enabled=true,sender_enabled=false")
	platform := "android"
	cap := randomCapability(t)
	id, _ := newUUID()
	in := Registration{InstallationID: id, Platform: &platform, DeviceToken: hex.EncodeToString([]byte("synthetic")), Environment: "production", Locale: "ru"}
	register := func() {
		t.Helper()
		if _, _, err := f.service.Register(ctx, in, cap, "192.0.2.1"); err != nil {
			t.Fatal(err)
		}
	}
	register()
	nonce := make(chan string, 1)
	var calls atomic.Int32
	sender, _ := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
		var m fcmWire
		if json.NewDecoder(r.Body).Decode(&m) != nil {
			t.Error("invalid proof")
			return
		}
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "360")
			w.WriteHeader(429)
		case 2:
			nonce <- m.Message.Data["nonce"]
			<-r.Context().Done()
		default:
			t.Error("unrequested replay")
		}
	})
	process := func() {
		t.Helper()
		if err := worker.Process(ctx, sender, 1); err != nil {
			t.Fatal(err)
		}
	}
	process()
	register()
	process()
	var delayed bool
	if f.pool.QueryRow(ctx, `SELECT state='retry_wait' AND next_attempt_at>now()+interval '350 seconds' FROM push_challenges`).Scan(&delayed) != nil || !delayed || calls.Load() != 1 {
		t.Fatal("challenge retry ignored Retry-After")
	}
	f.exec("UPDATE push_challenges SET next_attempt_at=now()")
	sender.client.Timeout = 150 * time.Millisecond
	process()
	register()
	process()
	var state string
	if f.pool.QueryRow(ctx, "SELECT state FROM push_challenges").Scan(&state) != nil || state != "unknown" || calls.Load() != 2 {
		t.Fatal("unknown challenge replayed")
	}
	select {
	case n := <-nonce:
		active, err := f.service.Activate(ctx, id, cap, "192.0.2.1", n, 1)
		if err != nil || active.State != "active" {
			t.Fatal("lost acknowledgement prevented activation")
		}
	default:
		t.Fatal("proof was not sent")
	}
}

func TestPostgresFCMAcceptedProofSurvivesResendFailure(t *testing.T) {
	ctx := context.Background()
	f := newStoryFixture(t)
	worker := f.service.FCMWorker()
	f.exec("UPDATE push_cutover SET fcm_enabled=true")
	platform := "android"
	for _, tc := range []struct {
		name        string
		status      int
		after, body string
	}{
		{"retry past expiry", 429, "3601", ""},
		{"terminal rejection", 400, "", badPayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, _ := newUUID()
			cap := randomCapability(t)
			in := Registration{InstallationID: id, Platform: &platform, DeviceToken: hex.EncodeToString([]byte(id)), Environment: "production", Locale: "ru"}
			nonce := make(chan string, 1)
			var calls atomic.Int32
			sender, _ := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
				switch calls.Add(1) {
				case 1:
					var m fcmWire
					if json.NewDecoder(r.Body).Decode(&m) != nil {
						t.Error("invalid proof")
					}
					nonce <- m.Message.Data["nonce"]
					w.WriteHeader(200)
				case 2:
					w.Header().Set("Retry-After", tc.after)
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
				default:
					t.Error("unexpected proof replay")
				}
			})
			for _, want := range []string{"accepted", "unknown", "unknown"} {
				if _, _, err := f.service.Register(ctx, in, cap, "192.0.2.1"); err != nil {
					t.Fatal(err)
				}
				if err := worker.Process(ctx, sender, 1); err != nil {
					t.Fatal(err)
				}
				var state string
				if err := f.pool.QueryRow(ctx, "SELECT state FROM push_challenges WHERE installation_id=$1", id).Scan(&state); err != nil || state != want {
					t.Fatalf("challenge state %q, want %q", state, want)
				}
			}
			if calls.Load() != 2 {
				t.Fatal("expected one send and one resend")
			}
			active, err := f.service.Activate(ctx, id, cap, "192.0.2.1", <-nonce, 1)
			if err != nil || active.State != "active" {
				t.Fatal("resend failure revoked the original proof")
			}
		})
	}
}

func TestPostgresFCMGatewayAndMismatchChallenges(t *testing.T) {
	ctx := context.Background()
	f := newStoryFixture(t)
	worker := f.service.FCMWorker()
	f.exec("UPDATE push_cutover SET fcm_enabled=true")
	platform := "android"
	var calls atomic.Int32
	sender, exchanges := fakeFCM(t, func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(502)
		case 2:
			w.WriteHeader(504)
		case 3:
			w.WriteHeader(403)
			fmt.Fprint(w, senderMismatch)
		case 4:
			w.WriteHeader(200)
		default:
			t.Error("unexpected challenge replay")
		}
	})
	for i, want := range []string{"unknown", "unknown", "expired", "accepted"} {
		id, _ := newUUID()
		in := Registration{InstallationID: id, Platform: &platform, DeviceToken: hex.EncodeToString([]byte(fmt.Sprintf("device-%d", i))), Environment: "production", Locale: "ru"}
		cap := randomCapability(t)
		if _, _, err := f.service.Register(ctx, in, cap, "192.0.2.7"); err != nil {
			t.Fatal(err)
		}
		if err := worker.Process(ctx, sender, 1); err != nil {
			t.Fatal(err)
		}
		if want == "unknown" {
			if _, _, err := f.service.Register(ctx, in, cap, "192.0.2.7"); err != nil {
				t.Fatal(err)
			}
		}
		var state, installation string
		if err := f.pool.QueryRow(ctx, `SELECT c.state,i.state FROM push_challenges c JOIN push_installations i USING(installation_id) WHERE c.installation_id=$1`, id).Scan(&state, &installation); err != nil || state != want || installation != "pending" || !sender.configuredFor("fcm") {
			t.Fatalf("challenge %d: %s, installation %s", i, state, installation)
		}
	}
	if err := worker.Process(ctx, sender, 4); err != nil || calls.Load() != 4 || exchanges.Load() != 1 {
		t.Fatal("replayed challenge or evicted authorization")
	}
}

func TestPostgresAPNsFanoutAndStoryScanWithoutCredential(t *testing.T) {
	f := newStoryFixture(t)
	ctx := context.Background()
	f.exec("UPDATE push_cutover SET fcm_enabled=true")
	const edition = "33333333-3333-4333-8333-333333333333"
	insertPushFixtureEdition(t, f.pool, edition, "ru")
	ios, _ := f.installation(1, "ru", true)
	android, _ := f.installation(2, "ru", true)
	f.exec("UPDATE push_installations SET provider='fcm',environment='production' WHERE installation_id=$1", android)
	root := f.article("r1", 0, "Root")
	for _, id := range []string{ios, android} {
		f.follow(id, root, "r1", 1)
	}
	f.article("r1", root, "Update")
	f.exec(`INSERT INTO push_readiness_events(edition_id,edition_date,locale,ready_at) SELECT id,edition_date,locale,clock_timestamp() FROM editorial_digest_editions WHERE id=$1`, edition)
	for _, worker := range []*Service{f.service, f.service.FCMWorker()} {
		if err := worker.Process(ctx, nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	var digests, stories, total int
	err := f.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind='digest'),count(*) FILTER (WHERE kind='story'),count(*) FROM push_deliveries WHERE provider='apns' AND state='pending' AND attempts=0`).Scan(&digests, &stories, &total)
	if err != nil || digests != 1 || stories != 1 || total != 2 || f.deliveries(android) != 0 {
		t.Fatal("only APNs should enqueue both kinds without credentials")
	}
	var progress bool
	if f.pool.QueryRow(ctx, "SELECT fanout_completed_at IS NOT NULL AND fcm_fanout_completed_at IS NULL FROM push_readiness_events").Scan(&progress) != nil || !progress {
		t.Fatal("incorrect cursor progress without credentials")
	}
}

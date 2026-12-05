package topicshadow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/migration"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type semanticFixtureIndex struct{ prior []IndexedArticle }

func (s *semanticFixtureIndex) Index(_ context.Context, a IndexedArticle) (bool, error) {
	s.prior = append(s.prior, a)
	return true, nil
}

func (s *semanticFixtureIndex) Neighbors(_ context.Context, a IndexedArticle, limit int) ([]SemanticNeighbor, error) {
	var out []SemanticNeighbor
	for _, p := range s.prior {
		if !p.FetchedAt.Before(a.FetchedAt) || len(out) == limit {
			continue
		}
		out = append(out, SemanticNeighbor{ArticleID: p.ArticleID, Claim: p.Claim, VersionID: p.PointID(), FetchedAt: p.FetchedAt, AvailableAt: p.AvailableAt, Score: 1})
	}
	return out, nil
}

type semanticFixtureJev struct{}

func (semanticFixtureJev) Decide(_ context.Context, input string, questions []ChoiceQuestion) (DecisionsResult, error) {
	result := DecisionsResult{Model: "fixture"}
	for _, q := range questions {
		value := q.Choices[0].Value
		switch q.Name {
		case "decision":
			value = MatchOutcomeNewCandidate
			for _, c := range q.Choices {
				if strings.HasPrefix(c.Value, topicChoicePrefix) {
					value = c.Value
					break
				}
			}
		case "relation":
			value = NoveltyOutcomeMaterialUpdate
			if strings.Contains(input, "second report") {
				value = NoveltyOutcomeRepeat
			}
		case "official_change":
			value = "yes"
		}
		var probabilities []ChoiceProbability
		for _, c := range q.Choices {
			p := 0.0
			if c.Value == value {
				p = 1
			}
			probabilities = append(probabilities, ChoiceProbability{Value: c.Value, Probability: p})
		}
		result.Answers = append(result.Answers, ChoiceAnswer{Name: q.Name, Choice: value, Probabilities: probabilities})
	}
	return result, nil
}

func TestSemanticRunnerProtectsLifecycle(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !isLoopbackReplayDatabase(cfg.ConnConfig) {
		t.Fatal("requires loopback test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	admin, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "semantic_shadow_test_" + hex.EncodeToString(nonce[:])
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.WithoutCancel(ctx), "DROP SCHEMA "+quoted+" CASCADE")
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err = migration.Run(ctx, pool, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO background_jobs(id,kind,payload,idempotency_key,state)
		VALUES ('20000000-0000-4000-8000-000000000001','news_processing','{}','semantic-shadow-fixture','succeeded');
		INSERT INTO article_processing_runs(id,job_id,attempt_generation,envelope_sha256,owner_id,
			worker_generation,backend_pid,executor_instance_id,deadline_at)
		VALUES ('20000000-0000-4000-8000-000000000002','20000000-0000-4000-8000-000000000001',
			1,repeat('a',64),'20000000-0000-4000-8000-000000000003',1,1,
			'20000000-0000-4000-8000-000000000004',timezone('UTC',now()))`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	items := []struct {
		id                    int
		claim, title, summary string
		available             time.Time
	}{
		{1, "20000000-0000-4000-8000-000000000011", "ALTA loses banking license", "The central bank revoked the banking license of ALTA Banka.", base},
		{2, "20000000-0000-4000-8000-000000000012", "ALTA Banka license revoked", "A second report confirms the banking license of ALTA Banka was revoked.", base.Add(time.Hour)},
		{3, "20000000-0000-4000-8000-000000000013", "Rumor about ALTA Banka", "Rumor says OTP Bank could take over ALTA Banka.", base.Add(2 * time.Hour)},
		{4, "20000000-0000-4000-8000-000000000014", "ALTA deposit payouts begin", "The deposit insurer began paying insured ALTA Banka depositors.", base.Add(8 * 24 * time.Hour)},
	}
	for _, i := range items {
		if _, err = pool.Exec(ctx, `INSERT INTO articles(id,title,summary,url,summary_processed,processing_state,is_advertisement,
		completed_processing_claim,fetched_at,published_at)
		VALUES ($1,$2,$3,'https://fixture.invalid/news/'||($1::integer)::text,true,'completed',false,$4,timezone('UTC',$5::timestamptz),timezone('UTC',$5::timestamptz))`,
			i.id, i.title, i.summary, i.claim, i.available); err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, `INSERT INTO article_processing_items(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,updated_at)
		VALUES ('20000000-0000-4000-8000-000000000002',$1,1,repeat('a',64),$2,'completed',$3)`, i.id, i.claim, i.available); err != nil {
			t.Fatal(err)
		}
	}
	r := Runner{Pool: pool, Version: "replay-semantic-pilot", Owner: "20000000-0000-4000-8000-000000000005", Client: semanticFixtureJev{},
		DailyRequestLimit: 20, Semantic: &semanticFixtureIndex{}, WarmupFrom: base.Add(-time.Microsecond)}
	if _, err = r.Replay(ctx, []time.Time{base.Add(3 * time.Hour), base.Add(7 * 24 * time.Hour), base.Add(9 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var events []string
	if err = pool.QueryRow(ctx, `SELECT array_agg(kind ORDER BY available_at,topic_revision) FROM topic_shadow_events WHERE policy_version=$1`, r.Version).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(events, ","); got != "opened,quieted,returned" {
		t.Fatalf("unexpected timeline %s", got)
	}
	var duplicate, rumor string
	if err = pool.QueryRow(ctx, `SELECT (SELECT decision->>'novelty' FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=2),
		(SELECT state FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=3)`, r.Version).Scan(&duplicate, &rumor); err != nil {
		t.Fatal(err)
	}
	if duplicate != "repeat" || rumor != "review" {
		t.Fatalf("unexpected duplicate and rumor: %s / %s", duplicate, rumor)
	}
	t.Run("archive batches resume at the saved cursor", func(t *testing.T) {
		checkpoint := IndexCheckpoint{Pool: pool, Policy: "archive-fixture", Collection: "news_topic_shadow_archive_fixture",
			Owner: "20000000-0000-4000-8000-000000000006", EmbeddingLimit: 2}
		points := make(map[string]semanticPoint)
		calls := 0
		client := &http.Client{Transport: semanticRoundTrip(func(req *http.Request) (*http.Response, error) {
			var response any
			switch {
			case req.Method == http.MethodGet:
				response = map[string]any{"result": map[string]any{"config": map[string]any{"params": map[string]any{
					"vectors": map[string]any{"size": semanticDimensions, "distance": "Cosine"},
				}}}}
			case req.Method == http.MethodPut:
				var body struct{ Points []semanticPoint }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				for i, point := range body.Points {
					if point.Vector[0] != float64(i+1) {
						t.Fatalf("embedding mapped to the wrong article at position %d", i)
					}
					points[point.ID] = point
				}
				response = map[string]any{"result": true}
			case req.URL.Path == "/v1/embeddings":
				calls++
				var body struct{ Input []string }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || len(body.Input) != 2 {
					t.Fatalf("expected two articles in one embedding request: %v", err)
				}
				var entries []map[string]any
				for i := len(body.Input) - 1; i >= 0; i-- {
					vector := make([]float64, semanticDimensions)
					vector[0] = float64(i + 1)
					entries = append(entries, map[string]any{"index": i, "embedding": vector})
				}
				response = map[string]any{"data": entries}
			default:
				var body struct{ IDs []string }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				matched := make([]semanticPoint, 0)
				for _, id := range body.IDs {
					if point, ok := points[id]; ok {
						point.Vector = nil
						matched = append(matched, point)
					}
				}
				response = map[string]any{"result": matched}
			}
			data, err := json.Marshal(response)
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
		})}
		index, err := NewSemanticIndex(SemanticIndexConfig{
			QdrantURL: "http://qdrant:6333", OpenAIURL: "https://api.openai.com/v1", Collection: checkpoint.Collection,
			OpenAIKey: "fixture", HTTPClient: client, ReserveEmbedding: func(ctx context.Context, count int) error {
				return checkpoint.ReserveEmbedding(ctx, count)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		check := func(want int) {
			t.Helper()
			var scanned, attempted int
			if err := pool.QueryRow(ctx, `SELECT scanned_articles,embedding_requests
				FROM topic_shadow_semantic_index WHERE policy_version=$1`, checkpoint.Policy).Scan(&scanned, &attempted); err != nil {
				t.Fatal(err)
			}
			if scanned != want || attempted != want || len(points) != want || calls != want/2 {
				t.Fatalf("scanned=%d, budget=%d, points=%d, requests=%d; expected %d articles", scanned, attempted, len(points), calls, want)
			}
		}
		if progress, err := checkpoint.Advance(ctx, index, 250); !errors.Is(err, ErrEmbeddingBudget) || progress.Complete {
			t.Fatalf("expected first batch to use the daily budget: %+v / %v", progress, err)
		}
		check(2)
		checkpoint.EmbeddingLimit = 4
		if progress, err := checkpoint.Advance(ctx, index, 250); err != nil || !progress.Complete {
			t.Fatalf("expected to resume after the first batch: %+v / %v", progress, err)
		}
		check(4)
	})

	t.Run("candidate lifecycle, anchors, blank title, and refreshed truncation", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `INSERT INTO sources(id,name,source_type,url)
			VALUES (10,'Outlet A','rss','https://a.invalid/rss'),(11,'Outlet B','rss','https://b.invalid/rss')
			ON CONFLICT (id) DO NOTHING`); err != nil {
			t.Fatal(err)
		}
		addItem := func(id, source int, claim, title, summary string, at time.Time) {
			t.Helper()
			if _, err := pool.Exec(ctx, `INSERT INTO articles(id,source_id,title,summary,url,summary_processed,processing_state,is_advertisement,
				completed_processing_claim,fetched_at,published_at)
				VALUES ($1,$2,$3,$4,'https://fixture.invalid/semantic/'||($1::integer)::text,true,'completed',false,$5,timezone('UTC',$6::timestamptz),timezone('UTC',$6::timestamptz))`,
				id, source, title, summary, claim, at); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO article_processing_items(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,updated_at)
				VALUES ('20000000-0000-4000-8000-000000000002',$1,1,repeat('a',64),$2,'completed',$3)`, id, claim, at); err != nil {
				t.Fatal(err)
			}
		}

		var observedInputs []string
		script := &jevScripted{fn: func(input string, qs []ChoiceQuestion) DecisionsResult {
			observedInputs = append(observedInputs, input)
			decision := MatchOutcomeNewCandidate
			relation := NoveltyOutcomeMaterialUpdate
			official := "no"
			for _, q := range qs {
				if q.Name != "decision" {
					continue
				}
				for _, c := range q.Choices {
					if strings.HasPrefix(c.Value, topicChoicePrefix) {
						if (strings.Contains(input, "Article ID: 102\n") || strings.Contains(input, "Article ID: 103\n") || strings.Contains(input, "Article ID: 104\n")) && strings.Contains(c.Description, "Metro line") {
							decision = c.Value
						}
						if (strings.Contains(input, "Article ID: 106\n") || strings.Contains(input, "Article ID: 107\n")) && strings.Contains(c.Description, "Serbia elections") {
							decision = c.Value
						}
						if strings.Contains(input, "Article ID: 109\n") && strings.Contains(c.Description, "Loose anchor") {
							decision = c.Value
						}
					}
				}
			}
			switch {
			case strings.Contains(input, "Article ID: 105\n"), strings.Contains(input, "Article ID: 106\n"):
				relation = NoveltyOutcomeContext
			case strings.Contains(input, "Article ID: 107\n"):
				relation = NoveltyOutcomeMaterialUpdate
				official = "yes"
			case strings.Contains(input, "Article ID: 108\n"):
				relation = NoveltyOutcomeReview
			case strings.Contains(input, "Article ID: 109\n"):
				relation = NoveltyOutcomeReview
			case strings.Contains(input, "Article ID: 103\n"):
				relation = NoveltyOutcomeRepeat
			}
			var answers []ChoiceAnswer
			for _, q := range qs {
				choice := q.Choices[0].Value
				switch q.Name {
				case "decision":
					choice = decision
				case "relation":
					choice = relation
				case "official_change":
					choice = official
				}
				probs := map[string]float64{}
				for _, c := range q.Choices {
					if c.Value == choice {
						probs[c.Value] = 1
					} else {
						probs[c.Value] = 0
					}
				}
				answers = append(answers, jevAnswer(q.Name, choice, probs))
			}
			return DecisionsResult{Model: JevModel, Answers: answers}
		}}

		t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
		// 1) Two independent sources open a non-concrete candidate; same source and repeat do not.
		addItem(101, 10, "30000000-0000-4000-8000-000000000101", "Metro line station contract", "Metro line phase two contractor selected by tender commission.", t0)
		addItem(102, 10, "30000000-0000-4000-8000-000000000102", "Metro line budget detail", "Metro line phase two budget detail disclosed by the same outlet.", t0.Add(time.Minute))
		addItem(103, 11, "30000000-0000-4000-8000-000000000103", "Metro line repeat copy", "Metro line phase two contractor selected by tender commission.", t0.Add(2*time.Minute))
		addItem(104, 11, "30000000-0000-4000-8000-000000000104", "Metro line depot land", "Metro line depot land transfer recorded by a second outlet.", t0.Add(3*time.Minute))

		// 2) Context-only candidate (election deadline) stays MaterialCount=0; signing opens once.
		addItem(105, 10, "30000000-0000-4000-8000-000000000105", "Serbia elections deadline", "Serbia elections deadline under the constitution falls in May.", t0.Add(4*time.Minute))
		addItem(106, 11, "30000000-0000-4000-8000-000000000106", "Serbia elections forecast", "Serbia elections party leaders discussed a May date.", t0.Add(5*time.Minute))
		addItem(107, 11, "30000000-0000-4000-8000-000000000107", "Serbia elections signed", "Serbia elections decree was formally signed for May 15.", t0.Add(6*time.Minute))

		// 3) Doubtful standalone (new_candidate + review) must NOT create a candidate topic.
		addItem(108, 10, "30000000-0000-4000-8000-000000000108", "Doubtful standalone item", "Doubtful standalone claim with insufficient details.", t0.Add(7*time.Minute))

		// 4) Unassigned pre-warmup anchor matched by a review article must NOT create a topic card.
		addItem(100, 10, "30000000-0000-4000-8000-000000000100", "Loose anchor baseline", "Loose anchor earlier report before warmup.", t0.Add(-2*time.Hour))
		addItem(109, 11, "30000000-0000-4000-8000-000000000109", "Loose anchor review follow-up", "Loose anchor review report remains ambiguous.", t0.Add(8*time.Minute))

		// 5) Blank title (including already-enqueued) routes to review without blocking next valid article.
		longTail := strings.Repeat("Background context sentence. ", 30) + "CRITICAL_FACT_PAST_700_CHARS confirmed."
		addItem(110, 10, "30000000-0000-4000-8000-000000000110", "   ", "Summary present while title is blank.", t0.Add(9*time.Minute))
		addItem(111, 10, "30000000-0000-4000-8000-000000000111", "Long summary after blank title", longTail, t0.Add(10*time.Minute))

		idx := &semanticFixtureIndex{prior: []IndexedArticle{{
			ArticleID: 100, Claim: "30000000-0000-4000-8000-000000000100",
			Title: "Loose anchor baseline", Summary: "Loose anchor earlier report before warmup.",
			FetchedAt: t0.Add(-2 * time.Hour), AvailableAt: t0.Add(-2 * time.Hour),
		}}}
		budget := NewReplayBudget(30, 30)
		sr := Runner{
			Pool: pool, Version: "replay-semantic-edge", Owner: "20000000-0000-4000-8000-000000000007",
			Client: budget.WrapDecisions(script), DailyRequestLimit: 50,
			Semantic: budget.WrapSemantic(idx), WarmupFrom: t0.Add(-time.Minute),
		}
		// Pre-insert an already-enqueued truncated row for 111 to prove evaluateSemantic refreshes it.
		if _, err := pool.Exec(ctx, `INSERT INTO topic_shadow_checkpoints(policy_version,started_at,scan_after) VALUES ($1,$2,$3)`,
			sr.Version, t0.Add(11*time.Minute), t0.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		truncatedInput, _ := json.Marshal(ArticleInput{ArticleID: 111, Title: "Long summary after blank title", Summary: longTail[:650]})
		if _, err := pool.Exec(ctx, `INSERT INTO topic_shadow_decisions(policy_version,article_id,claim_token,ready_at,input)
			VALUES ($1,111,'30000000-0000-4000-8000-000000000111',$2,$3)`, sr.Version, t0.Add(10*time.Minute), truncatedInput); err != nil {
			t.Fatal(err)
		}

		// Step through Metro line articles to assert exact opening point.
		for _, step := range []struct {
			at         time.Time
			wantOpened bool
		}{
			{t0.Add(time.Minute), false},
			{t0.Add(2 * time.Minute), false},
			{t0.Add(3 * time.Minute), true},
		} {
			if _, err := sr.RunPass(ctx, step.at, 50); err != nil {
				t.Fatalf("metro pass at %v: %v", step.at, err)
			}
			var opened bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM topic_shadow_events
				WHERE policy_version=$1 AND topic_id='30000000-0000-4000-8000-000000000101' AND kind='opened')`, sr.Version).Scan(&opened); err != nil {
				t.Fatal(err)
			}
			if opened != step.wantOpened {
				t.Fatalf("metro opened at %v = %v, want %v", step.at, opened, step.wantOpened)
			}
		}

		// Process the remaining items (105..111) in one pass.
		pass, err := sr.RunPass(ctx, t0.Add(11*time.Minute), 50)
		if err != nil || pass.Deferred || pass.Processed != 7 {
			t.Fatalf("remaining items pass: %+v err=%v", pass, err)
		}

		var electionsOpened int
		var doubtfulTopic, anchorTopic, blankState, blankReason string
		var afterBlankState string
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM topic_shadow_events WHERE policy_version=$1 AND topic_id='30000000-0000-4000-8000-000000000105' AND kind='opened'),
			coalesce((SELECT topic_id::text FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=108), ''),
			coalesce((SELECT topic_id::text FROM topic_shadow_topics WHERE policy_version=$1 AND topic_id='30000000-0000-4000-8000-000000000100'), ''),
			(SELECT state FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=110),
			coalesce((SELECT decision->>'review_reason' FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=110), ''),
			(SELECT state FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=111)`,
			sr.Version).Scan(&electionsOpened, &doubtfulTopic, &anchorTopic, &blankState, &blankReason, &afterBlankState); err != nil {
			t.Fatal(err)
		}
		if electionsOpened != 1 {
			t.Fatalf("elections opened count = %d, want 1", electionsOpened)
		}
		if doubtfulTopic != "" || anchorTopic != "" {
			t.Fatalf("review decisions must not create candidate cards: doubtful=%q anchor=%q", doubtfulTopic, anchorTopic)
		}
		var provisionalVersion, provisionalState string
		var provisionalArticle int64
		var attached, hasFact, hasEvent, anchorSeeded bool
		if err := pool.QueryRow(ctx, `SELECT state, topic_id IS NOT NULL,
			(decision#>>'{provisional_link,article_id}')::bigint, decision#>>'{provisional_link,version_id}',
			decision ? 'fact' OR decision ? 'material_applied',
			EXISTS (SELECT 1 FROM topic_shadow_events WHERE policy_version=$1 AND article_id=109),
			EXISTS (SELECT 1 FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=100)
			FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=109`, sr.Version).Scan(
			&provisionalState, &attached, &provisionalArticle, &provisionalVersion, &hasFact, &hasEvent, &anchorSeeded); err != nil {
			t.Fatal(err)
		}
		if provisionalState != "review" || provisionalArticle != 100 || provisionalVersion != idx.prior[0].PointID() ||
			attached || hasFact || hasEvent || anchorSeeded {
			t.Fatalf("expected only a versioned provisional link: state=%q article=%d version=%q attached=%t fact=%t event=%t seed=%t",
				provisionalState, provisionalArticle, provisionalVersion, attached, hasFact, hasEvent, anchorSeeded)
		}
		var linkCount int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM topic_shadow_decisions
			WHERE policy_version=$1 AND decision ? 'provisional_link'`, sr.Version).Scan(&linkCount); err != nil || linkCount != 1 {
			t.Fatalf("expected one provisional link; got %d, err=%v", linkCount, err)
		}
		if blankState != "review" || blankReason != "invalid_article" || afterBlankState != "accepted" {
			t.Fatalf("blank title queue handling failed: blank=%s(%s) next=%s", blankState, blankReason, afterBlankState)
		}
		sawTail := false
		for _, in := range observedInputs {
			if strings.Contains(in, "CRITICAL_FACT_PAST_700_CHARS") {
				sawTail = true
			}
		}
		if !sawTail {
			t.Fatal("already-enqueued truncated record was not refreshed past 650 chars")
		}

		// Legacy candidate_seed compatibility: confirmed material_update seed with old
		// material_applied=false is recovered by compareMaterial/facts, whereas context seed is not.
		legacyMatTopic := "30000000-0000-4000-8000-000000000201"
		legacyCtxTopic := "30000000-0000-4000-8000-000000000202"
		src10, src11 := int64(10), int64(11)
		for _, spec := range []struct {
			topicID, novelty string
			articleID        int
		}{
			{legacyMatTopic, NoveltyOutcomeMaterialUpdate, 201},
			{legacyCtxTopic, NoveltyOutcomeContext, 202},
		} {
			cardJSON, _ := json.Marshal(TopicCard{ID: spec.topicID, Title: "Legacy seed"})
			inputJSON, _ := json.Marshal(ArticleInput{ArticleID: int64(spec.articleID), SourceID: &src10, Title: "Legacy seed"})
			decJSON, _ := json.Marshal(map[string]any{"candidate_seed": true, "novelty": spec.novelty, "fact": "Legacy fact text.", "material_applied": false})
			if _, err := pool.Exec(ctx, `INSERT INTO topic_shadow_topics(policy_version,topic_id,revision,state,card,first_source_at,first_available_at,material_count)
				VALUES ($1,$2,1,'candidate',$3,$4,$4,0)`,
				sr.Version, spec.topicID, cardJSON, t0); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO topic_shadow_decisions(policy_version,article_id,claim_token,ready_at,input,state,topic_id,decided_at,decision)
				VALUES ($1,$2,$3,$4,$5,'accepted',$3,$4,$6)`,
				sr.Version, spec.articleID, spec.topicID, t0, inputJSON, decJSON); err != nil {
				t.Fatal(err)
			}
		}
		probeItem := queuedArticle{ArticleInput: ArticleInput{ArticleID: 203, SourceID: &src11}, Claim: "30000000-0000-4000-8000-000000000203", ReadyAt: t0.Add(time.Hour)}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		repMat, distMat, err := sr.compareMaterial(ctx, tx, legacyMatTopic, probeItem, "New independent fact.")
		if err != nil || repMat || !distMat {
			t.Fatalf("legacy confirmed material_update seed should supply distinct source: rep=%v dist=%v err=%v", repMat, distMat, err)
		}
		repCtx, distCtx, err := sr.compareMaterial(ctx, tx, legacyCtxTopic, probeItem, "New independent fact.")
		if err != nil || repCtx || distCtx {
			t.Fatalf("legacy context-only seed must NOT count as material source: rep=%v dist=%v err=%v", repCtx, distCtx, err)
		}
		_ = tx.Rollback(ctx)
	})

	t.Run("replay three control stories with strict cutoffs and total budget", func(t *testing.T) {
		addStory := func(id, source int, claim, title, summary string, at time.Time) {
			t.Helper()
			if _, err := pool.Exec(ctx, `INSERT INTO articles(id,source_id,title,summary,url,summary_processed,processing_state,is_advertisement,
				completed_processing_claim,fetched_at,published_at)
				VALUES ($1,$2,$3,$4,'https://fixture.invalid/replay3/'||($1::integer)::text,true,'completed',false,$5,timezone('UTC',$6::timestamptz),timezone('UTC',$6::timestamptz))`,
				id, source, title, summary, claim, at); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO article_processing_items(run_id,article_id,article_attempt,input_fingerprint,claim_token,state,updated_at)
				VALUES ('20000000-0000-4000-8000-000000000002',$1,1,repeat('a',64),$2,'completed',$3)`, id, claim, at); err != nil {
				t.Fatal(err)
			}
		}
		day0 := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
		// ALTA Banka (17376 -> 7d quiet -> 18896 return -> 18903 update -> OTP rumor review -> unrelated bank)
		addStory(17376, 10, "40000000-0000-4000-8000-000000017376", "НБС отозвал лицензию ALTA Banka", "Народный банк Сербии отозвал банковскую лицензию ALTA Banka.", day0)
		addStory(18896, 11, "40000000-0000-4000-8000-000000018896", "Срок подачи требований к ALTA Banka", "Агентство открыло приём требований вкладчиков ALTA Banka.", day0.Add(8*24*time.Hour))
		addStory(18903, 10, "40000000-0000-4000-8000-000000018903", "Начались выплаты вкладчикам ALTA Banka", "Агентство начало фактические выплаты застрахованным вкладчикам ALTA Banka.", day0.Add(9*24*time.Hour))
		addStory(18905, 11, "40000000-0000-4000-8000-000000018905", "Слухи об OTP Bank и ALTA Banka", "По слухам, OTP Bank может выкупить активы ALTA Banka.", day0.Add(9*24*time.Hour+time.Hour))
		addStory(18906, 10, "40000000-0000-4000-8000-000000018906", "Банк Белград отчитался о прибыли", "Банк Белград опубликовал квартальную прибыль, упомянув ситуацию с ALTA Banka.", day0.Add(9*24*time.Hour+2*time.Hour))

		// IPO Anthropic (18781 open -> 18852 close $97.17 -> 18853 repeat -> 18904 commentary 50/50)
		addStory(18781, 10, "40000000-0000-4000-8000-000000018781", "Anthropic вышла на IPO", "Торги акциями Anthropic официально открылись на бирже.", day0.Add(10*24*time.Hour))
		addStory(18852, 11, "40000000-0000-4000-8000-000000018852", "Акции Anthropic закрылись по $97.17", "В первый день торгов акции Anthropic закрылись по цене $97.17.", day0.Add(10*24*time.Hour+6*time.Hour))
		addStory(18853, 10, "40000000-0000-4000-8000-000000018853", "Итоги первого дня IPO Anthropic", "По итогам дебютного дня акции Anthropic закрылись по $97.17.", day0.Add(10*24*time.Hour+7*time.Hour))
		addStory(18904, 11, "40000000-0000-4000-8000-000000018904", "Комментарий об акционерах Anthropic", "Эксперты обсуждают влияние крупных акционеров Anthropic после выхода на биржу.", day0.Add(10*24*time.Hour+8*time.Hour))

		// Serbian Elections (18978 deadline/date statement -> 19224 signed decree -> 19225 repeat)
		addStory(18978, 10, "40000000-0000-4000-8000-000000018978", "Названа возможная дата выборов в Сербии", "Законный крайний срок проведения выборов в Сербии приходится на 15 мая.", day0.Add(11*24*time.Hour))
		addStory(19224, 11, "40000000-0000-4000-8000-000000019224", "Президент Сербии назначил выборы", "Президент Сербии подписал указ о назначении выборов на 15 мая.", day0.Add(12*24*time.Hour))
		addStory(19225, 10, "40000000-0000-4000-8000-000000019225", "Выборы в Сербии пройдут 15 мая", "СМИ пересказывают подписанный указ о назначении выборов на 15 мая.", day0.Add(12*24*time.Hour+time.Hour))

		controlJev := &jevScripted{fn: func(input string, qs []ChoiceQuestion) DecisionsResult {
			decision := MatchOutcomeNewCandidate
			relation := NoveltyOutcomeMaterialUpdate
			official := "yes"
			equalContextRepeat := false
			for _, q := range qs {
				if q.Name != "decision" {
					continue
				}
				for _, c := range q.Choices {
					if !strings.HasPrefix(c.Value, topicChoicePrefix) {
						continue
					}
					switch {
					case (strings.Contains(input, "Article ID: 18896\n") || strings.Contains(input, "Article ID: 18903\n") || strings.Contains(input, "Article ID: 18905\n")) && strings.Contains(c.Description, "НБС отозвал лицензию ALTA Banka"):
						decision = c.Value
					case (strings.Contains(input, "Article ID: 18852\n") || strings.Contains(input, "Article ID: 18853\n") || strings.Contains(input, "Article ID: 18904\n")) && strings.Contains(c.Description, "Anthropic"):
						decision = c.Value
					case (strings.Contains(input, "Article ID: 19224\n") || strings.Contains(input, "Article ID: 19225\n")) && strings.Contains(c.Description, "выборов в Сербии"):
						decision = c.Value
					}
				}
			}
			switch {
			case strings.Contains(input, "Article ID: 18853\n"), strings.Contains(input, "Article ID: 19225\n"):
				relation = NoveltyOutcomeRepeat
				official = "no"
			case strings.Contains(input, "Article ID: 18904\n"):
				relation = NoveltyOutcomeContext
				official = "no"
				equalContextRepeat = true
			case strings.Contains(input, "Article ID: 18978\n"):
				relation = NoveltyOutcomeContext
				official = "no"
			case strings.Contains(input, "Article ID: 18905\n"):
				relation = NoveltyOutcomeReview
				official = "no"
			case strings.Contains(input, "Article ID: 18906\n"):
				official = "yes"
			}
			var answers []ChoiceAnswer
			for _, q := range qs {
				choice := q.Choices[0].Value
				probs := map[string]float64{}
				switch q.Name {
				case "decision":
					choice = decision
				case "relation":
					choice = relation
				case "official_change":
					choice = official
				}
				for _, c := range q.Choices {
					if q.Name == "relation" && equalContextRepeat {
						if c.Value == NoveltyOutcomeContext || c.Value == NoveltyOutcomeRepeat {
							probs[c.Value] = 0.50
						} else {
							probs[c.Value] = 0
						}
						continue
					}
					if c.Value == choice {
						probs[c.Value] = 1
					} else {
						probs[c.Value] = 0
					}
				}
				answers = append(answers, jevAnswer(q.Name, choice, probs))
			}
			return DecisionsResult{Model: JevModel, Answers: answers}
		}}

		budget := NewReplayBudget(25, 25)
		replayRunner := Runner{
			Pool: pool, Version: "replay-three-stories", Owner: "20000000-0000-4000-8000-000000000008",
			Client: budget.WrapDecisions(controlJev), DailyRequestLimit: 20,
			Semantic: budget.WrapSemantic(&semanticFixtureIndex{}), WarmupFrom: day0.Add(-time.Minute),
		}
		cutoffs := []time.Time{
			day0.Add(time.Hour),
			day0.Add(7 * 24 * time.Hour),
			day0.Add(9*24*time.Hour + 3*time.Hour),
			day0.Add(10*24*time.Hour + 9*time.Hour),
			day0.Add(11*24*time.Hour + time.Hour),
			day0.Add(12*24*time.Hour + 2*time.Hour),
		}
		if _, err := replayRunner.Replay(ctx, cutoffs); err != nil {
			t.Fatalf("three-story replay failed: %v", err)
		}
		callsAfterFirst := budget.Decisions()
		// Re-running saved cutoffs must make zero extra Jev calls.
		if _, err := replayRunner.Replay(ctx, cutoffs); err != nil {
			t.Fatalf("three-story replay rerun failed: %v", err)
		}
		if budget.Decisions() != callsAfterFirst {
			t.Fatalf("saved replay rerun made extra Jev calls: %d -> %d", callsAfterFirst, budget.Decisions())
		}

		timeline := func(topicID string) string {
			t.Helper()
			var kinds []string
			if err := pool.QueryRow(ctx, `SELECT coalesce(array_agg(kind ORDER BY available_at,topic_revision), '{}')
				FROM topic_shadow_events WHERE policy_version=$1 AND topic_id=$2`, replayRunner.Version, topicID).Scan(&kinds); err != nil {
				t.Fatal(err)
			}
			return strings.Join(kinds, ",")
		}
		if got := timeline("40000000-0000-4000-8000-000000017376"); got != "opened,quieted,returned,updated" {
			t.Fatalf("ALTA timeline = %q, want opened,quieted,returned,updated", got)
		}
		if got := timeline("40000000-0000-4000-8000-000000018781"); got != "opened,updated" {
			t.Fatalf("Anthropic IPO timeline = %q, want opened,updated", got)
		}
		if got := timeline("40000000-0000-4000-8000-000000018978"); got != "opened" {
			t.Fatalf("Serbian elections timeline = %q, want opened", got)
		}
		var rumorLinked bool
		var otherBankTopic string
		if err := pool.QueryRow(ctx, `SELECT
			(SELECT state='review' AND topic_id='40000000-0000-4000-8000-000000017376'::uuid FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=18905),
			coalesce((SELECT topic_id::text FROM topic_shadow_decisions WHERE policy_version=$1 AND article_id=18906), '')`,
			replayRunner.Version).Scan(&rumorLinked, &otherBankTopic); err != nil {
			t.Fatal(err)
		}
		if !rumorLinked || otherBankTopic == "40000000-0000-4000-8000-000000017376" {
			t.Fatalf("ALTA boundaries violated: rumorLinked=%v otherBankTopic=%q", rumorLinked, otherBankTopic)
		}
	})

	t.Run("replay budget enforces total cap across days", func(t *testing.T) {
		budget := NewReplayBudget(1, 2)
		wrapped := budget.WrapDecisions(semanticFixtureJev{})
		q := []ChoiceQuestion{{Name: "decision", Instructions: "pick", Choices: []ChoiceOption{{Value: "new_candidate", Description: "new"}, {Value: "review", Description: "rev"}}}}
		if _, err := wrapped.Decide(ctx, "first", q); err != nil {
			t.Fatal(err)
		}
		if _, err := wrapped.Decide(ctx, "second", q); !errors.Is(err, ErrReplayBudget) {
			t.Fatalf("expected ErrReplayBudget on second decision, got %v", err)
		}
		if budget.Decisions() != 1 {
			t.Fatalf("decisions=%d, want 1", budget.Decisions())
		}
	})
}

func TestSelectSemanticCardsReservesOfficialAnchor(t *testing.T) {
	weak := semanticCardOption{anchor: &queuedArticle{Claim: "weak"}}
	strong := semanticCardOption{anchor: &queuedArticle{Claim: "strong"}, official: true}
	options := []semanticCardOption{weak}
	for i := range 8 {
		options = append(options, semanticCardOption{topic: shadowTopic{TopicCard: TopicCard{ID: string(rune('a' + i))}}})
	}
	ordinary := selectSemanticCards(options)
	if len(ordinary) != 8 || ordinary[7].topic.ID != "h" {
		t.Fatalf("without a strong anchor, all saved topics must fit: %+v", ordinary)
	}
	reserved := selectSemanticCards(append(options, strong))
	if len(reserved) != 8 || reserved[6].topic.ID != "g" || reserved[7].anchor != strong.anchor {
		t.Fatalf("strong anchor must get the eighth slot: %+v", reserved)
	}
	sparse := selectSemanticCards([]semanticCardOption{weak, options[1], weak, weak, strong})
	if len(sparse) != 4 || sparse[0].topic.ID != "a" || sparse[3].anchor != strong.anchor {
		t.Fatalf("saved topic and at most three anchors must fit: %+v", sparse)
	}
}

func TestVerifiedOfficialAnchorRequiresPreservedEvidence(t *testing.T) {
	anchor := queuedArticle{ArticleInput: ArticleInput{Summary: "The regulator revoked the bank's license."}}
	assessment := NoveltyResult{
		Outcome: NoveltyOutcomeReview, ConcreteStatusChange: true, OfficialConfidence: .99, OfficialMargin: .98,
		EvidenceExcerptID: "summary_01", EvidenceSpan: anchor.Summary,
	}
	body, err := json.Marshal(assessment)
	if err != nil || !verifiedOfficialAnchor(anchor, body) {
		t.Fatalf("credible official action must remain a selectable anchor: %v", err)
	}
	anchor.Summary = "Another source reported a rumor."
	if verifiedOfficialAnchor(anchor, body) || verifiedOfficialAnchor(anchor, nil) {
		t.Fatal("missing or mismatched evidence cannot reserve a slot")
	}
}

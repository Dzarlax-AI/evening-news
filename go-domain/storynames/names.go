// Package storynames gives each story a short neutral name in Russian and
// Serbian Latin, so a card no longer shows the stale title of its first article.
package storynames

import (
	"context"
	"errors"
	"log"
	"sort"
	"strconv"
	"time"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	interval    = 5 * time.Minute
	passTimeout = 4 * time.Minute
	batch       = 40
	// window is how many candidates a pass looks at. Stories suppressed after a
	// hold or an invalid answer are skipped without a call, so the window is wider
	// than the batch and they cannot keep older stories from ever being named.
	window      = 400
	maxFailures = 3
	// The model reasons before it answers, and reasoning counts against this
	// limit: at 200 about a quarter of answers were cut off. Only used tokens
	// are billed, so a higher ceiling costs almost nothing.
	maxTokens    = 1000
	latestTitles = 20
)

const instruction = `You name news stories. You receive the titles of the articles of one story, oldest to newest, each with its publication time (UTC), in Russian ("ru") and, where available, Serbian Latin ("sr"). "first" is the article that started the story; "latest" are the most recent ones; "members" is the total article count.

Name the story as a whole: a neutral noun phrase of 3 to 9 words that says what the overall event or topic is (who, what, where). Do not describe only the latest development; the name must stay accurate as the story continues. Write like an encyclopedia entry or a wire-service slug.
Forbidden: calls to action, advice, quotes, evaluations, loaded or emotional words, questions, clickbait, emojis, hashtags, quotation of headlines. Do not include a date or time unless it is needed to tell this story from a similar one. Do not end with a period. Use only facts present in the titles; do not guess.
Return "ru" in Russian (Cyrillic) and "sr" in Serbian written in Latin script only (no Cyrillic letters). Both must name the same story, each 3 to 120 characters, on a single line.
Set "hold" to true if the titles do not form one coherent story (unrelated events mixed together, or too little to name it); then put a short placeholder in both fields.`

var schema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"ru":   map[string]any{"type": "string"},
		"sr":   map[string]any{"type": "string"},
		"hold": map[string]any{"type": "boolean"},
	},
	"additionalProperties": false,
	"required":             []string{"hold", "ru", "sr"},
}

type answer struct {
	Ru   string `json:"ru"`
	Sr   string `json:"sr"`
	Hold bool   `json:"hold"`
}

// asker is the single LLM call. Production uses storypilot.Provider.Ask.
type asker func(ctx context.Context, instruction string, input any, schema map[string]any, out any, maxTokens int) error

// candidate is a story of the active revision. ID is its root article id in that
// revision; Key is the permanent story key its names are stored under.
type candidate struct {
	ID    int64
	Key   int64
	Count int
}

type title struct {
	At string  `json:"at"`
	Ru string  `json:"ru"`
	Sr *string `json:"sr,omitempty"`
}

type storyInput struct {
	Members int     `json:"members"`
	First   title   `json:"first"`
	Latest  []title `json:"latest"`
}

type store interface {
	Active(context.Context) (string, error)
	Candidates(ctx context.Context, revision string, limit int) ([]candidate, error)
	Input(ctx context.Context, revision string, c candidate) (storyInput, error)
	Save(ctx context.Context, revision string, c candidate, ru, sr string) error
}

// Run names stories every five minutes until ctx ends. A failed pass is retried
// by the next one; nothing derived from article text is logged.
func Run(ctx context.Context, pool *pgxpool.Pool, check func(context.Context) error, key func(context.Context) (string, error)) {
	w := &worker{store: &pgStore{pool}, attempted: map[attemptKey]int{}}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, passTimeout)
		if check(pass) == nil {
			l := &ledger{pool: pool}
			p := &storypilot.Provider{Key: key, Reserve: l.reserve, Finish: l.finish}
			w.ask = func(c context.Context, ins string, in any, sch map[string]any, out any, n int) error {
				return p.Ask(c, ins, in, sch, out, n)
			}
			w.setOp = func(op string) { l.op = op }
			func() {
				defer func() {
					if recover() != nil {
						log.Print("story naming pass failed")
					}
				}()
				if err := w.pass(pass); err != nil && ctx.Err() == nil {
					log.Print("story naming deferred")
				}
			}()
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type attemptKey struct {
	revision string
	story    int64
}

type worker struct {
	store store
	ask   asker
	setOp func(string)
	// attempted remembers the member count at the last unsuccessful attempt
	// (hold, invalid answer, failed call), so a story is not re-billed every
	// pass until it actually changes.
	attempted map[attemptKey]int
}

func (w *worker) pass(ctx context.Context) error {
	revision, err := w.store.Active(ctx)
	if err != nil || revision == "" {
		return err
	}
	for k := range w.attempted {
		if k.revision != revision {
			delete(w.attempted, k)
		}
	}
	list, err := w.store.Candidates(ctx, revision, window)
	if err != nil {
		return err
	}
	failures, asked := 0, 0
	var t tally
	defer func() { t.log(asked) }()
	for _, c := range list {
		if ctx.Err() != nil || asked >= batch {
			return nil
		}
		k := attemptKey{revision, c.ID}
		if w.attempted[k] == c.Count {
			continue
		}
		asked++
		in, err := w.store.Input(ctx, revision, c)
		if err != nil {
			return err
		}
		if w.setOp != nil {
			w.setOp("name:" + revision + ":" + strconv.FormatInt(c.ID, 10) + ":" + strconv.Itoa(c.Count) + ":" + strconv.FormatInt(time.Now().UnixNano(), 10))
		}
		var out answer
		err = w.ask(ctx, instruction, in, schema, &out, maxTokens)
		switch {
		case err == nil:
		case errors.Is(err, errLimit), storypilot.LibraryConfigError(err), ctx.Err() != nil:
			return nil // quiet end; the next pass retries
		case storypilot.LibraryInvalid(err):
			w.attempted[k] = c.Count
			t.add("call_invalid")
			if failures++; failures >= maxFailures {
				return nil
			}
			continue
		default:
			return err // key, ledger or database problem
		}
		failures = 0
		w.attempted[k] = c.Count
		if out.Hold {
			t.add("held")
			continue
		}
		ru, sr, why := valid(out.Ru, out.Sr)
		if why != "" {
			t.add(why)
			continue
		}
		if err := w.store.Save(ctx, revision, c, ru, sr); err != nil {
			return err
		}
		t.add("named")
	}
	return nil
}

// tally counts a pass's outcomes by kind. Only the counts are logged, never
// story IDs, titles or answers.
type tally map[string]int

func (t *tally) add(kind string) {
	if *t == nil {
		*t = tally{}
	}
	(*t)[kind]++
}

func (t tally) log(asked int) {
	if asked == 0 {
		return
	}
	kinds := make([]string, 0, len(t))
	for k := range t {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	line := "story naming: asked=" + strconv.Itoa(asked)
	for _, k := range kinds {
		line += " " + k + "=" + strconv.Itoa(t[k])
	}
	log.Print(line)
}

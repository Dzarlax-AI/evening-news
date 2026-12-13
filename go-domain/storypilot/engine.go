package storypilot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var sensitive = regexp.MustCompile(`(?i)https?://\S+|[\w.-]*@[\w.-]+|(?:\+?\d[ ()-]?){9,}`)

func redact(s string) string {
	return strings.Join(strings.Fields(sensitive.ReplaceAllString(s, "[…]")), " ")
}

// The pilot owns its bounded vector set. Neither search nor group changes
// can mutate the existing semantic index or the public recommendations.
func (p *pass) nearest(a input) ([]Article, []Topic) {
	type hit struct {
		article Article
		group   int
		score   float64
	}
	var hits []hit
	for j, t := range p.state.Topics {
		if t.ReceiptChanged || t.MergedInto != 0 || t.State == "review" && len(t.Events) == 1 && t.Events[0].Fact == "" {
			continue
		}
		for _, e := range t.Events {
			v := p.vectors[e.ID]
			if !e.At.Before(a.At) || e.SupersededBy != 0 || len(v) == 0 || len(v) != len(a.Vector) {
				continue
			}
			var dot float64
			for n, w := range v {
				dot += float64(w) * float64(a.Vector[n])
			}
			hits = append(hits, hit{e, j, dot})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var articles []Article
	var topics []Topic
	seen := map[int]bool{}
	for _, h := range hits {
		if len(articles) < 9 {
			articles = append(articles, h.article)
		}
		if !seen[h.group] && len(topics) < 12 {
			seen[h.group] = true
			topics = append(topics, p.state.Topics[h.group])
		}
		if len(articles) == 9 && len(topics) == 12 {
			break
		}
	}
	return articles, topics
}

func developments(t Topic) int {
	n := 0
	for _, e := range t.Events {
		if e.Kind == "development" && e.SupersededBy == 0 && e.Confidence != "uncertain" {
			n++
		}
	}
	return n
}
func (s *snapshot) apply(a input) {
	d := a.Decision
	e := a.Article
	e.Summary = ""
	e.Fact, e.Kind, e.Metric, e.Confidence, e.Protected = d.Fact, d.Kind, d.Metric, d.Confidence, d.Protected
	var parent, branch *Topic
	for i := range s.Topics {
		t := &s.Topics[i]
		if t.MergedInto != 0 {
			continue
		}
		if t.ID == d.Merge {
			branch = t
		}
		for _, v := range t.Events {
			if v.ID == d.Parent {
				parent = t
			}
		}
	}
	if parent == nil || d.Review {
		t := Topic{ID: e.ID, State: "candidate", Title: e.Title, Reason: d.Reason, Events: []Article{e}}
		if d.Review {
			t.State = "review"
		}
		s.Topics = append(s.Topics, t)
		parent = &s.Topics[len(s.Topics)-1]
	} else {
		if branch != nil && branch != parent {
			// Keep the original branch and editions for inspection and reversal.
			branch.MergedInto = parent.ID
			branch.State = "merged"
			branch.Reason = fmt.Sprintf("%s · %v", d.Reason, d.Evidence)
			parent.Events = append(parent.Events, branch.Events...)
			parent.Inherited = append(parent.Inherited, branch.Inherited...)
			if n := len(branch.Versions); n > 0 {
				parent.Inherited = append(parent.Inherited, branch.Versions[n-1].Issues...)
			}
			delete(s.Pending, branch.ID)
		}
		for i := range parent.Events {
			if parent.Events[i].ID == d.Corrects {
				parent.Events[i].SupersededBy = e.ID
			}
		}
		parent.Events = append(parent.Events, e)
		sort.SliceStable(parent.Events, func(i, j int) bool { return before(parent.Events[i], parent.Events[j]) })
	}
	if !d.Review && (d.Merge != 0 || d.Kind == "development" && d.Confidence != "uncertain") {
		v := s.Pending[parent.ID]
		if v.Count == 0 {
			v.Since = e.At
		}
		v.Count++
		v.Urgent = v.Urgent || d.Merge != 0 || d.Corrects != 0 || e.Metric == "safety"
		s.Pending[parent.ID] = v
	}
}

func (s *snapshot) due(t Topic, now time.Time) bool {
	v := s.Pending[t.ID]
	if t.ReceiptChanged || t.MergedInto != 0 || v.Count == 0 || developments(t) < 3 {
		return false
	}
	return (len(t.Versions) == 0 && t.State == "candidate") || v.Urgent || v.Count >= 6 || !now.Before(v.Since.Add(24*time.Hour))
}
func (p *pass) publish(ctx context.Context, ask Ask, now time.Time) error {
	return p.publishWith(ctx, ask, now, func(ctx context.Context) error { return p.save(ctx, nil) })
}

func (p *pass) publishWith(ctx context.Context, ask Ask, now time.Time, save func(context.Context) error) error {
	for i := range p.state.Topics {
		t := &p.state.Topics[i]
		if !p.state.due(*t, now) {
			continue
		}
		raw, err := json.Marshal(t.Events)
		if err != nil {
			return err
		}
		p.operation = fmt.Sprintf("edit:%d:%x", t.ID, sha256.Sum256(raw))
		v, err := edit(ctx, ask, *t, now)
		switch {
		case err == nil:
			for _, article := range t.Events {
				v.Members = append(v.Members, article.ID)
			}
			t.State = "active"
			t.Versions = append(t.Versions, v)
			t.Inherited = nil
			t.Title = v.Title
			t.Reason = v.Reason
		case errors.Is(err, ErrHold):
			t.State = "review"
			t.Reason = "Недостаточно согласованных данных. Предыдущая версия сохранена."
		case errors.Is(err, errInput):
			t.State = "review"
			t.Reason = "Материалы не прошли проверку объёма или формата. Важные факты оставлены в полной истории."
		case errors.Is(err, errPrior), errors.Is(err, errWire):
			t.State = "review"
			t.Reason = "Нет проверенного ответа редактора. Автоповтор исключён."
		default:
			return err
		}
		delete(p.state.Pending, t.ID)
		if err = save(ctx); err != nil {
			return err
		}
	}
	return nil
}
func (p *pass) ingest(ctx context.Context, api *Provider, a input) error {
	a.Title = redact(a.Title)
	a.Summary = redact(a.Summary)
	p.operation = fmt.Sprintf("vector:%d:%s", a.ID, a.Claim)
	if _, exists := p.vectors[a.ID]; exists {
		a.Decision = Decision{Review: true, Kind: "context", Reason: "Новая квитанция ранее обработанной статьи. Нужна сверка источника."}
		a.Vector = []float32{}
		for j, t := range p.state.Topics {
			if t.MergedInto != 0 {
				continue
			}
			for _, e := range t.Events {
				if e.ID == a.ID {
					p.state.Topics[j].ReceiptChanged = true
					p.state.Topics[j].State = "review"
					p.state.Topics[j].Reason = a.Decision.Reason
				}
			}
		}
		return p.save(ctx, &a)
	}
	var err error
	if len(a.Vector) == 0 {
		var vectors [][]float32
		vectors, err = api.Embed(ctx, []string{a.Title + "\n" + a.Summary})
		if err == nil {
			a.Vector = vectors[0]
			tag, e := p.pool.Exec(ctx, `UPDATE story_pilot_calls SET vector=$3 WHERE operation=$2 AND NOT unknown AND EXISTS(SELECT FROM story_pilot WHERE `+active+")", p.epoch, p.operation, a.Vector)
			if e != nil {
				return e
			}
			if tag.RowsAffected() != 1 {
				return errFenced
			}
		}
	}
	if err == nil {
		near, groups := p.nearest(a)
		p.operation = fmt.Sprintf("classify:%d:%s", a.ID, a.Claim)
		a.Decision, err = classify(ctx, api.Ask, a.Article, near, groups)
	}
	if err != nil {
		if !errors.Is(err, errPrior) && !errors.Is(err, errWire) && !errors.Is(err, errInput) {
			return err
		}
		if a.Vector == nil {
			a.Vector = []float32{}
		}
		a.Decision = Decision{Kind: "context", Review: true, Reason: "Нет подтверждённого результата. Повторный запрос исключён."}
	}
	p.state.apply(a)
	if err = p.save(ctx, &a); err != nil {
		return err
	}
	p.vectors[a.ID] = a.Vector
	return nil
}

// detach is an operator-only repair. Historical editions remain immutable.
// Reverse nested merges from the outermost first, then clear the operator flag.
func (s *snapshot) detach(id int64) {
	for i, branch := range s.Topics {
		if branch.ID != id || branch.MergedInto == 0 {
			continue
		}
		for j, target := range s.Topics {
			if target.ID != branch.MergedInto || target.MergedInto != 0 {
				continue
			}
			members := map[int64]bool{}
			for _, e := range branch.Events {
				members[e.ID] = true
			}
			var kept []Article
			for _, e := range target.Events {
				if !members[e.ID] {
					kept = append(kept, e)
				}
			}
			s.Topics[j].Events = kept
			var retained []Issue
			for _, issue := range target.Inherited {
				if !members[issue.Source] {
					retained = append(retained, issue)
				}
			}
			s.Topics[j].Inherited = retained
			s.Topics[i].MergedInto = 0
			for _, index := range []int{i, j} {
				t := &s.Topics[index]
				t.State = "review"
				t.Reason = "Связь отменена оператором. Состав прежних версий требует проверки."
				delete(s.Pending, t.ID)
			}
			return
		}
	}
}

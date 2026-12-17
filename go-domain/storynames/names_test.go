package storynames

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/evening-news/go-domain/storypilot"
)

func TestValid(t *testing.T) {
	long := strings.Repeat("а", 121)
	cases := []struct {
		name, ru, sr string
		ok           bool
	}{
		{"good", "Взрывы на заводе в Бариче", "Eksplozije u fabrici u Bariču", true},
		{"trimmed", "  Взрывы на заводе  ", " Eksplozije u fabrici\t", true},
		{"cyrillic serbian", "Взрывы на заводе", "Експлозије у фабрици", false},
		{"mixed serbian", "Взрывы на заводе", "Eksplozije у fabrici", false},
		{"latin russian", "Explosions at the plant", "Eksplozije u fabrici", false},
		{"latin name", "IPO Anthropic", "IPO kompanije Anthropic", true},
		{"latin product", "GTA VI", "Igra GTA VI", true},
		{"other script", "東京株式市場", "東京株式市場", false},
		{"empty ru", "  ", "Eksplozije u fabrici", false},
		{"empty sr", "Взрывы на заводе", "", false},
		{"short", "Да", "Da", false},
		{"too long ru", long, "Eksplozije", false},
		{"too long sr", "Взрывы", strings.Repeat("a", 121), false},
		{"max length", strings.Repeat("а", 120), strings.Repeat("a", 120), true},
		{"newline", "Взрывы\nна заводе", "Eksplozije u fabrici", false},
		{"trailing period", "Взрывы на заводе.", "Eksplozije u fabrici", false},
		{"sr trailing period", "Взрывы на заводе", "Eksplozije u fabrici.", false},
		{"digits only", "123", "456", false},
	}
	for _, c := range cases {
		ru, sr, why := valid(c.ru, c.sr)
		if ok := why == ""; ok != c.ok {
			t.Errorf("%s: ok=%v want %v", c.name, ok, c.ok)
		}
		if why == "" && (ru != strings.TrimSpace(c.ru) || sr != strings.TrimSpace(c.sr)) {
			t.Errorf("%s: not trimmed", c.name)
		}
	}
}

func TestAdmit(t *testing.T) {
	if admit(0, 0, 1000) != nil {
		t.Fatal("empty day must admit")
	}
	if admit(dailyNano-1000, 10, 1000) != nil {
		t.Fatal("exact fit must admit")
	}
	if !errors.Is(admit(dailyNano-999, 10, 1000), errLimit) {
		t.Fatal("budget overshoot admitted")
	}
	if !errors.Is(admit(0, dailyCalls, 1), errLimit) {
		t.Fatal("call count over limit admitted")
	}
	if admit(0, dailyCalls-1, 1) != nil {
		t.Fatal("last call must be admitted")
	}
	if !errors.Is(admit(0, 0, 0), errLimit) {
		t.Fatal("zero hold admitted")
	}
}

type fakeStore struct {
	active string
	list   []candidate
	saved  map[int64][2]string
	basis  map[int64]int
	inputs int
}

func (f *fakeStore) Active(context.Context) (string, error) { return f.active, nil }
func (f *fakeStore) Candidates(_ context.Context, _ string, limit int) ([]candidate, error) {
	if len(f.list) > limit {
		return f.list[:limit], nil
	}
	return f.list, nil
}
func (f *fakeStore) Input(context.Context, string, candidate) (storyInput, error) {
	f.inputs++
	return storyInput{Members: 2}, nil
}
func (f *fakeStore) Save(_ context.Context, _ string, c candidate, ru, sr string) error {
	if f.saved == nil {
		f.saved, f.basis = map[int64][2]string{}, map[int64]int{}
	}
	f.saved[c.ID], f.basis[c.ID] = [2]string{ru, sr}, c.Count
	return nil
}

func replies(answers ...any) (asker, *int) {
	calls := 0
	return func(_ context.Context, ins string, in any, sch map[string]any, out any, n int) error {
		i := calls
		calls++
		if ins == "" || sch["additionalProperties"] != false || n <= 0 {
			return errors.New("bad request")
		}
		switch a := answers[i%len(answers)].(type) {
		case error:
			return a
		case answer:
			*(out.(*answer)) = a
		}
		return nil
	}, &calls
}

var good = answer{Ru: "Взрывы на заводе в Бариче", Sr: "Eksplozije u fabrici u Bariču"}

func TestPassSavesValidAndSkipsRest(t *testing.T) {
	st := &fakeStore{active: "r1", list: []candidate{{ID: 1, Key: 1, Count: 3}, {ID: 2, Key: 2, Count: 4}, {ID: 3, Key: 3, Count: 5}, {ID: 4, Key: 4, Count: 2}}}
	ask, calls := replies(good,
		answer{Ru: "x", Sr: "y", Hold: true},
		answer{Ru: "Взрывы на заводе", Sr: "Експлозије у фабрици"},
		answer{Ru: "Взрывы на заводе", Sr: "Eksplozije u fabrici"})
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 4 {
		t.Fatalf("calls=%d", *calls)
	}
	if len(st.saved) != 2 || st.saved[1][0] == "" || st.saved[4][1] == "" || st.basis[1] != 3 || st.basis[4] != 2 {
		t.Fatalf("saved=%v basis=%v", st.saved, st.basis)
	}
	// Rejected and held stories are not re-billed until their size changes.
	if err := w.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if *calls != 4 {
		t.Fatalf("calls after second pass=%d", *calls)
	}
	st.list = []candidate{{ID: 2, Key: 2, Count: 5}}
	if err := w.pass(context.Background()); err != nil || *calls != 5 {
		t.Fatalf("grown story must be retried: %v calls=%d", err, *calls)
	}
}

func TestPassStopsQuietly(t *testing.T) {
	for name, stop := range map[string]error{
		"limit":  errLimit,
		"config": storypilotConfigError(),
	} {
		st := &fakeStore{active: "r1", list: []candidate{{ID: 1, Key: 1, Count: 3}, {ID: 2, Key: 2, Count: 3}}}
		ask, calls := replies(good, stop)
		w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
		if err := w.pass(context.Background()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if *calls != 2 || len(st.saved) != 1 {
			t.Fatalf("%s: calls=%d saved=%v", name, *calls, st.saved)
		}
	}
}

func TestPassOtherErrorEndsPass(t *testing.T) {
	st := &fakeStore{active: "r1", list: []candidate{{ID: 1, Key: 1, Count: 3}, {ID: 2, Key: 2, Count: 3}}}
	ask, calls := replies(errors.New("key store down"))
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	if err := w.pass(context.Background()); err == nil || *calls != 1 {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestPassNoActiveEdition(t *testing.T) {
	st := &fakeStore{list: []candidate{{ID: 1, Key: 1, Count: 3}}}
	ask, calls := replies(good)
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	if err := w.pass(context.Background()); err != nil || *calls != 0 {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestPassFailureBreaker(t *testing.T) {
	invalid := storypilot.LibraryFormatError()
	st := &fakeStore{active: "r1", list: []candidate{{ID: 1, Key: 1, Count: 3}, {ID: 2, Key: 2, Count: 3}, {ID: 3, Key: 3, Count: 3}, {ID: 4, Key: 4, Count: 3}, {ID: 5, Key: 5, Count: 3}}}
	ask, calls := replies(invalid)
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	if err := w.pass(context.Background()); err != nil || *calls != maxFailures {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestBatchLimit(t *testing.T) {
	var list []candidate
	for i := int64(1); i <= 100; i++ {
		list = append(list, candidate{ID: i, Key: i, Count: 2})
	}
	st := &fakeStore{active: "r1", list: list}
	ask, calls := replies(good)
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	if err := w.pass(context.Background()); err != nil || *calls != batch {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestSuppressedStoriesDoNotBlockOlderOnes(t *testing.T) {
	var list []candidate
	for i := int64(1); i <= 100; i++ {
		list = append(list, candidate{ID: i, Key: i, Count: 2})
	}
	st := &fakeStore{active: "r1", list: list}
	ask, calls := replies(good)
	w := &worker{store: st, ask: ask, attempted: map[attemptKey]int{}}
	// The newest batch was held earlier and has not changed since.
	for i := int64(1); i <= batch; i++ {
		w.attempted[attemptKey{"r1", i}] = 2
	}
	if err := w.pass(context.Background()); err != nil || *calls != batch {
		t.Fatalf("err=%v calls=%d", err, *calls)
	}
}

func TestSchemaAndInstruction(t *testing.T) {
	if schema["additionalProperties"] != false || len(schema["required"].([]string)) != 3 {
		t.Fatal("schema must be strict")
	}
	for _, want := range []string{"neutral", "Latin", "hold", "3 to 9 words"} {
		if !strings.Contains(instruction, want) {
			t.Errorf("instruction lacks %q", want)
		}
	}
}

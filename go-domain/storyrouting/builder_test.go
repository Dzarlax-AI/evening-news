package storyrouting

import (
	"reflect"
	"testing"
)

func fixture(i int) Document {
	d := Document{Seq: i, ID: int64(100 + i), Vec: make([]float32, 1536), Title: "Региональная выставка транспорта и озеленения"}
	d.Vec[1] = 3
	return d
}
func TestStablePrefix(t *testing.T) {
	b, replayed := NewBuilder(), NewBuilder()
	for i := 1; i <= 40; i++ {
		d := fixture(i)
		a, err := b.Append(d)
		if err != nil || a.StoryID != 101 || a.EventID != 101 || d.Vec[1] != 3 {
			t.Fatal(i, a, err)
		}
		if err := replayed.Restore(d, a); err != nil {
			t.Fatal(err)
		}
	}
	d := fixture(41)
	d.Forbidden = []int64{110}
	a, err := b.Append(d)
	c, e := replayed.Append(d)
	if e != nil || err != nil || a != c || a.StoryID != 141 || a.EventID != 141 {
		t.Fatal(a, c, err, e)
	}
}
func TestRejectInvalid(t *testing.T) {
	b := NewBuilder()
	for _, d := range []Document{{}, fixture(2), {Seq: 1, ID: 1, Vec: make([]float32, 1536)}} {
		if _, err := b.Append(d); err == nil {
			t.Fatal("bad input accepted")
		}
	}
	d := fixture(1)
	d.Forbidden = []int64{2}
	if _, err := b.Append(d); err == nil {
		t.Fatal("future conflict accepted")
	}
	if err := b.Restore(fixture(1), Assignment{ArticleID: 101, StoryID: 9, EventID: 101, Seq: 1}); err == nil {
		t.Fatal("unknown root accepted")
	}
	if _, err := b.Append(fixture(1)); err != nil {
		t.Fatal(err)
	}
}
func TestIndependentEvents(t *testing.T) {
	b := NewBuilder()
	if _, err := b.Append(fixture(1)); err != nil {
		t.Fatal(err)
	}
	d := fixture(2)
	d.Title = "Министерство продлило осеннюю программу"
	d.Evidence = map[int64]string{101: "F"}
	a, err := b.Append(d)
	if err != nil || a.EventID != 102 || a.StoryID != 101 {
		t.Fatal(a, err)
	}
}
func TestSelection(t *testing.T) {
	r := result{stages: stages{Origin: []int{1, 3, 4, 5, 6}, Stories: []int{0, 3, 4, 5, 6}, Members: map[int][]int{0: {0, 1, 2}, 3: {3}, 4: {4}, 5: {5}, 6: {6}}, Event: map[int]int{0: 0, 1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6}}, compact: []int{1, 3, 2, 4, 5}, Vector: []int{1, 3, 2, 4, 5}, Meta: []int{1, 2, 4, 5, 6}, Hybrid: []int{1, 2, 4, 5, 6}}
	if got := selectFinal(r); !reflect.DeepEqual(got, []int{1, 3, 4, 2, 0}) {
		t.Fatal(got)
	}
}
func TestRestoreExplicitEventBoundary(t *testing.T) {
	b := NewBuilder()
	for i := 1; i <= 2; i++ {
		d := fixture(i)
		a := Assignment{ArticleID: d.ID, StoryID: 101, EventID: d.ID, Seq: i}
		if err := b.Restore(d, a); err != nil {
			t.Fatal(err)
		}
	}
	if b.idx.all[1].event != 1 {
		t.Fatal("restored event merged")
	}
}
func TestCommercialAndDistinctObjectGates(t *testing.T) {
	for _, pair := range [][2]string{{"Криптообмен сегодня", "Криптообмен сегодня"}, {"Тендер на закупку 85 трамваев", "Тендер на закупку 60 троллейбусов"}, {"Новый рейс из Москвы в Париж", "Новый рейс из Москвы в Берлин"}} {
		b := NewBuilder()
		for i, title := range pair {
			d := fixture(i + 1)
			d.Title = title
			a, e := b.Append(d)
			if e != nil || a.ArticleID != a.StoryID {
				t.Fatal(pair, a, e)
			}
		}
	}
}

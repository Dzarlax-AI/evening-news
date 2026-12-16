// Command story-build reads a validated prefix and emits assignments only.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	r "github.com/Dzarlax-AI/evening-news/go-domain/storyrouting"
	"io"
	"os"
)

func main() {
	var input struct {
		IDs       []int64
		Conflicts [][2]int
		Evidence  map[int64]map[int64]string
	}
	f, err := os.Open("/input/links.json")
	if err != nil {
		panic("missing input")
	}
	defer f.Close()
	if json.NewDecoder(f).Decode(&input) != nil || len(input.IDs) == 0 {
		panic("invalid input")
	}
	blocked := map[int][]int64{}
	for _, pair := range input.Conflicts {
		a, b := min(pair[0], pair[1]), max(pair[0], pair[1])
		if a < 0 || b >= len(input.IDs) || a == b {
			panic("invalid conflict")
		}
		blocked[b] = append(blocked[b], input.IDs[a])
	}
	var docs []r.Document
	dec := json.NewDecoder(os.Stdin)
	for i, id := range input.IDs {
		var d r.Document
		if dec.Decode(&d) != nil || d.ID != id || d.Seq != i+1 {
			panic("snapshot mismatch")
		}
		d.Forbidden = blocked[i]
		d.Evidence = input.Evidence[id]
		docs = append(docs, d)
	}
	var end string
	if dec.Decode(&end) != nil || end != "end" || dec.Decode(&end) != io.EOF {
		panic("incomplete input")
	}
	out := bufio.NewWriter(os.Stdout)
	b := r.NewBuilder()
	for i, d := range docs {
		a, e := b.Append(d)
		if e != nil {
			panic(e)
		}
		fmt.Fprintf(out, "%d\t%d\t%d\t%d\t%s\t%t\n", a.ArticleID, a.StoryID, a.EventID, a.Seq, a.Reason, a.Approx)
		if (i+1)%2000 == 0 {
			fmt.Fprintln(os.Stderr, i+1)
		}
	}
	if out.Flush() != nil {
		panic("write failed")
	}
}

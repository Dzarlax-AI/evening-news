// Command story-keys maps the permanent story keys of one edition onto another.
// Without --apply it prints counts only.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Dzarlax-AI/evening-news/go-domain/storykeys"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "story-keys failed:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("story-keys", flag.ContinueOnError)
	from := fs.String("from", "", "old edition revision")
	to := fs.String("to", "", "new edition revision")
	apply := fs.Bool("apply", false, "write keys and aliases for --to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *to == "" {
		return fmt.Errorf("--from and --to are required")
	}
	dsn := strings.Replace(os.Getenv("DATABASE_URL"), "postgresql+asyncpg://", "postgresql://", 1)
	if dsn == "" {
		return fmt.Errorf("DATABASE_URL required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect failed")
	}
	defer pool.Close()
	in, err := storykeys.Load(ctx, pool, *from, *to)
	if err != nil {
		return err
	}
	res, err := storykeys.Map(in)
	if err != nil {
		return err
	}
	r := res.Report
	fmt.Printf("old_stories=%d new_stories=%d kept=%d rerooted=%d merged=%d split=%d new=%d fallback_keys=%d dropped_old_keys=%d aliases=%d carried_aliases=%d relinked_aliases=%d dropped_aliases=%d\n",
		r.OldStories, r.NewStories, r.Kept, r.Rerooted, r.Merged, r.Split, r.New, r.Fallback, r.Dropped, r.Aliases, r.Carried, r.Relinked, r.DroppedAliases)
	if !*apply {
		fmt.Println("report only; pass --apply to write")
		return nil
	}
	if err = storykeys.Apply(ctx, pool, *to, res); err != nil {
		return err
	}
	fmt.Println("applied")
	return nil
}

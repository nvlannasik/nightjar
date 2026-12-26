package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nvlannasik/nightjar/internal/agent/config"
	"github.com/nvlannasik/nightjar/internal/agent/llm"
	"github.com/nvlannasik/nightjar/internal/agent/summary"
	"github.com/nvlannasik/nightjar/internal/agent/usage"
	"github.com/nvlannasik/nightjar/pkg/db"
)

const summarizeUsage = "usage: /app summarize [--days N (1-90, default 30)] [--dry-run]"

// maxFailuresInARow ends a run: three failed calls one after another mean the backend is down, not the incidents.
const maxFailuresInARow = 3

// summaryRunner is what the command needs of the pool and the model; the real one is below.
type summaryRunner interface {
	Missing(ctx context.Context, days int) ([]int64, error)
	Run(ctx context.Context, id int64) (summary.Summary, error)
}

type realRunner struct {
	*summary.Store
	*summary.Summarizer
}

// runSummarize is `/app summarize ...` (kubectl exec beside the live agent): config, the DB pool and the
// LLM client only. No loops, no sockets, no migrations, no server; a private-llm backend needs the SQS
// response queue the live agent already reads, so those are left out (DirectOnly), never started a second time.
func runSummarize(args []string, out, errw io.Writer) int {
	var pool *pgxpool.Pool
	defer func() {
		if pool != nil {
			pool.Close()
		}
	}()
	return summarizeCommand(context.Background(), args, func(ctx context.Context, dry bool) (summaryRunner, error) {
		cfg, err := config.Load()
		if err != nil {
			return nil, err
		}
		d := cfg.Incidents.DB
		if !cfg.Incidents.Enabled {
			return nil, errors.New("no database: set DB_HOST")
		}
		if pool, err = db.NewPool(ctx, db.Config{Host: d.Host, Port: d.Port, User: d.User, Password: d.Password, Name: d.Name, SSLMode: d.SSLMode}); err != nil {
			return nil, err
		}
		st := summary.NewStore(pool)
		if dry {
			return realRunner{Store: st}, nil
		}
		client, err := llm.NewClient(cfg, llm.BuildDeps{HTTP: http.DefaultClient, Getenv: os.Getenv, DirectOnly: true})
		if err != nil {
			return nil, err
		}
		return realRunner{st, summary.New(client, nil, usage.New(pool), st)}, nil
	}, out, errw)
}

// summarizeCommand parses first, so a usage error never opens the database. One call after another, one
// line per incident (its number and what it got, or why not), never the text of an analysis. Exit 0 when
// it went through the list, 1 when it stopped or could not start, 2 for usage.
func summarizeCommand(ctx context.Context, args []string, open func(ctx context.Context, dry bool) (summaryRunner, error), out, errw io.Writer) int {
	fs := flag.NewFlagSet("summarize", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	days := fs.Int("days", 30, "")
	dry := fs.Bool("dry-run", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *days < 1 || *days > 90 {
		fmt.Fprintln(errw, summarizeUsage)
		return 2
	}
	r, err := open(ctx, *dry)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	ids, err := r.Missing(ctx, *days)
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	if *dry {
		fmt.Fprintf(out, "%d incidents of the last %d days have neither a headline nor a cause\n", len(ids), *days)
		return 0
	}
	failed := 0
	for _, id := range ids {
		sum, err := r.Run(ctx, id)
		switch {
		case errors.Is(err, summary.ErrSkipped):
			fmt.Fprintf(out, "incident %d: skipped, %v\n", id, err)
			continue
		case errors.Is(err, summary.ErrUnusable):
			fmt.Fprintf(out, "incident %d: unusable answer, skipped, %v\n", id, err)
			continue
		case err != nil:
			fmt.Fprintf(out, "incident %d: failed, %v\n", id, err)
			if failed++; failed >= maxFailuresInARow {
				fmt.Fprintf(errw, "error: stopped after %d failures in a row\n", failed)
				return 1
			}
			continue
		}
		failed = 0
		fmt.Fprintf(out, "incident %d: %s\n", id, what(sum))
	}
	return 0
}

func what(s summary.Summary) string {
	hasCause := s.CauseID != nil || s.CauseLabel != ""
	switch {
	case s.Headline != "" && hasCause:
		return "headline and cause"
	case s.Headline != "":
		return "headline"
	}
	return "cause"
}

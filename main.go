// Command mirror copies apt sources to object storage, with snapshots and holds.
//
//	mirror sync [-sources sources] [-holds holds] [-state state] [-target cloudflare-r2] [-gpgv /usr/bin/gpgv]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 || os.Args[1] != "sync" {
		fmt.Fprintln(os.Stderr, "usage: mirror sync [flags]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	o := options{}
	fs.StringVar(&o.sources, "sources", "sources", "the sources file")
	fs.StringVar(&o.holds, "holds", "holds", "the holds file")
	fs.StringVar(&o.state, "state", "state", "the state folder")
	fs.StringVar(&o.target, "target", "cloudflare-r2", "where to copy to")
	fs.StringVar(&o.gpgv, "gpgv", "/usr/bin/gpgv", "gpgv's absolute path")
	fs.IntVar(&o.workers, "workers", 8, "packages copied at once")
	fs.Parse(os.Args[2:])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, o); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

type options struct {
	sources, holds, state, target, gpgv string
	workers                             int
}

// run syncs every source, writes each changed state file, then the page. Any failed source fails
// the run; the others still sync.
func run(ctx context.Context, o options) error {
	if !filepath.IsAbs(o.gpgv) {
		return errors.New("-gpgv must be an absolute path")
	}
	sources, err := readSources(o.sources)
	if err != nil {
		return err
	}
	holds, err := readHolds(o.holds, sources)
	if err != nil {
		return err
	}
	store, err := openTarget(o.target)
	if err != nil {
		return err
	}
	s := &syncer{
		store:   store,
		client:  &http.Client{Timeout: 30 * time.Minute},
		gpgv:    o.gpgv,
		workers: o.workers,
		logf:    log.Printf,
	}

	started := time.Now().UTC()
	var reports []report
	failed := 0
	for _, src := range sources {
		st, err := readState(o.state, src.Name)
		if err != nil {
			return err
		}
		hold, held := holds[src.Name]
		var h *Hold
		if held {
			h = &hold
		}
		r := s.source(ctx, src, st, h)
		if r.err != nil {
			failed++
			log.Printf("%s: %v", src.Name, r.err)
		}
		if err := writeState(o.state, src.Name, st, r.state); err != nil {
			return err
		}
		reports = append(reports, newReport(src, r, h))
	}
	if err := writePage(ctx, store, started, reports); err != nil {
		return fmt.Errorf("page: %w", err)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d sources failed", failed, len(sources))
	}
	return nil
}

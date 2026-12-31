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

	"github.com/eeploi/mirror/internal/builds"
	"github.com/eeploi/mirror/internal/config"
	"github.com/eeploi/mirror/internal/page"
	"github.com/eeploi/mirror/internal/store"
	"github.com/eeploi/mirror/internal/sync"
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

// run syncs every source, writes each changed state file, looks up our own builds, then writes
// the page. Any failed source or build fails the run; the others still run.
func run(ctx context.Context, o options) error {
	if !filepath.IsAbs(o.gpgv) {
		return errors.New("-gpgv must be an absolute path")
	}
	sources, err := config.ReadSources(o.sources)
	if err != nil {
		return err
	}
	holds, err := config.ReadHolds(o.holds, sources)
	if err != nil {
		return err
	}
	ours := []builds.Build{builds.ImageMagick}
	for i := range ours {
		if ours[i].Source.Keyring, err = config.ReadKey(filepath.Join(filepath.Dir(o.sources), ours[i].Key)); err != nil {
			return err
		}
	}
	bucket, err := store.Open(o.target)
	if err != nil {
		return err
	}
	s := &sync.Syncer{
		Store:   bucket,
		Client:  &http.Client{Timeout: 30 * time.Minute},
		GPGV:    o.gpgv,
		Workers: o.workers,
		Logf:    log.Printf,
	}

	started := time.Now().UTC()
	var reports []page.Report
	failed := 0
	for _, src := range sources {
		st, err := sync.ReadState(o.state, src.Name)
		if err != nil {
			return err
		}
		hold, held := holds[src.Name]
		var h *config.Hold
		if held {
			h = &hold
		}
		r := s.Source(ctx, src, st, h)
		if r.Err != nil {
			failed++
			log.Printf("%s: %v", src.Name, r.Err)
		}
		if err := sync.WriteState(o.state, src.Name, st, r.State); err != nil {
			return err
		}
		reports = append(reports, page.NewReport(src, r, h))
	}
	var built []page.BuildReport
	for _, b := range ours {
		r := builds.Check(ctx, s, b)
		if r.Err != nil {
			failed++
			log.Printf("%s: %v", b.Source.Name, r.Err)
		}
		built = append(built, page.NewBuildReport(b, r))
	}
	if err := page.Write(ctx, bucket, started, reports, built); err != nil {
		return fmt.Errorf("page: %w", err)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d sources and builds failed", failed, len(sources)+len(built))
	}
	return nil
}

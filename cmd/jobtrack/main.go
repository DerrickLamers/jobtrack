// Command jobtrack watches an M365 mail folder of job application emails and tracks
// each application's status on a small web dashboard.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lamers/jobtrack/internal/config"
	"github.com/lamers/jobtrack/internal/graph"
	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
	"github.com/lamers/jobtrack/internal/syncer"
	"github.com/lamers/jobtrack/internal/tracker"
	"github.com/lamers/jobtrack/internal/web"
)

func main() {
	// `jobtrack healthcheck` for the container HEALTHCHECK (the runtime image has no curl).
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		addr := os.Getenv("LISTEN_ADDR")
		if addr == "" {
			addr = ":8080"
		}
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		c := &http.Client{Timeout: 5 * time.Second}
		resp, err := c.Get("http://" + addr + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}

	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	// Re-apply classification rules to stored emails if they changed in this version.
	if rc, err := tracker.Recheck(ctx, st); err != nil {
		log.Error("re-checking stored emails failed", "error", err)
	} else if !rc.Skipped {
		log.Info("re-checked stored emails with updated rules", "checked", rc.Checked, "reclassified", rc.Changed, "applications_updated", rc.AppsUpdated)
	}

	// One time: find posting links in emails stored before posting capture existed.
	if n, err := tracker.BackfillPostingLinks(ctx, st); err != nil {
		log.Error("scanning stored emails for posting links failed", "error", err)
	} else if n > 0 {
		log.Info("found job posting links in stored emails; descriptions will be fetched after each sync", "applications", n)
	}

	auth := graph.NewAuth(cfg.TenantID, cfg.ClientID, st, log)
	client := graph.NewClient(auth)
	fetcher := posting.New()
	sy := syncer.New(st, auth, client, fetcher, cfg.MailFolder, log)
	auth.OnSignedIn(sy.Trigger)

	srv := &web.Server{
		Store: st, Auth: auth, Syncer: sy, Postings: fetcher, StaleDays: cfg.StaleDays,
		User: cfg.BasicAuthUser, Pass: cfg.BasicAuthPass, Log: log,
	}
	h, err := srv.Handler()
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Addr: cfg.ListenAddr, Handler: h, ReadHeaderTimeout: 10 * time.Second}

	go sy.Run(ctx, cfg.PollInterval)
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shut)
	}()

	log.Info("jobtrack listening", "addr", cfg.ListenAddr, "folder", cfg.MailFolder, "poll", cfg.PollInterval)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

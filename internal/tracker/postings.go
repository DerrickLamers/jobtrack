package tracker

import (
	"context"
	"log/slog"

	"github.com/lamers/jobtrack/internal/classify"
	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
)

// CapturePosting fetches and stores the description for one application's link.
func CapturePosting(ctx context.Context, s *store.Store, f *posting.Fetcher, appID int64, url string) error {
	p, err := f.Fetch(ctx, url)
	if err != nil {
		_ = s.PostingFailed(ctx, appID, err.Error())
		return err
	}
	return s.SavePosting(ctx, appID, p.URL, p.Title, p.Text, p.Source, classify.RoleKey(p.Title))
}

// CapturePending fetches descriptions for applications that have a link but no text
// yet (links found in emails, or fetches that failed earlier). Each link is tried up
// to store.MaxPostingAttempts times, once per sync.
func CapturePending(ctx context.Context, s *store.Store, f *posting.Fetcher, log *slog.Logger) {
	pending, err := s.PendingPostings(ctx, 10)
	if err != nil {
		log.Error("listing pending postings", "error", err)
		return
	}
	for _, p := range pending {
		if err := CapturePosting(ctx, s, f, p.AppID, p.URL); err != nil {
			log.Warn("couldn't capture job posting", "application", p.AppID, "url", p.URL, "error", err)
		} else {
			log.Info("captured job posting", "application", p.AppID, "url", p.URL)
		}
	}
}

const postingBackfillKey = "posting_links_backfilled"

// BackfillPostingLinks scans emails stored before posting capture existed and records a
// posting link on applications that don't have one. It runs once; the descriptions are
// then fetched by CapturePending on the following syncs.
func BackfillPostingLinks(ctx context.Context, s *store.Store) (int, error) {
	if done, err := s.GetState(ctx, postingBackfillKey); err != nil || done != "" {
		return 0, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT m.application_id, m.body_text FROM messages m
		JOIN applications a ON a.id = m.application_id
		WHERE a.posting_url = '' ORDER BY m.received_at`)
	if err != nil {
		return 0, err
	}
	found := map[int64]string{}
	for rows.Next() {
		var appID int64
		var body string
		if err := rows.Scan(&appID, &body); err != nil {
			rows.Close()
			return 0, err
		}
		if _, ok := found[appID]; !ok {
			if u := posting.FindPostingURL(body); u != "" {
				found[appID] = u
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for appID, u := range found {
		if err := store.SetPostingURL(ctx, s.DB, appID, u, true); err != nil {
			return 0, err
		}
	}
	return len(found), s.SetState(ctx, postingBackfillKey, "1")
}

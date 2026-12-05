// Package syncer polls the mail folder and feeds new messages to the tracker.
package syncer

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lamers/jobtrack/internal/graph"
	"github.com/lamers/jobtrack/internal/store"
	"github.com/lamers/jobtrack/internal/tracker"
)

type Status struct {
	LastRun   time.Time
	LastError string
	LastNew   int
	Running   bool
}

type Syncer struct {
	store  *store.Store
	auth   *graph.Auth
	client *graph.Client
	folder string
	log    *slog.Logger

	trigger chan struct{}
	runMu   sync.Mutex // one sync at a time

	mu       sync.Mutex
	status   Status
	folderID string
}

func New(s *store.Store, auth *graph.Auth, client *graph.Client, folder string, log *slog.Logger) *Syncer {
	return &Syncer{store: s, auth: auth, client: client, folder: folder, log: log, trigger: make(chan struct{}, 1)}
}

func (s *Syncer) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Trigger requests a sync as soon as possible.
func (s *Syncer) Trigger() {
	select {
	case s.trigger <- struct{}{}:
	default:
	}
}

func (s *Syncer) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	s.runAndRecord(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.trigger:
		}
		s.runAndRecord(ctx)
	}
}

func (s *Syncer) runAndRecord(ctx context.Context) {
	s.mu.Lock()
	s.status.Running = true
	s.mu.Unlock()

	n, err := s.SyncOnce(ctx)

	s.mu.Lock()
	s.status = Status{LastRun: time.Now(), LastNew: n}
	if err != nil {
		s.status.LastError = err.Error()
	}
	s.mu.Unlock()

	switch {
	case errors.Is(err, graph.ErrNeedsLogin):
		s.log.Info("sync skipped: waiting for Microsoft sign-in")
	case err != nil:
		s.log.Error("sync failed", "error", err)
	default:
		s.log.Info("sync complete", "new_messages", n)
	}
}

// SyncOnce fetches new messages from the folder and processes them.
func (s *Syncer) SyncOnce(ctx context.Context) (int, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	if !s.auth.SignedIn(ctx) {
		return 0, graph.ErrNeedsLogin
	}

	s.mu.Lock()
	folderID := s.folderID
	s.mu.Unlock()
	if folderID == "" {
		id, err := s.client.ResolveFolder(ctx, s.folder)
		if err != nil {
			return 0, err
		}
		folderID = id
		s.mu.Lock()
		s.folderID = id
		s.mu.Unlock()
	}

	deltaKey := "delta_link:" + folderID
	deltaLink, err := s.store.GetState(ctx, deltaKey)
	if err != nil {
		return 0, err
	}
	ids, newLink, err := s.client.Delta(ctx, folderID, deltaLink)
	if errors.Is(err, graph.ErrDeltaExpired) {
		s.log.Warn("delta link expired; doing a full resync (already-stored mail is skipped)")
		ids, newLink, err = s.client.Delta(ctx, folderID, "")
	}
	if err != nil {
		// The folder may have been renamed or recreated.
		s.mu.Lock()
		s.folderID = ""
		s.mu.Unlock()
		return 0, fmt.Errorf("delta query: %w", err)
	}

	var msgs []*graph.Message
	for _, id := range ids {
		exists, err := store.MessageExists(ctx, s.store.DB, id)
		if err != nil {
			return 0, err
		}
		if exists {
			continue
		}
		gm, err := s.client.GetMessage(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("get message: %w", err)
		}
		msgs = append(msgs, gm)
	}
	// Process oldest first so status changes happen in the right order.
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].ReceivedDateTime.Before(msgs[j].ReceivedDateTime) })

	added := 0
	for _, gm := range msgs {
		body := gm.Body.Content
		if strings.EqualFold(gm.Body.ContentType, "html") {
			body = HTMLToText(body)
		}
		if len(body) > 50000 {
			body = body[:50000]
		}
		m := &store.Message{
			GraphID:           gm.ID,
			InternetMessageID: gm.InternetMessageID,
			ReceivedAt:        gm.ReceivedDateTime,
			FromName:          gm.From.EmailAddress.Name,
			FromAddress:       gm.From.EmailAddress.Address,
			Subject:           gm.Subject,
			BodyPreview:       gm.BodyPreview,
			BodyText:          body,
		}
		err := tracker.Ingest(ctx, s.store, m)
		if errors.Is(err, tracker.ErrDuplicate) {
			continue
		}
		if err != nil {
			// Don't advance the delta link; this message is retried next run.
			return added, fmt.Errorf("process %q: %w", gm.Subject, err)
		}
		added++
		s.log.Info("processed email", "kind", m.Kind, "company", m.Company, "role", m.Role, "review", m.ReviewState, "subject", m.Subject)
	}

	if newLink != "" {
		if err := s.store.SetState(ctx, deltaKey, newLink); err != nil {
			return added, err
		}
	}
	return added, nil
}

var (
	reDropBlocks = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	reBreaks     = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/tr|/li|/h[1-6])[^>]*>`)
	reTags       = regexp.MustCompile(`<[^>]+>`)
	reBlankLines = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
)

// HTMLToText is a fallback for when Graph returns HTML despite the text preference.
func HTMLToText(s string) string {
	s = reDropBlocks.ReplaceAllString(s, "")
	s = reBreaks.ReplaceAllString(s, "\n")
	s = reTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reBlankLines.ReplaceAllString(s, "\n\n"))
}

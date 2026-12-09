package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Posting is the job description stored on an application.
type Posting struct {
	URL        string
	Title      string
	Text       string
	Source     string
	CapturedAt sql.NullTime
	Error      string
	Attempts   int
}

// MaxPostingAttempts is how many times the background worker tries a URL.
const MaxPostingAttempts = 3

func (s *Store) GetPosting(ctx context.Context, appID int64) (*Posting, error) {
	var p Posting
	err := s.DB.QueryRowContext(ctx, `SELECT posting_url, posting_title, posting_text, posting_source,
		posting_captured_at, posting_error, posting_attempts FROM applications WHERE id=$1`, appID).
		Scan(&p.URL, &p.Title, &p.Text, &p.Source, &p.CapturedAt, &p.Error, &p.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, err
}

// SetPostingURL records a posting link. With onlyIfEmpty it won't replace a link
// already on file (used for links found in emails). A new link resets fetch attempts.
func SetPostingURL(ctx context.Context, q Q, appID int64, url string, onlyIfEmpty bool) error {
	cond := ""
	if onlyIfEmpty {
		cond = " AND posting_url = ''"
	}
	_, err := q.ExecContext(ctx, `UPDATE applications SET posting_url=$2, posting_error='', posting_attempts=0,
		updated_at=now() WHERE id=$1 AND posting_url <> $2`+cond, appID, url)
	return err
}

// SavePosting stores a captured description. It also fills in the application's role
// from the posting title if the role is blank.
func (s *Store) SavePosting(ctx context.Context, appID int64, url, title, text, source, roleKey string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE applications SET
		posting_url = CASE WHEN $2 <> '' THEN $2 ELSE posting_url END,
		posting_title=$3, posting_text=$4, posting_source=$5, posting_captured_at=now(),
		posting_error='', posting_attempts=0,
		role     = CASE WHEN role = '' THEN $3 ELSE role END,
		role_key = CASE WHEN role = '' THEN $6 ELSE role_key END,
		updated_at=now()
		WHERE id=$1`, appID, url, title, text, source, roleKey)
	return err
}

func (s *Store) PostingFailed(ctx context.Context, appID int64, msg string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE applications SET posting_error=$2,
		posting_attempts = posting_attempts + 1 WHERE id=$1`, appID, msg)
	return err
}

func (s *Store) ClearPosting(ctx context.Context, appID int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE applications SET posting_url='', posting_title='', posting_text='',
		posting_source='', posting_captured_at=NULL, posting_error='', posting_attempts=0 WHERE id=$1`, appID)
	return err
}

type PendingPosting struct {
	AppID int64
	URL   string
}

// PendingPostings lists applications with a link but no captured text yet.
func (s *Store) PendingPostings(ctx context.Context, limit int) ([]PendingPosting, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, posting_url FROM applications
		WHERE posting_url <> '' AND posting_text = '' AND posting_attempts < $1
		ORDER BY applied_at DESC LIMIT $2`, MaxPostingAttempts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingPosting
	for rows.Next() {
		var p PendingPosting
		if err := rows.Scan(&p.AppID, &p.URL); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PostingAge is used for display.
func (p *Posting) Age() time.Duration {
	if !p.CapturedAt.Valid {
		return 0
	}
	return time.Since(p.CapturedAt.Time)
}

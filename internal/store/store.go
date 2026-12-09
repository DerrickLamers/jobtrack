// Package store is the Postgres persistence layer.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Q is satisfied by both *sql.DB and *sql.Tx.
type Q interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Store struct {
	DB *sql.DB
}

var ErrNotFound = errors.New("not found")

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := sql.Open("postgres", url)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10)
	db.SetConnMaxIdleTime(5 * time.Minute)

	// Postgres may still be starting when the container comes up.
	var pingErr error
	for i := 0; i < 30; i++ {
		if pingErr = db.PingContext(ctx); pingErr == nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if pingErr != nil {
		return nil, fmt.Errorf("connect to postgres: %w", pingErr)
	}

	s := &Store{DB: db}
	if err := s.migrate(ctx); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.DB.Close() }

// migrate applies embedded migrations named NNN_description.sql in order.
func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	// Serialise concurrent starts. Advisory locks are per-session, so hold one connection.
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(727274)`); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(727274)`)

	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	for _, e := range entries {
		name := e.Name()
		v, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("bad migration name %q", name)
		}
		var exists bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, v).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, v); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Tx(ctx context.Context, fn func(q Q) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ---------- sync_state ----------

func (s *Store) GetState(ctx context.Context, key string) (string, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key=$1`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetState(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sync_state(key,value,updated_at) VALUES ($1,$2,now())
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, key, value)
	return err
}

func (s *Store) DeleteState(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sync_state WHERE key=$1`, key)
	return err
}

// ---------- applications ----------

type Application struct {
	ID              int64
	Company         string
	CompanyKey      string
	Role            string
	RoleKey         string
	Status          string
	AppliedAt       time.Time
	StatusUpdatedAt time.Time
	Source          string
	Notes           string
	ResumeID        sql.NullInt64
	ResumeName      string // read-only, joined from resumes
	Interviewed     bool   // reached an interview or assessment at some point
	PostingURL      string
	HasPosting      bool // description captured (text itself is loaded by GetPosting)

	// Populated by list queries.
	MessageCount int
	LastActivity time.Time
}

const appCols = `a.id, a.company, a.company_key, a.role, a.role_key, a.status, a.applied_at,
	a.status_updated_at, a.source, a.notes, a.resume_id, a.interviewed, a.posting_url, a.posting_text <> '',
	COALESCE((SELECT r.name FROM resumes r WHERE r.id = a.resume_id), '')`

func scanApp(sc interface{ Scan(...any) error }, a *Application, extra ...any) error {
	dst := []any{&a.ID, &a.Company, &a.CompanyKey, &a.Role, &a.RoleKey, &a.Status, &a.AppliedAt,
		&a.StatusUpdatedAt, &a.Source, &a.Notes, &a.ResumeID, &a.Interviewed, &a.PostingURL, &a.HasPosting, &a.ResumeName}
	return sc.Scan(append(dst, extra...)...)
}

func FindApplicationsByCompany(ctx context.Context, q Q, companyKey string) ([]Application, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+appCols+` FROM applications a WHERE a.company_key=$1 ORDER BY a.applied_at`, companyKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Application
	for rows.Next() {
		var a Application
		if err := scanApp(rows, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func CreateApplication(ctx context.Context, q Q, a *Application) error {
	return q.QueryRowContext(ctx, `INSERT INTO applications
		(company, company_key, role, role_key, status, applied_at, status_updated_at, source, notes, resume_id, interviewed, posting_url)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10, $11 OR $5 IN ('interviewing','offer'), $12) RETURNING id`,
		a.Company, a.CompanyKey, a.Role, a.RoleKey, a.Status, a.AppliedAt, a.StatusUpdatedAt, a.Source, a.Notes, a.ResumeID, a.Interviewed, a.PostingURL,
	).Scan(&a.ID)
}

// ApplyEvent records an email event against an application. Status only moves if the
// event is at least as new as the last status change, so a manual edit is not undone by
// an older email, but a newer email (e.g. a rejection after an interview) still applies.
// "applied" events never change status; they only fill in role and pull applied_at back.
func ApplyEvent(ctx context.Context, q Q, appID int64, kind string, at time.Time, role, roleKey string) error {
	if role != "" {
		if _, err := q.ExecContext(ctx, `UPDATE applications SET role=$2, role_key=$3, updated_at=now()
			WHERE id=$1 AND role=''`, appID, role, roleKey); err != nil {
			return err
		}
	}
	var status string
	switch kind {
	case "applied":
		_, err := q.ExecContext(ctx, `UPDATE applications SET applied_at=LEAST(applied_at,$2), updated_at=now() WHERE id=$1`, appID, at)
		return err
	case "rejected":
		status = "rejected"
	case "interview":
		status = "interviewing"
		if _, err := q.ExecContext(ctx, `UPDATE applications SET interviewed=true, updated_at=now() WHERE id=$1`, appID); err != nil {
			return err
		}
	default:
		return nil
	}
	_, err := q.ExecContext(ctx, `UPDATE applications SET status=$2, status_updated_at=$3, updated_at=now()
		WHERE id=$1 AND status_updated_at <= $3`, appID, status, at)
	return err
}

type ListFilter struct {
	Status string // "", a status, or "stale"
	Search string
	Sort   string // a key of SortColumns; "" means applied date
	Desc   bool
	Resume string // "", "none", or a resume id
}

// SortColumns are the columns the dashboard can sort by.
var SortColumns = map[string]bool{
	"company": true, "role": true, "status": true, "applied": true,
	"days": true, "activity": true, "emails": true, "resume": true,
}

// orderBy builds the ORDER BY clause from whitelisted column names only.
// staleArg is the placeholder holding STALE_DAYS, used to rank "No response".
func orderBy(f ListFilter, staleArg string) string {
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}
	flip := map[string]string{"ASC": "DESC", "DESC": "ASC"}[dir]
	var expr string
	switch f.Sort {
	case "company":
		expr = "lower(a.company) " + dir
	case "role":
		// Blank roles always last.
		expr = "(a.role = '') ASC, lower(a.role) " + dir + ", lower(a.company) ASC"
	case "status":
		// Pipeline order: offer, interviewing, waiting, no response, rejected, withdrawn.
		expr = `CASE a.status WHEN 'offer' THEN 1 WHEN 'interviewing' THEN 2
			WHEN 'applied' THEN CASE WHEN a.applied_at < now() - make_interval(days => ` + staleArg + `) THEN 4 ELSE 3 END
			WHEN 'rejected' THEN 5 ELSE 6 END ` + dir + `, a.applied_at DESC`
	case "days":
		// More days since applying = older applied date.
		expr = "a.applied_at " + flip
	case "activity":
		expr = "GREATEST(a.status_updated_at, a.applied_at, COALESCE(max(m.received_at), a.applied_at)) " + dir
	case "emails":
		expr = "count(m.id) " + dir + ", a.applied_at DESC"
	case "resume":
		// Applications with no resume set always last.
		expr = `(a.resume_id IS NULL) ASC,
			lower((SELECT r.name FROM resumes r WHERE r.id = a.resume_id)) ` + dir + `, a.applied_at DESC`
	default: // "applied"
		expr = "a.applied_at " + dir
	}
	return expr + ", a.id DESC"
}

func (s *Store) ListApplications(ctx context.Context, f ListFilter, staleDays int) ([]Application, error) {
	where := []string{"TRUE"}
	var args []any
	switch f.Status {
	case "":
	case "stale":
		args = append(args, staleDays)
		where = append(where, fmt.Sprintf("a.status='applied' AND a.applied_at < now() - make_interval(days => $%d)", len(args)))
	case "applied":
		args = append(args, staleDays)
		where = append(where, fmt.Sprintf("a.status='applied' AND a.applied_at >= now() - make_interval(days => $%d)", len(args)))
	default:
		args = append(args, f.Status)
		where = append(where, fmt.Sprintf("a.status=$%d", len(args)))
	}
	if f.Search != "" {
		args = append(args, "%"+f.Search+"%")
		n := len(args)
		where = append(where, fmt.Sprintf("(a.company ILIKE $%d OR a.role ILIKE $%d OR a.notes ILIKE $%d OR a.posting_text ILIKE $%d)", n, n, n, n))
	}
	switch f.Resume {
	case "":
	case "none":
		where = append(where, "a.resume_id IS NULL")
	default:
		if id, err := strconv.ParseInt(f.Resume, 10, 64); err == nil {
			args = append(args, id)
			where = append(where, fmt.Sprintf("a.resume_id=$%d", len(args)))
		}
	}
	order := "a.applied_at DESC, a.id DESC"
	if f.Sort != "" {
		staleArg := ""
		if f.Sort == "status" { // only the status ranking needs STALE_DAYS
			args = append(args, staleDays)
			staleArg = fmt.Sprintf("$%d", len(args))
		}
		order = orderBy(f, staleArg)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+appCols+`, count(m.id),
			GREATEST(a.status_updated_at, a.applied_at, COALESCE(max(m.received_at), a.applied_at))
		FROM applications a LEFT JOIN messages m ON m.application_id=a.id
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY a.id ORDER BY `+order, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Application
	for rows.Next() {
		var a Application
		if err := scanApp(rows, &a, &a.MessageCount, &a.LastActivity); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type Counts struct {
	Total, Applied, Stale, Interviewing, Rejected, Offer, Withdrawn, NeedsReview int
}

func (s *Store) Counts(ctx context.Context, staleDays int) (Counts, error) {
	var c Counts
	err := s.DB.QueryRowContext(ctx, `SELECT
		count(*),
		count(*) FILTER (WHERE status='applied' AND applied_at >= now() - make_interval(days => $1)),
		count(*) FILTER (WHERE status='applied' AND applied_at <  now() - make_interval(days => $1)),
		count(*) FILTER (WHERE status='interviewing'),
		count(*) FILTER (WHERE status='rejected'),
		count(*) FILTER (WHERE status='offer'),
		count(*) FILTER (WHERE status='withdrawn'),
		(SELECT count(*) FROM messages WHERE review_state='needs_review')
		FROM applications`, staleDays).Scan(&c.Total, &c.Applied, &c.Stale, &c.Interviewing, &c.Rejected, &c.Offer, &c.Withdrawn, &c.NeedsReview)
	return c, err
}

func (s *Store) GetApplication(ctx context.Context, id int64) (*Application, error) {
	var a Application
	err := scanApp(s.DB.QueryRowContext(ctx, `SELECT `+appCols+` FROM applications a WHERE a.id=$1`, id), &a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &a, err
}

// UpdateApplication is a manual edit from the dashboard.
func (s *Store) UpdateApplication(ctx context.Context, a *Application) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE applications SET
		company=$2, company_key=$3, role=$4, role_key=$5, notes=$6, applied_at=$7,
		status_updated_at = CASE WHEN status <> $8 THEN now() ELSE status_updated_at END,
		status=$8, resume_id=$9, interviewed = ($10 OR $8 IN ('interviewing','offer')), updated_at=now()
		WHERE id=$1`, a.ID, a.Company, a.CompanyKey, a.Role, a.RoleKey, a.Notes, a.AppliedAt, a.Status, a.ResumeID, a.Interviewed)
	return err
}

func (s *Store) DeleteApplication(ctx context.Context, id int64) error {
	return s.Tx(ctx, func(q Q) error {
		// Emails linked to a deleted application go back to the review queue.
		if _, err := q.ExecContext(ctx, `UPDATE messages SET review_state='needs_review',
			review_reason='application was deleted', application_id=NULL WHERE application_id=$1`, id); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `DELETE FROM applications WHERE id=$1`, id)
		return err
	})
}

// ---------- messages ----------

type Message struct {
	ID                int64
	GraphID           string
	InternetMessageID string
	ReceivedAt        time.Time
	FromName          string
	FromAddress       string
	Subject           string
	BodyPreview       string
	BodyText          string
	Kind              string
	Company           string
	Role              string
	ATS               string
	ApplicationID     sql.NullInt64
	ReviewState       string
	ReviewReason      string
	Reason            string // why the rules chose Kind
}

// InsertMessage stores a message; inserted is false if it was already stored
// (same Graph id or same Internet Message-ID).
func InsertMessage(ctx context.Context, q Q, m *Message) (inserted bool, err error) {
	var imid any
	if m.InternetMessageID != "" {
		imid = m.InternetMessageID
	}
	err = q.QueryRowContext(ctx, `INSERT INTO messages
		(graph_id, internet_message_id, received_at, from_name, from_address, subject, body_preview,
		 body_text, kind, company, role, ats, application_id, review_state, review_reason, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT DO NOTHING RETURNING id`,
		m.GraphID, imid, m.ReceivedAt, m.FromName, m.FromAddress, m.Subject, m.BodyPreview,
		m.BodyText, m.Kind, m.Company, m.Role, m.ATS, m.ApplicationID, m.ReviewState, m.ReviewReason, m.Reason,
	).Scan(&m.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func MessageExists(ctx context.Context, q Q, graphID string) (bool, error) {
	var ok bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE graph_id=$1)`, graphID).Scan(&ok)
	return ok, err
}

func UpdateMessageReview(ctx context.Context, q Q, id int64, kind, company, role string, appID sql.NullInt64, state, reason string) error {
	_, err := q.ExecContext(ctx, `UPDATE messages SET kind=$2, company=$3, role=$4, application_id=$5,
		review_state=$6, review_reason=$7 WHERE id=$1`, id, kind, company, role, appID, state, reason)
	return err
}

const msgCols = `id, graph_id, COALESCE(internet_message_id,''), received_at, from_name, from_address, subject,
	body_preview, body_text, kind, company, role, ats, application_id, review_state, review_reason, reason`

func scanMsg(sc interface{ Scan(...any) error }, m *Message) error {
	return sc.Scan(&m.ID, &m.GraphID, &m.InternetMessageID, &m.ReceivedAt, &m.FromName, &m.FromAddress,
		&m.Subject, &m.BodyPreview, &m.BodyText, &m.Kind, &m.Company, &m.Role, &m.ATS, &m.ApplicationID,
		&m.ReviewState, &m.ReviewReason, &m.Reason)
}

func (s *Store) listMessages(ctx context.Context, where string, args ...any) ([]Message, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+msgCols+` FROM messages WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := scanMsg(rows, &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) MessagesForApplication(ctx context.Context, appID int64) ([]Message, error) {
	return s.listMessages(ctx, `application_id=$1 ORDER BY received_at`, appID)
}

func (s *Store) ReviewQueue(ctx context.Context) ([]Message, error) {
	return s.listMessages(ctx, `review_state='needs_review' ORDER BY received_at DESC`)
}

func (s *Store) OtherMessages(ctx context.Context, limit int) ([]Message, error) {
	return s.listMessages(ctx, `review_state='ignored' ORDER BY received_at DESC LIMIT $1`, limit)
}

func (s *Store) GetMessage(ctx context.Context, id int64) (*Message, error) {
	var m Message
	err := scanMsg(s.DB.QueryRowContext(ctx, `SELECT `+msgCols+` FROM messages WHERE id=$1`, id), &m)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/lib/pq"
)

// ErrResumeNameTaken is returned when a resume with that name already exists.
var ErrResumeNameTaken = errors.New("a resume with that name already exists")

// ErrResumeInUse is returned when deleting a resume that applications still use.
var ErrResumeInUse = errors.New("this resume is used by applications; archive it instead")

const lastResumeKey = "last_resume_id"

type Resume struct {
	ID          int64
	Name        string
	Notes       string
	Filename    string
	ContentType string
	SizeBytes   int
	Archived    bool
	CreatedAt   time.Time

	// Stats, filled by ListResumes.
	Applications int
	HeardBack    int // got a rejection, an interview or an offer
	Interviews   int // reached an interview at any point
	Offers       int
}

func (r Resume) HeardBackPct() int { return pct(r.HeardBack, r.Applications) }
func (r Resume) InterviewPct() int { return pct(r.Interviews, r.Applications) }
func pct(n, d int) int {
	if d == 0 {
		return 0
	}
	return (n*100 + d/2) / d
}

func isUniqueViolation(err error) bool {
	var pe *pq.Error
	return errors.As(err, &pe) && pe.Code == "23505"
}

func (s *Store) CreateResume(ctx context.Context, r *Resume, data []byte) error {
	r.SizeBytes = len(data)
	err := s.DB.QueryRowContext(ctx, `INSERT INTO resumes (name, notes, filename, content_type, size_bytes, data)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, created_at`,
		r.Name, r.Notes, r.Filename, r.ContentType, r.SizeBytes, data).Scan(&r.ID, &r.CreatedAt)
	if isUniqueViolation(err) {
		return ErrResumeNameTaken
	}
	return err
}

// ListResumes returns resumes with per-resume outcome stats, newest first.
func (s *Store) ListResumes(ctx context.Context, includeArchived bool) ([]Resume, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT r.id, r.name, r.notes, r.filename, r.content_type, r.size_bytes,
			r.archived, r.created_at,
			count(a.id),
			count(a.id) FILTER (WHERE a.status IN ('rejected','interviewing','offer') OR a.interviewed),
			count(a.id) FILTER (WHERE a.status IN ('interviewing','offer') OR a.interviewed),
			count(a.id) FILTER (WHERE a.status = 'offer')
		FROM resumes r
		LEFT JOIN (
			SELECT ap.id, ap.resume_id, ap.status,
				EXISTS (SELECT 1 FROM messages m WHERE m.application_id = ap.id AND m.kind = 'interview') AS interviewed
			FROM applications ap
		) a ON a.resume_id = r.id
		WHERE $1 OR NOT r.archived
		GROUP BY r.id
		ORDER BY r.archived, r.created_at DESC`, includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Resume
	for rows.Next() {
		var r Resume
		if err := rows.Scan(&r.ID, &r.Name, &r.Notes, &r.Filename, &r.ContentType, &r.SizeBytes, &r.Archived,
			&r.CreatedAt, &r.Applications, &r.HeardBack, &r.Interviews, &r.Offers); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResumeFile returns a resume's metadata and file contents.
func (s *Store) ResumeFile(ctx context.Context, id int64) (*Resume, []byte, error) {
	var r Resume
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT id, name, filename, content_type, size_bytes, data
		FROM resumes WHERE id=$1`, id).Scan(&r.ID, &r.Name, &r.Filename, &r.ContentType, &r.SizeBytes, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	return &r, data, err
}

func (s *Store) UpdateResume(ctx context.Context, id int64, name, notes string, archived bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE resumes SET name=$2, notes=$3, archived=$4 WHERE id=$1`, id, name, notes, archived)
	if isUniqueViolation(err) {
		return ErrResumeNameTaken
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteResume(ctx context.Context, id int64) error {
	var used int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM applications WHERE resume_id=$1`, id).Scan(&used); err != nil {
		return err
	}
	if used > 0 {
		return ErrResumeInUse
	}
	_, err := s.DB.ExecContext(ctx, `DELETE FROM resumes WHERE id=$1`, id)
	return err
}

// SetResume assigns a resume to several applications at once (resumeID invalid = clear).
func (s *Store) SetResume(ctx context.Context, appIDs []int64, resumeID sql.NullInt64) (int64, error) {
	if len(appIDs) == 0 {
		return 0, nil
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE applications SET resume_id=$1, updated_at=now() WHERE id = ANY($2)`,
		resumeID, pq.Array(appIDs))
	if err != nil {
		return 0, err
	}
	if resumeID.Valid {
		_ = s.SetLastResume(ctx, resumeID.Int64)
	}
	return res.RowsAffected()
}

// LastResume is the resume most recently picked, used as the default in pickers.
func (s *Store) LastResume(ctx context.Context) int64 {
	v, _ := s.GetState(ctx, lastResumeKey)
	id, _ := strconv.ParseInt(v, 10, 64)
	return id
}

func (s *Store) SetLastResume(ctx context.Context, id int64) error {
	return s.SetState(ctx, lastResumeKey, strconv.FormatInt(id, 10))
}

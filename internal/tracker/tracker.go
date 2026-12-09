// Package tracker turns classified emails into application records.
package tracker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lamers/jobtrack/internal/classify"
	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
)

// ErrDuplicate is returned when the message was already stored.
var ErrDuplicate = errors.New("message already stored")

// Ingest classifies a new email, links it to an application (creating one if needed) and
// stores it, all in one transaction.
func Ingest(ctx context.Context, s *store.Store, m *store.Message) error {
	r := classify.Analyze(m.FromName, m.FromAddress, m.Subject, m.BodyText)
	m.Kind, m.Company, m.Role, m.ATS, m.Reason = r.Kind, r.Company, r.Role, r.ATS, r.Reason

	return s.Tx(ctx, func(q store.Q) error {
		if err := place(ctx, q, m, r.Weak); err != nil {
			return err
		}
		// Remember a link to the posting if the email has one (LinkedIn confirmations
		// always do); the description is fetched in the background after the sync.
		if m.ApplicationID.Valid {
			if u := posting.FindPostingURL(m.BodyText); u != "" {
				if err := store.SetPostingURL(ctx, q, m.ApplicationID.Int64, u, true); err != nil {
					return err
				}
			}
		}
		inserted, err := store.InsertMessage(ctx, q, m)
		if err != nil {
			return err
		}
		if !inserted {
			return ErrDuplicate // rolls back any application changes
		}
		return nil
	})
}

func statusFor(kind string) string {
	switch kind {
	case classify.KindRejected:
		return "rejected"
	case classify.KindInterview:
		return "interviewing"
	}
	return "applied"
}

// place decides which application the message belongs to and sets m.ApplicationID,
// m.ReviewState and m.ReviewReason.
func place(ctx context.Context, q store.Q, m *store.Message, weak bool) error {
	m.ApplicationID = sql.NullInt64{}
	m.ReviewState, m.ReviewReason = "auto", ""

	if m.Company == "" {
		if m.Kind == classify.KindOther {
			m.ReviewState = "ignored"
			return nil
		}
		m.ReviewState, m.ReviewReason = "needs_review", "Couldn't identify the company."
		return nil
	}

	apps, err := store.FindApplicationsByCompany(ctx, q, classify.Key(m.Company))
	if err != nil {
		return err
	}
	cands := make([]classify.Candidate, len(apps))
	for i, a := range apps {
		cands[i] = classify.Candidate{RoleKey: a.RoleKey, Open: a.Status != "rejected" && a.Status != "withdrawn"}
	}
	outcome, idx := classify.Match(cands, m.Kind, classify.RoleKey(m.Role))

	if m.Kind == classify.KindOther {
		if outcome == classify.MatchExisting {
			m.ApplicationID = sql.NullInt64{Int64: apps[idx].ID, Valid: true}
		} else {
			m.ReviewState = "ignored"
		}
		return nil
	}
	if weak {
		m.ReviewState, m.ReviewReason = "needs_review", "Looks like a rejection, but only from soft wording. Please confirm."
		return nil
	}

	switch outcome {
	case classify.MatchExisting:
		a := apps[idx]
		m.ApplicationID = sql.NullInt64{Int64: a.ID, Valid: true}
		return store.ApplyEvent(ctx, q, a.ID, m.Kind, m.ReceivedAt, m.Role, classify.RoleKey(m.Role))
	case classify.MatchNew:
		id, err := createFromMessage(ctx, q, m)
		if err != nil {
			return err
		}
		m.ApplicationID = sql.NullInt64{Int64: id, Valid: true}
		return nil
	default:
		m.ReviewState = "needs_review"
		m.ReviewReason = fmt.Sprintf("You have %d applications at %s and the email doesn't say which role it's about.", len(apps), m.Company)
		return nil
	}
}

func createFromMessage(ctx context.Context, q store.Q, m *store.Message) (int64, error) {
	a := &store.Application{
		Company:         m.Company,
		CompanyKey:      classify.Key(m.Company),
		Role:            m.Role,
		RoleKey:         classify.RoleKey(m.Role),
		Status:          statusFor(m.Kind),
		AppliedAt:       m.ReceivedAt,
		StatusUpdatedAt: m.ReceivedAt,
		Source:          "email",
	}
	if m.Kind != classify.KindApplied {
		noun := map[string]string{classify.KindRejected: "a rejection", classify.KindInterview: "an interview"}[m.Kind]
		a.Notes = "Created from " + noun + " email; no confirmation email was found, so the applied date is approximate."
	}
	if err := store.CreateApplication(ctx, q, a); err != nil {
		return 0, err
	}
	return a.ID, nil
}

// Resolve applies a manual decision from the review queue. appID > 0 links to that
// application; appID == 0 creates a new one. ignore marks the email as not relevant.
func Resolve(ctx context.Context, s *store.Store, msgID int64, kind, company, role string, appID int64, ignore bool) error {
	m, err := s.GetMessage(ctx, msgID)
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(q store.Q) error {
		if ignore {
			return store.UpdateMessageReview(ctx, q, m.ID, m.Kind, m.Company, m.Role, sql.NullInt64{}, "ignored", "")
		}
		switch kind {
		case classify.KindApplied, classify.KindRejected, classify.KindInterview, classify.KindOther:
		default:
			return fmt.Errorf("invalid kind %q", kind)
		}
		m.Kind, m.Company, m.Role = kind, company, role
		var link sql.NullInt64
		if appID > 0 {
			link = sql.NullInt64{Int64: appID, Valid: true}
			if err := store.ApplyEvent(ctx, q, appID, kind, m.ReceivedAt, role, classify.RoleKey(role)); err != nil {
				return err
			}
		} else {
			if company == "" {
				return errors.New("company is required to create an application")
			}
			if kind == classify.KindOther {
				return errors.New(`choose an existing application for an "other" email, or ignore it`)
			}
			id, err := createFromMessage(ctx, q, m)
			if err != nil {
				return err
			}
			link = sql.NullInt64{Int64: id, Valid: true}
		}
		return store.UpdateMessageReview(ctx, q, m.ID, kind, company, role, link, "manual", "")
	})
}

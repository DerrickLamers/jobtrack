package tracker

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/lamers/jobtrack/internal/classify"
	"github.com/lamers/jobtrack/internal/store"
)

const rulesVersionKey = "rules_version"

// RecheckResult summarises a re-run of the rules over stored emails.
type RecheckResult struct {
	Checked, Changed, AppsUpdated int
	Skipped                       bool // rules already current
}

// Recheck re-applies the current classification rules to stored emails when the rules
// have changed since they were last applied. Only emails the rules placed on their own
// ("auto") are touched; anything you resolved by hand is left alone.
//
// For each application whose emails changed type, it recomputes:
//   - status, but only if the current status was set by an email (a status you set by
//     hand is kept): the newest rejection or interview email wins, otherwise Applied;
//   - the "reached interview" flag, from its status and remaining interview emails.
func Recheck(ctx context.Context, s *store.Store) (RecheckResult, error) {
	var res RecheckResult
	v, err := s.GetState(ctx, rulesVersionKey)
	if err != nil {
		return res, err
	}
	if n, _ := strconv.Atoi(v); n >= classify.RulesVersion {
		res.Skipped = true
		return res, nil
	}

	err = s.Tx(ctx, func(q store.Q) error {
		rows, err := q.QueryContext(ctx, `SELECT id, from_name, from_address, subject, body_text, kind, application_id
			FROM messages WHERE review_state = 'auto'`)
		if err != nil {
			return err
		}
		type change struct {
			id     int64
			kind   string
			reason string
			weak   bool
		}
		var changes []change
		var reasons []change
		affected := map[int64]bool{}
		for rows.Next() {
			var id int64
			var fromName, fromAddr, subject, body, kind string
			var appID sql.NullInt64
			if err := rows.Scan(&id, &fromName, &fromAddr, &subject, &body, &kind, &appID); err != nil {
				rows.Close()
				return err
			}
			res.Checked++
			r := classify.Analyze(fromName, fromAddr, subject, body)
			if r.Kind != kind {
				changes = append(changes, change{id, r.Kind, r.Reason, r.Weak})
				if appID.Valid {
					affected[appID.Int64] = true
				}
			} else {
				reasons = append(reasons, change{id: id, reason: r.Reason})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, c := range changes {
			state, why := "auto", ""
			if c.weak {
				state, why = "needs_review", "Looks like a rejection, but only from soft wording. Please confirm."
			}
			if _, err := q.ExecContext(ctx, `UPDATE messages SET kind=$2, reason=$3, review_state=$4, review_reason=$5 WHERE id=$1`,
				c.id, c.kind, c.reason, state, why); err != nil {
				return err
			}
		}
		for _, c := range reasons {
			if _, err := q.ExecContext(ctx, `UPDATE messages SET reason=$2 WHERE id=$1`, c.id, c.reason); err != nil {
				return err
			}
		}
		res.Changed = len(changes)

		for appID := range affected {
			// Was the current status set by one of this application's emails?
			if _, err := q.ExecContext(ctx, `
				WITH latest AS (
					SELECT kind, received_at FROM messages
					WHERE application_id = $1 AND kind IN ('rejected','interview')
					  AND review_state IN ('auto','manual')
					ORDER BY received_at DESC LIMIT 1
				)
				UPDATE applications a SET
					status = COALESCE((SELECT CASE kind WHEN 'rejected' THEN 'rejected' ELSE 'interviewing' END FROM latest), 'applied'),
					status_updated_at = COALESCE((SELECT received_at FROM latest), a.applied_at),
					updated_at = now()
				WHERE a.id = $1
				  AND a.status IN ('applied','interviewing','rejected')
				  AND EXISTS (SELECT 1 FROM messages m WHERE m.application_id = a.id
				              AND m.received_at = a.status_updated_at)`, appID); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, `UPDATE applications a SET interviewed =
					a.status IN ('interviewing','offer')
					OR EXISTS (SELECT 1 FROM messages m WHERE m.application_id = a.id AND m.kind = 'interview'
					           AND m.review_state IN ('auto','manual'))
				WHERE a.id = $1`, appID); err != nil {
				return err
			}
			res.AppsUpdated++
		}
		_, err = q.ExecContext(ctx, `INSERT INTO sync_state(key,value,updated_at) VALUES ($1,$2,now())
			ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`,
			rulesVersionKey, strconv.Itoa(classify.RulesVersion))
		return err
	})
	return res, err
}

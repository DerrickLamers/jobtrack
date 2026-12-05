package classify

// Candidate is an existing application at the same company.
type Candidate struct {
	RoleKey string
	Open    bool // not rejected / withdrawn
}

// MatchOutcome says what to do with an email given the applications already on file
// for its company.
type MatchOutcome int

const (
	MatchNew       MatchOutcome = iota // create a new application
	MatchExisting                      // link to Candidates[Index]
	MatchAmbiguous                     // can't tell: send to review
)

const roleMatchThreshold = 0.6

// Match picks the application an email belongs to.
func Match(cands []Candidate, kind, roleKey string) (MatchOutcome, int) {
	if len(cands) == 0 {
		return MatchNew, -1
	}

	if roleKey != "" {
		best, bestSim := -1, 0.0
		for i, c := range cands {
			if s := RoleSimilarity(roleKey, c.RoleKey); s > bestSim {
				best, bestSim = i, s
			}
		}
		if bestSim >= roleMatchThreshold {
			return MatchExisting, best
		}
		// An application with no role on file at this company absorbs the email.
		blank := -1
		for i, c := range cands {
			if c.RoleKey == "" {
				if blank >= 0 {
					return MatchAmbiguous, -1
				}
				blank = i
			}
		}
		if blank >= 0 {
			return MatchExisting, blank
		}
		// Only one application here and the titles are loosely similar (role
		// extraction is imperfect): treat it as the same one.
		if len(cands) == 1 && bestSim >= 0.3 {
			return MatchExisting, 0
		}
		// A different role at the same company.
		return MatchNew, -1
	}

	// No role in the email.
	if len(cands) == 1 {
		return MatchExisting, 0
	}
	if kind == KindRejected || kind == KindInterview || kind == KindOther {
		open := -1
		for i, c := range cands {
			if c.Open {
				if open >= 0 {
					return MatchAmbiguous, -1
				}
				open = i
			}
		}
		if open >= 0 {
			return MatchExisting, open
		}
	}
	return MatchAmbiguous, -1
}

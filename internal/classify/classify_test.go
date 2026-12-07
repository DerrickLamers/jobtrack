package classify

import "testing"

func TestAnalyze(t *testing.T) {
	cases := []struct {
		name                     string
		fromName, fromAddr, subj string
		body                     string
		kind, company, role, ats string
	}{
		{
			name:     "greenhouse confirmation",
			fromName: "Inductive Automation", fromAddr: "no-reply@us.greenhouse-mail.io",
			subj: "Thank you for applying to Inductive Automation",
			body: "Hi Derrick,\n\nThank you for your interest in Inductive Automation! We wanted to let you know we received your application for Senior Cloud Engineer I, and we are delighted that you would consider joining our team.\n\nOur team will review your application and will be in touch if your qualifications match our needs for the role.",
			kind: KindApplied, company: "Inductive Automation", role: "Senior Cloud Engineer I", ats: "Greenhouse",
		},
		{
			name:     "lever rejection",
			fromName: "Expo", fromAddr: "no-reply@hire.lever.co",
			subj: "Your application to Expo",
			body: "Hi Derrick,\n\nThank you for your interest in the Infrastructure Engineer role at Expo. After careful consideration, we have decided to move forward with other candidates whose experience more closely aligns with our needs at this time.\n\nWe wish you the best in your search.",
			kind: KindRejected, company: "Expo", role: "Infrastructure Engineer", ats: "Lever",
		},
		{
			name:     "linkedin easy apply",
			fromName: "LinkedIn", fromAddr: "jobs-noreply@linkedin.com",
			subj: "Derrick, your application was sent to Magna Legal Services",
			body: "Your application was sent to Magna Legal Services\n\nSenior Cloud Solutions Architect\nMagna Legal Services · Remote\nApplied on November 12, 2026",
			kind: KindApplied, company: "Magna Legal Services", role: "Senior Cloud Solutions Architect", ats: "LinkedIn",
		},
		{
			name:     "linkedin viewed is not a confirmation",
			fromName: "LinkedIn", fromAddr: "jobs-noreply@linkedin.com",
			subj: "Your application was viewed by Morpho",
			body: "Morpho viewed your application for Corporate IT Engineer.",
			kind: KindOther, company: "", role: "Corporate IT Engineer", ats: "LinkedIn",
		},
		{
			name:     "workday confirmation",
			fromName: "Everus", fromAddr: "everus@myworkday.com",
			subj: "Thank you for applying!",
			body: "Dear Derrick,\n\nThank you for applying to the Systems Architect position at Everus. We have received your application and our recruiting team will review it.",
			kind: KindApplied, company: "Everus", role: "Systems Architect", ats: "Workday",
		},
		{
			name:     "workday with no display name uses tenant",
			fromName: "", fromAddr: "everus@myworkday.com",
			subj: "Application received",
			body: "We have received your application.",
			kind: KindApplied, company: "Everus", role: "", ats: "Workday",
		},
		{
			name:     "ashby interview invite",
			fromName: "1Password Recruiting", fromAddr: "no-reply@ashbyhq.com",
			subj: "Interview invitation: Staff IT Engineer",
			body: "Hi Derrick, thanks for applying to the Staff IT Engineer role. We'd like to invite you to interview. Please share your availability using the link below.",
			kind: KindInterview, company: "1Password", role: "Staff IT Engineer", ats: "Ashby",
		},
		{
			name:     "recruiter direct rejection",
			fromName: "Jane Smith", fromAddr: "jsmith@agelessrx.com",
			subj: "Re: Senior IT Systems Administrator",
			body: "Hi Derrick,\n\nThanks for taking the time to speak with us. Unfortunately we have decided not to move forward with your candidacy at this time.",
			kind: KindRejected, company: "Agelessrx", role: "Senior IT Systems Administrator", ats: "",
		},
		{
			name:     "confirmation that says unfortunately",
			fromName: "Resultant Talent Acquisition", fromAddr: "notifications@resultant.icims.com",
			subj: "Thank you for your application",
			body: "Thank you for your interest in the Senior Client Architect position at Resultant. Unfortunately, due to the high volume of applications, we are unable to respond to every applicant individually. We will keep your resume on file.",
			kind: KindApplied, company: "Resultant", role: "Senior Client Architect", ats: "iCIMS",
		},
		{
			name:     "regret to inform with req id",
			fromName: "Emergent Software Careers", fromAddr: "careers@emergentsoftware.net",
			subj: "Senior Modern Work Engineer (R-10423) - Emergent Software",
			body: "Dear Derrick, we regret to inform you that the position has been filled.",
			kind: KindRejected, company: "Emergent Software", role: "Senior Modern Work Engineer", ats: "",
		},
		// Derrick's real false positives (Dec 2026): confirmations that describe future steps.
		{
			name:     "elicit confirmation mentioning a phone screen",
			fromName: "Elicit", fromAddr: "no-reply@ashbyhq.com",
			subj: "Thanks for applying at Elicit!",
			body: "Hi Derrick,\r\n\r\nThank you for applying to Elicit. Your application has been received. We will do our best to review it right away. If your experience is a match, we'll reach out to schedule a phone screen.",
			kind: KindApplied, company: "Elicit", role: "", ats: "Ashby",
		},
		{
			name:     "frankenmuth confirmation asking about availability later",
			fromName: "Frankenmuth Insurance", fromAddr: "careers@fmins.com",
			subj: "Thank you for applying to Frankenmuth Insurance",
			body: "Dear Derrick,We are delighted to have received your application for the position of IT Manager - Enterprise Infrastructure. Should your qualifications match our needs, we will contact you to ask about your availability for an interview.",
			kind: KindApplied, company: "Frankenmuth Insurance", role: "IT Manager - Enterprise Infrastructure", ats: "",
		},
		{
			name:     "prowess confirmation describing the process",
			fromName: "Prowess Consulting", fromAddr: "jobs@prowessconsulting.com",
			subj: "Derrick, we've received your resume",
			body: "Hello Derrick,\r\n\r\nThank you for your interest in Prowess Consulting. We have received your resume and will be reviewing it shortly. Our process typically includes a phone screen and a technical interview.",
			kind: KindApplied, company: "Prowess Consulting", role: "", ats: "",
		},
		{
			name:     "velocity confirmation, qualified candidates contacted",
			fromName: "Velocity Careers", fromAddr: "careers@velocitymsc.com",
			subj: "Thank you for applying to Velocity A Managed Services Company!",
			body: "Dear Derrick,\r\n\r\nThank you for considering Velocity in your job search. We have received your application for our Senior Systems Engineer position. Qualified candidates will be contacted to schedule an interview.",
			kind: KindApplied, company: "Velocity A Managed Services Company", role: "Senior Systems Engineer", ats: "",
		},
		{
			name:     "walker & dunlop confirmation, if selected",
			fromName: "Walker & Dunlop", fromAddr: "noreply@myworkday.com",
			subj: "Thank You for Applying",
			body: "Dear Derrick,\r\n\r\nThank you for your interest in Walker & Dunlop. We are always looking for talented and innovative people. If selected to move forward, a recruiter will contact you to find a time to chat.",
			kind: KindApplied, company: "Walker & Dunlop", role: "", ats: "Workday",
		},
		{
			name:     "conditional interview line without a confirmation subject",
			fromName: "Acme", fromAddr: "no-reply@hire.lever.co",
			subj: "Your application",
			body: "Thanks for applying. If your background fits, we'll reach out to set up a call.",
			kind: KindApplied, company: "Acme", role: "", ats: "Lever",
		},
		{
			name:     "emergent online assessment invite is a next step",
			fromName: "Emergent Software", fromAddr: "careers@emergentsoftware.net",
			subj: "Emergent's Online Assessment Invite",
			body: "Hi Derrick,\r\n\r\nThanks for applying to our Senior Modern Work Engineer job posting. After reviewing your application, we would like to invite you to complete an online assessment.",
			kind: KindInterview, company: "Emergent Software", role: "Senior Modern Work Engineer", ats: "",
		},
		{
			name:     "assessment reminder with no phrase in the body",
			fromName: "Emergent Software", fromAddr: "careers@emergentsoftware.net",
			subj: "Online Assessment Reminder",
			body: "Hi Derrick,\r\n\r\nI wanted to make sure you saw the previous message regarding our assessment.\r\n\r\nLook in your spam folder.",
			kind: KindInterview, company: "Emergent Software", role: "", ats: "",
		},
		{
			name:     "job board invite to apply is not an interview",
			fromName: "Indeed", fromAddr: "alert@indeed.com",
			subj: "You're invited to apply: Systems Administrator",
			body: "An employer thinks you'd be a great fit. Apply now.",
			kind: KindOther, company: "", role: "", ats: "Indeed",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Analyze(c.fromName, c.fromAddr, c.subj, c.body)
			if r.Kind != c.kind {
				t.Errorf("kind = %q (%s), want %q", r.Kind, r.Reason, c.kind)
			}
			if r.Company != c.company {
				t.Errorf("company = %q, want %q", r.Company, c.company)
			}
			if r.Role != c.role {
				t.Errorf("role = %q, want %q", r.Role, c.role)
			}
			if r.ATS != c.ats {
				t.Errorf("ats = %q, want %q", r.ATS, c.ats)
			}
		})
	}
}

func TestKey(t *testing.T) {
	for in, want := range map[string]string{
		"Inductive Automation, LLC": "inductiveautomation",
		"inductiveautomation":       "inductiveautomation",
		"The Home Depot, Inc.":      "homedepot",
		"AgelessRx":                 "agelessrx",
		"1Password":                 "1password",
	} {
		if got := Key(in); got != want {
			t.Errorf("Key(%q) = %q, want %q", in, got, want)
		}
	}
	if RoleKey("Sr. Systems Admin") != RoleKey("Senior Systems Administrator") {
		t.Errorf("role abbreviations should normalise: %q vs %q", RoleKey("Sr. Systems Admin"), RoleKey("Senior Systems Administrator"))
	}
}

func TestMatch(t *testing.T) {
	two := []Candidate{
		{RoleKey: RoleKey("Senior Cloud Engineer I"), Open: true},
		{RoleKey: RoleKey("IT Manager"), Open: false},
	}
	tests := []struct {
		name  string
		cands []Candidate
		kind  string
		role  string
		out   MatchOutcome
		idx   int
	}{
		{"no apps", nil, KindRejected, "", MatchNew, -1},
		{"same role", two, KindRejected, "Senior Cloud Engineer 1", MatchExisting, 0},
		{"different role is new app", two, KindApplied, "Network Architect", MatchNew, -1},
		{"no role picks only open app", two, KindRejected, "", MatchExisting, 0},
		{"single app, no role", two[:1], KindRejected, "", MatchExisting, 0},
		{"blank role absorbs", []Candidate{{RoleKey: "", Open: true}}, KindApplied, "Systems Architect", MatchExisting, 0},
		{"two open, no role", []Candidate{{RoleKey: "a b", Open: true}, {RoleKey: "c d", Open: true}}, KindRejected, "", MatchAmbiguous, -1},
		{"duplicate confirmation, no role, two apps", two, KindApplied, "", MatchAmbiguous, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, idx := Match(tt.cands, tt.kind, RoleKey(tt.role))
			if out != tt.out || idx != tt.idx {
				t.Errorf("Match = (%v,%d), want (%v,%d)", out, idx, tt.out, tt.idx)
			}
		})
	}
}

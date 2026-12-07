package classify

import (
	"regexp"
	"strings"
	"unicode"
)

// atsDomains maps sender domains to applicant tracking systems / job boards.
var atsDomains = []struct {
	suffix, name string
	board        bool // job board: sender name is the board, not the employer
}{
	{"greenhouse.io", "Greenhouse", false}, {"greenhouse-mail.io", "Greenhouse", false},
	{"lever.co", "Lever", false}, {"ashbyhq.com", "Ashby", false},
	{"myworkday.com", "Workday", false}, {"workday.com", "Workday", false},
	{"icims.com", "iCIMS", false}, {"smartrecruiters.com", "SmartRecruiters", false},
	{"jobvite.com", "Jobvite", false}, {"workablemail.com", "Workable", false}, {"workable.com", "Workable", false},
	{"bamboohr.com", "BambooHR", false}, {"paylocity.com", "Paylocity", false}, {"adp.com", "ADP", false},
	{"ultipro.com", "UKG", false}, {"ukg.com", "UKG", false}, {"successfactors.com", "SuccessFactors", false},
	{"successfactors.eu", "SuccessFactors", false}, {"taleo.net", "Taleo", false}, {"oraclecloud.com", "Oracle", false},
	{"applytojob.com", "JazzHR", false}, {"jazzhr.com", "JazzHR", false}, {"rippling.com", "Rippling", false},
	{"rippling-mail.com", "Rippling", false}, {"breezy.hr", "Breezy", false}, {"recruitee.com", "Recruitee", false},
	{"teamtailor.com", "Teamtailor", false}, {"teamtailor-mail.com", "Teamtailor", false}, {"dover.com", "Dover", false},
	{"pinpointhq.com", "Pinpoint", false}, {"gem.com", "Gem", false}, {"hireology.com", "Hireology", false},
	{"paycom.com", "Paycom", false}, {"paycomonline.net", "Paycom", false}, {"dayforce.com", "Dayforce", false},
	{"ceridian.com", "Dayforce", false}, {"avature.net", "Avature", false}, {"eightfold.ai", "Eightfold", false},
	{"phenom.com", "Phenom", false}, {"phenompeople.com", "Phenom", false}, {"comeet.co", "Comeet", false},
	{"linkedin.com", "LinkedIn", true}, {"indeed.com", "Indeed", true}, {"indeedemail.com", "Indeed", true},
	{"ziprecruiter.com", "ZipRecruiter", true}, {"dice.com", "Dice", true}, {"wellfound.com", "Wellfound", true},
	{"angel.co", "Wellfound", true}, {"glassdoor.com", "Glassdoor", true}, {"builtin.com", "Built In", true},
	{"talenthop.com", "TalentHop", true}, {"hired.com", "Hired", true}, {"otta.com", "Otta", true},
	{"welcometothejungle.com", "Welcome to the Jungle", true}, {"monster.com", "Monster", true},
	{"careerbuilder.com", "CareerBuilder", true}, {"simplyhired.com", "SimplyHired", true},
}

var freemail = map[string]bool{
	"gmail.com": true, "outlook.com": true, "hotmail.com": true, "yahoo.com": true, "icloud.com": true,
	"me.com": true, "aol.com": true, "live.com": true, "msn.com": true, "proton.me": true, "protonmail.com": true,
}

func domainOf(addr string) string {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		return addr[i+1:]
	}
	return ""
}

func atsInfo(addr string) (name string, board bool) {
	d := domainOf(addr)
	for _, a := range atsDomains {
		if d == a.suffix || strings.HasSuffix(d, "."+a.suffix) {
			return a.name, a.board
		}
	}
	return "", false
}

func detectATS(addr string) string { n, _ := atsInfo(addr); return n }

// registrable returns the "company" label of a domain: careers.acme.co.uk -> acme.
func registrable(domain string) string {
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return domain
	}
	i := len(labels) - 2
	if len(labels) >= 3 && len(labels[len(labels)-1]) == 2 {
		switch labels[i] {
		case "co", "com", "org", "net", "ac", "gov":
			i--
		}
	}
	return labels[i]
}

// ---------- patterns ----------

const (
	piece = `[^.,;:!?\n"()|\[\]<>]`
	// Where a captured company name stops.
	companyEnd = `(?:\s*[.,;:!?\n"()|\[\]<>]|\s+[-–]\s|\s+(?:has|have|was|is|are|were|we|and|for|in|on|through|via|team|today|recently|position|role)\b|\s*$)`
)

var (
	// "application for Senior Cloud Engineer at Acme", "applying to the X role with Acme",
	// "interest in the X position at Acme"
	reRoleAtCompany = regexp.MustCompile(`(?i)\b(?:application|applying|applied|interest)\s+(?:for|to|in)\s+(?:the\s+|our\s+|a\s+|an\s+)?(?:position\s+of\s+|role\s+of\s+)?(?P<role>` + piece + `{3,90}?)\s+(?:(?:position|role|job|opening|opportunity)\s+)?(?:at|with)\s+(?P<company>` + piece + `{2,60}?)` + companyEnd)

	// LinkedIn / Indeed: "Your application was sent to Acme"
	reSentTo = regexp.MustCompile(`(?i)\bapplication\s+(?:was|has\s+been)\s+(?:sent|submitted)\s+to\s+(?P<company>` + piece + `{2,60}?)` + companyEnd)

	// "Thank you for applying to Acme", "interest in joining Acme" (capitalised word required)
	reApplyingTo = regexp.MustCompile(`(?i:thank(?:s|\s+you)\s+for\s+(?:applying|your\s+application|your\s+interest)|interest\s+in|applying|application)\s+(?i:to|at|with|in)\s+(?i:joining\s+|working\s+(?:at|with)\s+)?(?P<company>[A-Z0-9]` + piece + `{1,60}?)` + companyEnd)

	// "Position: Senior Cloud Engineer", "Job Title - Systems Engineer"
	reRoleLabel = regexp.MustCompile(`(?im)^\s*(?:position|role|job|job\s+title|position\s+title|requisition)\s*(?:title)?\s*[:\-]\s*(?P<role>[^\n]{3,90})$`)

	// "for the Senior Cloud Engineer position"
	reTheRole = regexp.MustCompile(`(?i)\b(?:for|regarding|about|to|in)\s+the\s+(?P<role>` + piece + `{3,90}?)\s+(?:position|role|opening|job|opportunity)\b`)

	// "application for Senior Cloud Engineer" (no company)
	reApplicationFor = regexp.MustCompile(`(?i)\b(?:application|applying|applied)\s+(?:for|to)\s+(?:the\s+)?(?P<role>` + piece + `{3,90}?)(?:\s+(?:position|role|job|opening)\b|\s*[.,;:!?\n"()|]|\s+[-–]\s|\s*$)`)

	// Subject lines like "Senior Cloud Engineer - Acme" or "Acme | Senior Cloud Engineer"
	reSubjectSplit = regexp.MustCompile(`^\s*(?P<a>[^|\-–:]{2,90}?)\s+[|\-–]\s+(?P<b>[^|\-–:]{2,90}?)\s*$`)

	rePositionOf = regexp.MustCompile(`(?i)\b(?:position|role)\s+of\s+(?P<role>[^.\n!?;]{3,90}?)\s*(?:[.!?;\n]|\s+(?:at|with)\s|$)`)

	reReplyPrefix = regexp.MustCompile(`(?i)^\s*(?:(?:re|fw|fwd)\s*:\s*)+`)

	reReqID     = regexp.MustCompile(`(?i)\s*(?:\(\s*(?:req(?:uisition)?\s*(?:id)?\s*[:#]?\s*)?[A-Z]{0,4}-?\d{3,}[^)]*\)|\[\s*[A-Z]{0,4}-?\d{3,}\s*\]|#\s*\d{3,}|\b(?:req(?:uisition)?\s*(?:id)?|job\s*id)\s*[:#]?\s*[A-Z]{0,4}-?\d{3,})`)
	reTrailWork = regexp.MustCompile(`(?i)\s*[-–(,]\s*(?:remote|hybrid|on-?site|us|usa|united states)\)?\s*$`)
)

var roleWords = regexp.MustCompile(`(?i)\b(?:engineer|engineering|administrator|admin|manager|architect|analyst|developer|specialist|director|lead|technician|consultant|sre|devops|support|officer|coordinator|designer|scientist|operations|infrastructure|sysadmin|associate|intern|head of|vp|president|programmer|tech|it)\b`)

var notCompany = map[string]bool{
	"us": true, "our team": true, "our company": true, "you": true, "the team": true, "them": true,
	"this position": true, "this role": true, "the position": true, "the role": true, "a position": true,
	"your application": true, "our organization": true, "our open": true, "this opportunity": true,
}

// extract returns the best guess at company and role.
func extract(fromName, fromAddr, subject, body, ats string) (company, role string) {
	_, board := atsInfo(fromAddr)
	texts := []string{cleanText(subject), cleanText(firstN(body, 4000))}

	var textCompany string
	setRole := func(s string) {
		if role == "" {
			role = cleanRole(s)
		}
	}
	setCompany := func(s string) bool {
		s = cleanCompany(s)
		if s == "" || notCompany[strings.ToLower(s)] {
			return false
		}
		if roleWords.MatchString(s) && !strings.Contains(strings.ToLower(s), " inc") {
			// Looks like a job title, not a company.
			setRole(s)
			return false
		}
		if textCompany == "" {
			textCompany = s
		}
		return true
	}

	for _, t := range texts {
		// "the position of IT Manager - Enterprise Infrastructure." keeps the full title.
		if m := rePositionOf.FindStringSubmatch(t); m != nil {
			setRole(m[rePositionOf.SubexpIndex("role")])
		}
		if m := reRoleAtCompany.FindStringSubmatch(t); m != nil {
			if setCompany(m[reRoleAtCompany.SubexpIndex("company")]) {
				setRole(m[reRoleAtCompany.SubexpIndex("role")])
			}
		}
		if m := reSentTo.FindStringSubmatch(t); m != nil {
			setCompany(m[reSentTo.SubexpIndex("company")])
		}
		for _, m := range reApplyingTo.FindAllStringSubmatch(t, 3) {
			setCompany(m[reApplyingTo.SubexpIndex("company")])
		}
		if m := reRoleLabel.FindStringSubmatch(t); m != nil {
			setRole(m[reRoleLabel.SubexpIndex("role")])
		}
		if m := reTheRole.FindStringSubmatch(t); m != nil {
			if r := m[reTheRole.SubexpIndex("role")]; roleWords.MatchString(r) {
				setRole(r)
			}
		}
		if m := reApplicationFor.FindStringSubmatch(t); m != nil {
			if r := m[reApplicationFor.SubexpIndex("role")]; roleWords.MatchString(r) {
				setRole(r)
			}
		}
	}

	// LinkedIn puts the job title on the line after "Your application was sent to X".
	if role == "" && ats == "LinkedIn" {
		lines := strings.Split(texts[1], "\n")
		for i, l := range lines {
			if reSentTo.MatchString(l) {
				for _, next := range lines[i+1:] {
					if next = strings.TrimSpace(next); next != "" {
						if roleWords.MatchString(next) {
							setRole(next)
						}
						break
					}
				}
				break
			}
		}
	}

	// Subject that is just a job title, e.g. "Re: Senior IT Systems Administrator".
	if role == "" {
		s := reReplyPrefix.ReplaceAllString(texts[0], "")
		if roleWords.MatchString(s) && !isGenericSubject(s) && len(strings.Fields(s)) <= 8 && !strings.ContainsAny(s, "|:-–") {
			setRole(s)
		}
	}

	// "Senior Cloud Engineer - Acme" style subjects.
	if m := reSubjectSplit.FindStringSubmatch(reReqID.ReplaceAllString(texts[0], "")); m != nil {
		a, b := m[reSubjectSplit.SubexpIndex("a")], m[reSubjectSplit.SubexpIndex("b")]
		aRole, bRole := roleWords.MatchString(a), roleWords.MatchString(b)
		switch {
		case aRole && !bRole && !isGenericSubject(b):
			setRole(a)
			if textCompany == "" {
				setCompany(b)
			}
		case bRole && !aRole && !isGenericSubject(a):
			setRole(b)
			if textCompany == "" {
				setCompany(a)
			}
		}
	}

	senderCompany := companyFromSender(fromName, fromAddr, ats, board)
	switch {
	case ats != "" && !board && senderCompany != "":
		// ATS mail: the sender display name is set by the employer and is the most reliable.
		company = senderCompany
	case textCompany != "":
		company = textCompany
	default:
		company = senderCompany
	}
	return company, role
}

func isGenericSubject(s string) bool {
	s = strings.ToLower(s)
	for _, w := range []string{"application", "applying", "thank", "update", "received", "confirmation", "your", "status", "interview"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

var senderNoise = regexp.MustCompile(`(?i)\b(?:recruiting|recruitment|recruiter|hiring\s+team|hiring|talent\s+acquisition|talent\s+team|talent|careers?|jobs?|people\s+(?:team|ops|operations)|hr|human\s+resources|team|notifications?|no-?reply|do\s*not\s*reply|via\s+\S+.*)\b`)

func companyFromSender(fromName, fromAddr, ats string, board bool) string {
	if board {
		return ""
	}
	name := strings.TrimSpace(strings.Trim(fromName, `"'`))
	if ats != "" {
		n := cleanCompany(senderNoise.ReplaceAllString(name, " "))
		if n != "" && !strings.EqualFold(n, ats) && !strings.Contains(n, "@") {
			return n
		}
		// Workday sends from <tenant>@myworkday.com.
		if ats == "Workday" {
			if i := strings.Index(fromAddr, "@"); i > 0 {
				local := strings.ToLower(fromAddr[:i])
				if local != "noreply" && local != "no-reply" && local != "donotreply" {
					return titleCase(local)
				}
			}
		}
		return ""
	}
	d := domainOf(fromAddr)
	if d == "" || freemail[d] {
		return ""
	}
	label := registrable(d)
	// Prefer the display name if it is clearly the company (e.g. "Inductive Automation
	// Recruiting" from inductiveautomation.com), otherwise use the domain.
	if n := cleanCompany(senderNoise.ReplaceAllString(name, " ")); n != "" && Key(n) == Key(label) {
		return n
	}
	return titleCase(label)
}

// ---------- cleaning & keys ----------

func cleanText(s string) string {
	s = normReplacer.Replace(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return strings.Join(lines, "\n")
}

func cleanRole(s string) string {
	s = strings.TrimSpace(s)
	s = reReqID.ReplaceAllString(s, "")
	for {
		t := reTrailWork.ReplaceAllString(s, "")
		if t == s {
			break
		}
		s = t
	}
	for _, pre := range []string{"the ", "our ", "a ", "an ", "position of ", "role of "} {
		if strings.HasPrefix(strings.ToLower(s), pre) {
			s = s[len(pre):]
		}
	}
	s = strings.Trim(s, ` -–:,."'`)
	for _, suf := range []string{" position", " role", " job", " opening", " opportunity"} {
		if strings.HasSuffix(strings.ToLower(s), suf) {
			s = s[:len(s)-len(suf)]
		}
	}
	return strings.TrimSpace(s)
}

func cleanCompany(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, ` -–:,."'!|`)
	low := strings.ToLower(s)
	for _, p := range []string{"the ", "team at ", "team ", "at "} {
		if strings.HasPrefix(low, p) && len(s) > len(p)+1 {
			s, low = s[len(p):], low[len(p):]
		}
	}
	if len(s) < 2 || len(s) > 60 {
		return ""
	}
	return s
}

var legalSuffixes = map[string]bool{
	"inc": true, "incorporated": true, "llc": true, "ltd": true, "limited": true, "corp": true,
	"corporation": true, "co": true, "company": true, "gmbh": true, "plc": true, "lp": true, "llp": true,
	"pllc": true, "pc": true, "sa": true, "ag": true, "bv": true,
}

// Key normalises a company name for matching: lowercase alphanumerics only, legal
// suffixes and a leading "the" removed. "Inductive Automation, LLC" and the domain
// label "inductiveautomation" both become "inductiveautomation".
func Key(s string) string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) > 1 && words[0] == "the" {
		words = words[1:]
	}
	for len(words) > 1 && legalSuffixes[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	return strings.Join(words, "")
}

var roleStop = map[string]bool{"the": true, "a": true, "an": true, "of": true, "and": true, "for": true, "-": true}

var roleAbbrev = map[string]string{
	"sr": "senior", "jr": "junior", "eng": "engineer", "mgr": "manager", "admin": "administrator",
	"sysadmin": "systems administrator", "ii": "2", "iii": "3", "iv": "4", "i": "1",
}

// RoleKey normalises a job title for matching.
func RoleKey(s string) string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	out := make([]string, 0, len(words))
	for _, w := range words {
		if roleStop[w] {
			continue
		}
		if a, ok := roleAbbrev[w]; ok {
			w = a
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// RoleSimilarity is the Jaccard similarity of the two role keys' words.
func RoleSimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, w := range strings.Fields(a) {
		sa[w] = true
	}
	for _, w := range strings.Fields(b) {
		sb[w] = true
	}
	inter := 0
	for w := range sa {
		if sb[w] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func firstN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

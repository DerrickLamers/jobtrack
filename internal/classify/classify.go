// Package classify decides what a job-application email is (confirmation, rejection,
// interview request, other) and pulls out the company and role. It is rule-based so it
// is predictable and testable; anything it can't place goes to the review queue.
package classify

import (
	"regexp"
	"strings"
)

const (
	KindApplied   = "applied"
	KindRejected  = "rejected"
	KindInterview = "interview"
	KindOther     = "other"
)

type Result struct {
	Kind    string
	Company string
	Role    string
	ATS     string
	// Weak is set when the kind was decided on soft signals only.
	Weak   bool
	Reason string
}

var rejectionStrong = []string{
	"not to move forward", "not be moving forward", "not moving forward with your",
	"won't be moving forward", "will not be moving forward", "unable to move forward",
	"decided to move forward with other", "decided to move forward with another",
	"moving forward with other candidates", "move forward with other candidates",
	"moving forward with another candidate", "move forward with another candidate",
	"proceed with other candidates", "proceed with another candidate", "pursue other candidates",
	"decided to pursue other", "decided to pursue another", "pursue candidates whose",
	"not to proceed with your", "not be proceeding", "will not be proceeding", "decided not to proceed",
	"not to progress your", "not be progressing", "will not be progressing", "not progress your application",
	"unable to offer you", "we will not be able to offer", "have not been selected", "were not selected",
	"was not selected", "not been selected", "no longer being considered", "no longer under consideration",
	"position has been filled", "role has been filled", "we have filled", "filled the position", "filled the role",
	"position has been closed", "role has been closed", "decided to close the", "regret to inform",
	"candidates whose qualifications more closely", "candidates whose experience more closely",
	"more closely match", "more closely aligns", "more closely aligned",
	"go in a different direction", "gone in a different direction", "go with another candidate",
	"chosen another candidate", "selected another candidate", "chosen to move forward with",
	"not a fit at this time", "not the right fit at this time", "not be moving you forward",
	"not be advancing", "will not be advancing", "decided not to advance", "not to advance your",
}

var rejectionWeak = []string{
	"unfortunately", "after careful consideration", "keep your resume on file",
	"keep your information on file", "keep your profile on file", "encourage you to apply",
	"wish you the best", "wish you success", "wish you luck", "best of luck in your",
	"future openings", "future opportunities",
}

var interviewPhrases = []string{
	"schedule an interview", "schedule a time", "schedule a call", "schedule a phone",
	"schedule a video", "schedule a meeting", "schedule your interview", "interview invitation",
	"invite you to interview", "invite you to an interview", "invitation to interview",
	"like to interview you", "would like to interview", "next round", "phone screen", "phone screening",
	"set up a call", "set up a time", "find a time", "your availability", "availability for a",
	"calendly.com/", "goodtime.io", "interview has been scheduled", "interview is scheduled",
	"interview confirmation", "interview scheduled", "would like to speak with you",
	"like to chat with you", "would love to chat", "hiring manager would like", "take-home",
	"online assessment", "complete the assessment", "complete an assessment", "technical assessment",
	"coding assessment", "move you forward to", "moving you forward to", "advance you to",
}

var appliedPhrases = []string{
	"thank you for applying", "thanks for applying", "thank you for your application",
	"thanks for your application", "thank you for submitting", "application received",
	"received your application", "receipt of your application", "application has been received",
	"application was received", "application has been submitted", "application was submitted",
	"successfully submitted", "successfully applied", "your application was sent",
	"application was sent to", "we have received your", "we've received your", "confirm that we received",
	"application confirmation", "for applying to", "for applying for", "thank you for your interest in",
	"thanks for your interest in",
}

// RulesVersion changes whenever the classification rules change in a way that should
// be re-applied to emails already stored. The app re-checks stored emails at startup
// when the stored version is older.
const RulesVersion = 2

// Subjects that mark an email as a confirmation, whatever the body goes on to say
// about future steps.
var confirmSubjects = []string{
	"thank you for applying", "thanks for applying", "thank you for your application",
	"thanks for your application", "received your", "application received", "application confirmation",
	"application submitted", "application was sent", "thank you for your interest", "thanks for your interest",
	"for considering", "we got your application",
}

// Subjects that mark an email as a next step (interview or assessment).
var nextStepSubjects = []string{
	"interview", "assessment", "phone screen", "screening call", "availability",
	"let's chat", "lets chat", "schedule a", "scheduling",
}

// Sentences containing these describe what *might* happen ("if you're a fit we'll reach
// out to schedule a phone screen"), so interview phrases inside them don't count.
var conditionalMarkers = []string{
	"if ", "should you", "should your", "should we", "in the event", " may ", " might ",
	"will reach out", "will be reaching out", "will contact", "will be in touch", "we'll reach out",
	"we'll be in touch", "we'll contact", "be contacted", "qualified candidates", "candidates who",
	"candidates whose", "typically", "our process", "process includes", "process consists",
	"what to expect", "next steps include", "next steps may", "selected candidates", "if selected",
}

var sentenceSplit = regexp.MustCompile(`[.!?\n]+`)

// definiteInterviewPhrase returns the first interview phrase found in a sentence that
// isn't describing a hypothetical future step.
func definiteInterviewPhrase(subject, body string) string {
	for _, sent := range sentenceSplit.Split(normReplacer.Replace(subject+"\n"+body), -1) {
		sent = " " + normalize(sent) + " "
		p := containsAny(sent, interviewPhrases)
		if p == "" || containsAny(sent, conditionalMarkers) != "" {
			continue
		}
		return p
	}
	return ""
}

// Analyze classifies one email.
func Analyze(fromName, fromAddr, subject, body string) Result {
	text := normalize(subject + "\n" + body)
	subj := normalize(subject)

	r := Result{ATS: detectATS(fromAddr)}

	strong, weak := 0, 0
	hasUnfortunately := false
	for _, p := range rejectionStrong {
		if strings.Contains(text, p) {
			strong++
		}
	}
	for _, p := range rejectionWeak {
		if strings.Contains(text, p) {
			weak++
			if p == "unfortunately" {
				hasUnfortunately = true
			}
		}
	}
	viewed := strings.Contains(subj, "was viewed")
	confirmSubj := containsAny(subj, confirmSubjects)
	nextStepSubj := containsAny(subj, nextStepSubjects)
	interview := definiteInterviewPhrase(subject, body)
	applied := containsAny(text, appliedPhrases)

	switch {
	case strong > 0:
		r.Kind, r.Reason = KindRejected, "rejection phrase"
	case viewed:
		r.Kind, r.Reason = KindOther, "application-viewed notice"
	case confirmSubj != "" && nextStepSubj == "":
		r.Kind, r.Reason = KindApplied, "confirmation subject: "+confirmSubj
	case interview != "":
		r.Kind, r.Reason = KindInterview, "interview phrase: "+interview
	case nextStepSubj != "" && confirmSubj == "":
		r.Kind, r.Reason = KindInterview, "next-step subject: "+nextStepSubj
	case hasUnfortunately && weak >= 3:
		r.Kind, r.Weak, r.Reason = KindRejected, true, "only soft rejection signals"
	case applied != "":
		r.Kind, r.Reason = KindApplied, "confirmation phrase: "+applied
	default:
		r.Kind, r.Reason = KindOther, "no known pattern"
	}

	r.Company, r.Role = extract(fromName, fromAddr, subject, body, r.ATS)
	return r
}

func containsAny(s string, phrases []string) string {
	for _, p := range phrases {
		if strings.Contains(s, p) {
			return p
		}
	}
	return ""
}

var normReplacer = strings.NewReplacer(
	"’", "'", "‘", "'", "“", `"`, "”", `"`, " ", " ",
	"–", "-", "—", "-", "\r", "",
)

func normalize(s string) string {
	s = strings.ToLower(normReplacer.Replace(s))
	return strings.Join(strings.Fields(s), " ")
}

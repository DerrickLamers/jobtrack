package tracker

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
)

// Integration test: needs a throwaway database, e.g.
// TEST_DATABASE_URL=postgres://postgres@localhost:5432/jobtrack_test?sslmode=disable
func openTestStore(t *testing.T) *store.Store {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP SCHEMA public CASCADE`, `CREATE SCHEMA public`} {
		if _, err := s.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	s, err = store.Open(ctx, url) // re-run migrations on the clean schema
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var base = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

func msg(id string, day int, fromName, fromAddr, subj, body string) *store.Message {
	return &store.Message{
		GraphID: id, InternetMessageID: "<" + id + "@test>", ReceivedAt: base.AddDate(0, 0, day),
		FromName: fromName, FromAddress: fromAddr, Subject: subj, BodyText: body, BodyPreview: body,
	}
}

func appsAt(t *testing.T, s *store.Store, company string) []store.Application {
	t.Helper()
	apps, err := s.ListApplications(context.Background(), store.ListFilter{Search: company}, 30)
	if err != nil {
		t.Fatal(err)
	}
	return apps
}

func ingest(t *testing.T, s *store.Store, m *store.Message) {
	t.Helper()
	if err := Ingest(context.Background(), s, m); err != nil {
		t.Fatalf("ingest %s: %v", m.GraphID, err)
	}
}

func TestLifecycle(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	// Confirmation, then interview request.
	ingest(t, s, msg("ia-1", 0, "Inductive Automation", "no-reply@us.greenhouse-mail.io",
		"Thank you for applying to Inductive Automation",
		"We received your application for Senior Cloud Engineer I, and we are delighted."))
	ingest(t, s, msg("ia-2", 2, "Inductive Automation Recruiting", "no-reply@us.greenhouse-mail.io",
		"Interview with Inductive Automation",
		"Hi Derrick, we'd like to schedule an interview for the Senior Cloud Engineer I position."))
	apps := appsAt(t, s, "Inductive")
	if len(apps) != 1 || apps[0].Status != "interviewing" || apps[0].MessageCount != 2 || apps[0].Role != "Senior Cloud Engineer I" {
		t.Fatalf("inductive: %+v", apps)
	}

	// Duplicate delivery is ignored and changes nothing.
	err := Ingest(ctx, s, msg("ia-1", 0, "x", "y@z.com", "dup", "thank you for applying"))
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("want ErrDuplicate, got %v", err)
	}

	// Rejection with no confirmation on file creates a rejected application.
	ingest(t, s, msg("expo-1", 3, "Expo", "no-reply@hire.lever.co", "Your application to Expo",
		"Thank you for your interest in the Infrastructure Engineer role at Expo. We have decided to move forward with other candidates."))
	apps = appsAt(t, s, "Expo")
	if len(apps) != 1 || apps[0].Status != "rejected" || apps[0].Notes == "" {
		t.Fatalf("expo: %+v", apps)
	}

	// Workday confirmation, then a role-less rejection from the same tenant.
	ingest(t, s, msg("ev-1", 1, "Everus", "everus@myworkday.com", "Thank you for applying!",
		"Thank you for applying to the Systems Architect position at Everus."))
	ingest(t, s, msg("ev-2", 9, "Everus", "everus@myworkday.com", "Application update",
		"Dear Derrick, we regret to inform you that we will not be moving forward with your application."))
	apps = appsAt(t, s, "Everus")
	if len(apps) != 1 || apps[0].Status != "rejected" || apps[0].MessageCount != 2 {
		t.Fatalf("everus: %+v", apps)
	}

	// Unknown sender lands in review; resolving it creates the application.
	m := msg("unk-1", 4, "Jane Smith", "jane.smith@gmail.com", "Following up",
		"Hi Derrick, unfortunately we have decided not to move forward with your candidacy.")
	ingest(t, s, m)
	q, _ := s.ReviewQueue(ctx)
	if len(q) != 1 || q[0].GraphID != "unk-1" {
		t.Fatalf("review queue: %+v", q)
	}
	if err := Resolve(ctx, s, q[0].ID, "rejected", "AgelessRx", "Senior IT Systems Administrator", 0, false); err != nil {
		t.Fatal(err)
	}
	if q, _ = s.ReviewQueue(ctx); len(q) != 0 {
		t.Fatalf("queue should be empty, got %d", len(q))
	}
	apps = appsAt(t, s, "AgelessRx")
	if len(apps) != 1 || apps[0].Status != "rejected" {
		t.Fatalf("agelessrx: %+v", apps)
	}

	// Later email from AgelessRx domain matches the manually-created application by key.
	ingest(t, s, msg("arx-2", 5, "Talent Team", "talent@agelessrx.com", "Re: Senior IT Systems Administrator",
		"Thanks for applying. We'd like to schedule a call next week."))
	apps = appsAt(t, s, "AgelessRx")
	if len(apps) != 1 || apps[0].Status != "interviewing" {
		t.Fatalf("agelessrx after interview email: %+v", apps)
	}

	// A manual edit isn't overridden by an older email, but a newer one applies.
	a, _ := s.GetApplication(ctx, appsAt(t, s, "Inductive")[0].ID)
	a.Status = "offer"
	if err := s.UpdateApplication(ctx, a); err != nil {
		t.Fatal(err)
	}
	ingest(t, s, msg("ia-old", 3, "Inductive Automation", "no-reply@us.greenhouse-mail.io", "Update",
		"Regarding the Senior Cloud Engineer I role: we will not be moving forward."))
	if a, _ = s.GetApplication(ctx, a.ID); a.Status != "offer" {
		t.Fatalf("older email overrode manual status: %s", a.Status)
	}

	// Non-job mail is ignored, not queued.
	ingest(t, s, msg("news-1", 6, "LinkedIn", "jobs-listings@linkedin.com", "New jobs for you", "10 new jobs match your search."))
	if q, _ = s.ReviewQueue(ctx); len(q) != 0 {
		t.Fatalf("newsletter should not be queued")
	}

	c, err := s.Counts(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if c.Total != 4 || c.Rejected != 2 || c.Interviewing != 1 || c.Offer != 1 {
		t.Fatalf("counts: %+v", c)
	}
}

func TestSorting(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	ingest(t, s, msg("a", 0, "Zeta", "no-reply@hire.lever.co", "Thank you for applying", "Thank you for applying to the Systems Engineer position at Zeta."))
	ingest(t, s, msg("b", 5, "Alpha", "no-reply@hire.lever.co", "Your application", "Regarding the Cloud Engineer role at Alpha: we have decided to move forward with other candidates."))
	ingest(t, s, msg("c", 3, "Mid", "no-reply@hire.lever.co", "Interview", "We'd like to schedule an interview for the IT Manager position."))

	names := func(f store.ListFilter) string {
		apps, err := s.ListApplications(ctx, f, 30)
		if err != nil {
			t.Fatalf("sort %q desc=%v: %v", f.Sort, f.Desc, err)
		}
		out := ""
		for _, a := range apps {
			out += a.Company[:1]
		}
		return out
	}
	for col := range store.SortColumns {
		for _, d := range []bool{false, true} {
			names(store.ListFilter{Sort: col, Desc: d}) // every column/direction must run
		}
	}
	for _, tc := range []struct {
		f    store.ListFilter
		want string
	}{
		{store.ListFilter{}, "AMZ"}, // default: newest applied first
		{store.ListFilter{Sort: "company"}, "AMZ"},
		{store.ListFilter{Sort: "company", Desc: true}, "ZMA"},
		{store.ListFilter{Sort: "applied"}, "ZMA"},
		{store.ListFilter{Sort: "days", Desc: true}, "ZMA"},    // most days first
		{store.ListFilter{Sort: "status"}, "MZA"},              // interviewing, no response, rejected
		{store.ListFilter{Sort: "status", Search: "a"}, "MZA"}, // works with search args too
	} {
		if got := names(tc.f); got != tc.want {
			t.Errorf("sort %q desc=%v: got %s, want %s", tc.f.Sort, tc.f.Desc, got, tc.want)
		}
	}
}

func TestResumes(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	cloud := &store.Resume{Name: "Cloud v3", Filename: "cloud.pdf", ContentType: "application/pdf"}
	mgr := &store.Resume{Name: "IT Mgr v1", Filename: "mgr.docx", ContentType: "application/msword"}
	for _, r := range []*store.Resume{cloud, mgr} {
		if err := s.CreateResume(ctx, r, []byte("%PDF-fake "+r.Name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateResume(ctx, &store.Resume{Name: "Cloud v3", Filename: "x.pdf", ContentType: "application/pdf"}, []byte("x")); !errors.Is(err, store.ErrResumeNameTaken) {
		t.Fatalf("want ErrResumeNameTaken, got %v", err)
	}

	// Three applications: interviewed-then-rejected, plain rejection, still waiting.
	ingest(t, s, msg("a1", 0, "Acme", "no-reply@hire.lever.co", "Thanks", "Thank you for applying to the Cloud Engineer position at Acme."))
	ingest(t, s, msg("a2", 3, "Acme", "no-reply@hire.lever.co", "Interview", "We'd like to schedule an interview for the Cloud Engineer position."))
	ingest(t, s, msg("a3", 9, "Acme", "no-reply@hire.lever.co", "Update", "Regarding the Cloud Engineer role: we will not be moving forward."))
	ingest(t, s, msg("b1", 1, "Beta", "no-reply@hire.lever.co", "Thanks", "Thank you for applying to the Cloud Engineer position at Beta."))
	ingest(t, s, msg("b2", 4, "Beta", "no-reply@hire.lever.co", "Update", "Regarding the Cloud Engineer role at Beta: we have decided to move forward with other candidates."))
	ingest(t, s, msg("c1", 2, "Gamma", "no-reply@hire.lever.co", "Thanks", "Thank you for applying to the IT Manager position at Gamma."))

	ids := func(company string) int64 { return appsAt(t, s, company)[0].ID }
	n, err := s.SetResume(ctx, []int64{ids("Acme"), ids("Beta")}, sql.NullInt64{Int64: cloud.ID, Valid: true})
	if err != nil || n != 2 {
		t.Fatalf("SetResume: n=%d err=%v", n, err)
	}
	if s.LastResume(ctx) != cloud.ID {
		t.Fatalf("last resume not remembered")
	}

	// The joined name comes back on the application.
	if a, _ := s.GetApplication(ctx, ids("Acme")); a.ResumeName != "Cloud v3" {
		t.Fatalf("resume name = %q", a.ResumeName)
	}

	// Filters.
	byCloud, _ := s.ListApplications(ctx, store.ListFilter{Resume: strconv.FormatInt(cloud.ID, 10)}, 30)
	none, _ := s.ListApplications(ctx, store.ListFilter{Resume: "none"}, 30)
	if len(byCloud) != 2 || len(none) != 1 || none[0].Company != "Gamma" {
		t.Fatalf("filters: cloud=%d none=%d", len(byCloud), len(none))
	}

	// Stats: Acme reached an interview before being rejected, so it still counts.
	list, err := s.ListResumes(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	var c store.Resume
	for _, r := range list {
		if r.ID == cloud.ID {
			c = r
		}
	}
	if c.Applications != 2 || c.HeardBack != 2 || c.Interviews != 1 || c.InterviewPct() != 50 {
		t.Fatalf("stats: %+v", c)
	}

	// Can't delete a resume in use; can delete an unused one; file round-trips.
	if err := s.DeleteResume(ctx, cloud.ID); !errors.Is(err, store.ErrResumeInUse) {
		t.Fatalf("want ErrResumeInUse, got %v", err)
	}
	if _, data, err := s.ResumeFile(ctx, mgr.ID); err != nil || string(data) != "%PDF-fake IT Mgr v1" {
		t.Fatalf("file: %q %v", data, err)
	}
	if err := s.DeleteResume(ctx, mgr.ID); err != nil {
		t.Fatal(err)
	}

	// Archiving hides it from the default list but keeps it on applications.
	if err := s.UpdateResume(ctx, cloud.ID, "Cloud v3", "old", true); err != nil {
		t.Fatal(err)
	}
	if active, _ := s.ListResumes(ctx, false); len(active) != 0 {
		t.Fatalf("archived resume still listed")
	}
	if a, _ := s.GetApplication(ctx, ids("Acme")); !a.ResumeID.Valid {
		t.Fatalf("archiving cleared the application's resume")
	}
}

// TestRecheckFixesOldInterviewMisfires recreates the state the v1 rules left behind:
// confirmation emails stored as "interview", plus a real assessment invite and a
// manually tracked interview, then checks the startup re-check repairs it.
func TestRecheckFixesOldInterviewMisfires(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	app := func(company, status string, statusAt time.Time, interviewed bool) int64 {
		a := &store.Application{Company: company, CompanyKey: company, Status: status, AppliedAt: base,
			StatusUpdatedAt: statusAt, Source: "email", Interviewed: interviewed}
		if err := store.CreateApplication(ctx, s.DB, a); err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	stored := func(appID int64, id string, day int, kind, subj, body string) {
		m := msg(id, day, "Recruiting", "careers@example.com", subj, body)
		m.Kind, m.ReviewState = kind, "auto"
		m.ApplicationID = sql.NullInt64{Int64: appID, Valid: true}
		if _, err := store.InsertMessage(ctx, s.DB, m); err != nil {
			t.Fatal(err)
		}
	}

	// Elicit: status was set to Interviewing by the misfiring confirmation email.
	elicit := app("elicit", "interviewing", base.AddDate(0, 0, 1), true)
	stored(elicit, "el", 1, "interview", "Thanks for applying at Elicit!",
		"Thank you for applying to Elicit. If your experience is a match, we'll reach out to schedule a phone screen.")

	// Walker & Dunlop: misfired confirmation, then a real rejection set the status.
	wd := app("walkerdunlop", "rejected", base.AddDate(0, 0, 8), true)
	stored(wd, "wd1", 1, "interview", "Thank You for Applying",
		"If selected to move forward, a recruiter will contact you to find a time to chat.")
	stored(wd, "wd2", 8, "rejected", "Update", "We have decided to move forward with other candidates.")

	// Emergent: a genuine assessment invite, later rejected. Should stay "reached".
	em := app("emergent", "rejected", base.AddDate(0, 0, 9), true)
	stored(em, "em1", 3, "interview", "Emergent's Online Assessment Invite",
		"After reviewing your application, we would like to invite you to complete an online assessment.")
	stored(em, "em2", 9, "rejected", "Update", "We will not be moving forward.")

	// Inductive Automation: interview tracked by hand (no interview email), then rejected
	// by hand. Untouched by the re-check; Derrick ticks "Reached interview" himself.
	ia := app("inductiveautomation", "rejected", time.Now(), false)
	stored(ia, "ia1", 0, "applied", "Thank you for applying", "We received your application.")

	// Prowess: misfire, but Derrick had already reset the status to Applied by hand.
	pr := app("prowess", "applied", time.Now(), true)
	stored(pr, "pr1", 2, "interview", "Derrick, we've received your resume",
		"We have received your resume. Our process typically includes a phone screen.")

	rc, err := Recheck(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Changed != 3 || rc.AppsUpdated != 3 {
		t.Fatalf("recheck: %+v", rc)
	}

	check := func(id int64, status string, interviewed bool) {
		t.Helper()
		a, err := s.GetApplication(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if a.Status != status || a.Interviewed != interviewed {
			t.Errorf("%s: status=%s interviewed=%v, want %s/%v", a.Company, a.Status, a.Interviewed, status, interviewed)
		}
	}
	check(elicit, "applied", false)
	check(wd, "rejected", false)
	check(em, "rejected", true)
	check(ia, "rejected", false)
	check(pr, "applied", false)

	// Runs once per rules version.
	if rc, _ := Recheck(ctx, s); !rc.Skipped {
		t.Fatalf("second run should be skipped")
	}

	// Manual control: ticking the box sticks after a rejection; Interviewing forces it on.
	a, _ := s.GetApplication(ctx, ia)
	a.Interviewed = true
	if err := s.UpdateApplication(ctx, a); err != nil {
		t.Fatal(err)
	}
	check(ia, "rejected", true)
	a, _ = s.GetApplication(ctx, elicit)
	a.Status, a.Interviewed = "interviewing", false
	if err := s.UpdateApplication(ctx, a); err != nil {
		t.Fatal(err)
	}
	check(elicit, "interviewing", true)
}

type cannedNet map[string]string

func (c cannedNet) RoundTrip(r *http.Request) (*http.Response, error) {
	body, ok := c[r.URL.String()]
	code := http.StatusOK
	if !ok {
		code, body = http.StatusNotFound, ""
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Request: r, Header: http.Header{}}, nil
}

func TestPostingFromEmailLink(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	desc := strings.Repeat("Design Azure landing zones and run Terraform pipelines. ", 6)
	f := &posting.Fetcher{Client: &http.Client{Transport: cannedNet{
		"https://www.linkedin.com/jobs-guest/jobs/api/jobPosting/4087654321": `<h2 class="top-card-layout__title">Senior Cloud Solutions Architect</h2>
			<a class="topcard__org-name-link" href="#">Magna Legal Services</a>
			<div class="show-more-less-html__markup"><p>` + desc + `</p></div><button>Show more</button>`,
	}}}

	// LinkedIn confirmation: no role in a form the rules read, but a job link.
	ingest(t, s, msg("li-1", 0, "LinkedIn", "jobs-noreply@linkedin.com",
		"Derrick, your application was sent to Magna Legal Services",
		"Your application was sent to Magna Legal Services\n\nView job: https://www.linkedin.com/comm/jobs/view/4087654321/?trackingId=abc%3D%3D&refId=x"))
	a := appsAt(t, s, "Magna")[0]
	if a.PostingURL != "https://www.linkedin.com/jobs/view/4087654321/" || a.HasPosting {
		t.Fatalf("link not recorded: %+v", a)
	}

	CapturePending(ctx, s, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p, _ := s.GetPosting(ctx, a.ID)
	if !strings.Contains(p.Text, "Azure landing zones") || p.Source != "LinkedIn public job page" || !p.CapturedAt.Valid {
		t.Fatalf("posting not captured: %+v", p)
	}
	if got, _ := s.GetApplication(ctx, a.ID); got.Role != "Senior Cloud Solutions Architect" || !got.HasPosting {
		t.Fatalf("role not filled from posting: %+v", got)
	}
	// Search covers the description.
	if hits, _ := s.ListApplications(ctx, store.ListFilter{Search: "landing zones"}, 30); len(hits) != 1 {
		t.Fatalf("search in posting text: %d hits", len(hits))
	}

	// A later email with a different link doesn't replace the one on file.
	ingest(t, s, msg("li-2", 2, "LinkedIn", "jobs-noreply@linkedin.com", "Your application was viewed by Magna Legal Services",
		"Magna Legal Services viewed your application. https://www.linkedin.com/jobs/view/999999999/"))
	if p, _ := s.GetPosting(ctx, a.ID); p.URL != "https://www.linkedin.com/jobs/view/4087654321/" {
		t.Fatalf("link overwritten: %s", p.URL)
	}

	// Failed fetches are retried at most MaxPostingAttempts times.
	ingest(t, s, msg("gh-1", 3, "Acme", "no-reply@us.greenhouse-mail.io", "Thank you for applying to Acme",
		"Thanks for applying to the SRE position at Acme. https://boards.greenhouse.io/acme/jobs/1"))
	for i := 0; i < store.MaxPostingAttempts+2; i++ {
		CapturePending(ctx, s, f, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	acme := appsAt(t, s, "Acme")[0]
	if p, _ := s.GetPosting(ctx, acme.ID); p.Attempts != store.MaxPostingAttempts || !strings.Contains(p.Error, "gone") {
		t.Fatalf("retry cap: attempts=%d err=%q", p.Attempts, p.Error)
	}
}

func TestBackfillPostingLinks(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	a := &store.Application{Company: "Magna", CompanyKey: "magna", Status: "applied", AppliedAt: base, StatusUpdatedAt: base, Source: "email"}
	if err := store.CreateApplication(ctx, s.DB, a); err != nil {
		t.Fatal(err)
	}
	m := msg("old-li", 0, "LinkedIn", "jobs-noreply@linkedin.com", "Your application was sent to Magna",
		"View job https://www.linkedin.com/comm/jobs/view/4087654321/?refId=x")
	m.Kind, m.ReviewState, m.ApplicationID = "applied", "auto", sql.NullInt64{Int64: a.ID, Valid: true}
	if _, err := store.InsertMessage(ctx, s.DB, m); err != nil {
		t.Fatal(err)
	}
	if n, err := BackfillPostingLinks(ctx, s); err != nil || n != 1 {
		t.Fatalf("backfill: n=%d err=%v", n, err)
	}
	if p, _ := s.GetPosting(ctx, a.ID); p.URL != "https://www.linkedin.com/jobs/view/4087654321/" {
		t.Fatalf("url = %q", p.URL)
	}
	if n, _ := BackfillPostingLinks(ctx, s); n != 0 {
		t.Fatalf("should only run once")
	}
}

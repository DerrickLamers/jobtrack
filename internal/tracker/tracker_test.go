package tracker

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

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

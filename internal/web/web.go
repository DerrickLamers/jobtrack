// Package web serves the dashboard.
package web

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"embed"
	"encoding/csv"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lamers/jobtrack/internal/classify"
	"github.com/lamers/jobtrack/internal/graph"
	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
	"github.com/lamers/jobtrack/internal/syncer"
	"github.com/lamers/jobtrack/internal/tracker"
)

//go:embed templates/*.html static/*
var assets embed.FS

type Server struct {
	Store     *store.Store
	Auth      *graph.Auth
	Syncer    *syncer.Syncer
	Postings  *posting.Fetcher
	StaleDays int
	User      string
	Pass      string
	Log       *slog.Logger

	pages map[string]*template.Template
}

var statuses = []string{"applied", "interviewing", "rejected", "offer", "withdrawn"}

func (s *Server) Handler() (http.Handler, error) {
	funcs := template.FuncMap{
		"date": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.Local().Format("Jan 2, 2006")
		},
		// shortdate drops the year for dates in the current year (dashboard columns).
		"shortdate": func(t time.Time) string {
			t = t.Local()
			if t.Year() == time.Now().Year() {
				return t.Format("Jan 2")
			}
			return t.Format("Jan 2, 2006")
		},
		"datetime":  func(t time.Time) string { return t.Local().Format("Jan 2, 2006 3:04 PM") },
		"dateInput": func(t time.Time) string { return t.Local().Format("2006-01-02") },
		"daysSince": func(t time.Time) int { return int(time.Since(t).Hours() / 24) },
		"label":     s.statusLabel,
		"class":     s.statusClass,
		"title":     func(s string) string { return strings.ToUpper(s[:1]) + s[1:] },
		"statuses":  func() []string { return statuses },
		"dict": func(m store.Message, apps []store.Application) map[string]any {
			return map[string]any{"M": m, "Apps": apps}
		},
		"kb": func(n int) string {
			if n < 1024*1024 {
				return fmt.Sprintf("%d KB", (n+1023)/1024)
			}
			return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
		},
		"sameCo": func(a, b string) bool { return b != "" && classify.Key(a) == classify.Key(b) },
		"kinds": func() []string {
			return []string{classify.KindApplied, classify.KindRejected, classify.KindInterview, classify.KindOther}
		},
	}
	s.pages = map[string]*template.Template{}
	for _, p := range []string{"index", "detail", "new", "review", "message", "resumes", "capture", "capture-setup"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", p, err)
		}
		s.pages[p] = t
	}

	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(assets))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Store.DB.PingContext(r.Context()); err != nil {
			http.Error(w, "db: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /applications/new", s.newForm)
	mux.HandleFunc("POST /applications", s.create)
	mux.HandleFunc("GET /applications/{id}", s.detail)
	mux.HandleFunc("POST /applications/{id}", s.update)
	mux.HandleFunc("POST /applications/{id}/delete", s.delete)
	mux.HandleFunc("POST /applications/resume", s.bulkResume)
	mux.HandleFunc("POST /applications/{id}/posting", s.postingAction)
	mux.HandleFunc("GET /capture", s.capturePage)
	mux.HandleFunc("GET /capture/setup", s.captureSetup)
	mux.HandleFunc("POST /capture/parse", s.captureParse)
	mux.HandleFunc("POST /capture", s.captureSave)
	mux.HandleFunc("GET /resumes", s.resumes)
	mux.HandleFunc("POST /resumes", s.uploadResume)
	mux.HandleFunc("GET /resumes/{id}/file", s.resumeFile)
	mux.HandleFunc("POST /resumes/{id}", s.updateResume)
	mux.HandleFunc("POST /resumes/{id}/delete", s.deleteResume)
	mux.HandleFunc("GET /review", s.review)
	mux.HandleFunc("POST /review/{id}", s.resolve)
	mux.HandleFunc("GET /messages/{id}", s.message)
	mux.HandleFunc("GET /export.csv", s.exportCSV)
	mux.HandleFunc("POST /sync", s.syncNow)
	mux.HandleFunc("POST /auth/login", s.login)
	mux.HandleFunc("POST /auth/logout", s.logout)

	var h http.Handler = mux
	h = s.sameOrigin(h)
	if s.User != "" {
		h = s.basicAuth(h)
	}
	return h, nil
}

// ---------- middleware ----------

func (s *Server) basicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(s.User)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(s.Pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="jobtrack"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects cross-site form posts (basic CSRF protection).
func (s *Server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			src := r.Header.Get("Origin")
			if src == "" {
				src = r.Header.Get("Referer")
			}
			if src != "" {
				u, err := url.Parse(src)
				host := r.Header.Get("X-Forwarded-Host")
				if host == "" {
					host = r.Host
				}
				if err != nil || u.Host != host {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ---------- helpers ----------

type common struct {
	Title       string
	Nav         string
	SignedIn    bool
	Device      *graph.DeviceCode
	AuthError   string
	Sync        syncer.Status
	NeedsReview int
	Flash       string
	Error       string
}

func (s *Server) common(r *http.Request, title, nav string) common {
	dc, authErr := s.Auth.Pending()
	c := common{
		Title:     title,
		Nav:       nav,
		SignedIn:  s.Auth.SignedIn(r.Context()),
		Device:    dc,
		AuthError: authErr,
		Sync:      s.Syncer.Status(),
		Flash:     r.URL.Query().Get("flash"),
		Error:     r.URL.Query().Get("error"),
	}
	if counts, err := s.Store.Counts(r.Context(), s.StaleDays); err == nil {
		c.NeedsReview = counts.NeedsReview
	}
	if c.Sync.LastError == graph.ErrNeedsLogin.Error() {
		c.Sync.LastError = "" // the sign-in banner already covers this
	}
	return c
}

func (s *Server) render(w http.ResponseWriter, page string, data any) {
	var b strings.Builder
	if err := s.pages[page].Execute(&b, data); err != nil {
		s.Log.Error("render", "page", page, "error", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(b.String()))
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.Log.Error("request failed", "error", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func redirect(w http.ResponseWriter, r *http.Request, path, key, msg string) {
	if msg != "" {
		// Keep any #anchor after the query string, or the browser treats the message as
		// part of the anchor.
		frag := ""
		if i := strings.Index(path, "#"); i >= 0 {
			path, frag = path[:i], path[i:]
		}
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + key + "=" + url.QueryEscape(msg) + frag
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}

func (s *Server) isStale(a store.Application) bool {
	return a.Status == "applied" && time.Since(a.AppliedAt) > time.Duration(s.StaleDays)*24*time.Hour
}

func (s *Server) statusLabel(a store.Application) string {
	if s.isStale(a) {
		return "No response"
	}
	switch a.Status {
	case "applied":
		return "Applied"
	case "interviewing":
		return "Interviewing"
	case "rejected":
		return "Rejected"
	case "offer":
		return "Offer"
	case "withdrawn":
		return "Withdrawn"
	}
	return a.Status
}

func (s *Server) statusClass(a store.Application) string {
	if s.isStale(a) {
		return "stale"
	}
	return a.Status
}

// ---------- pages ----------

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	f := store.ListFilter{Status: qs.Get("status"), Search: strings.TrimSpace(qs.Get("q")), Resume: qs.Get("resume")}
	if store.SortColumns[qs.Get("sort")] {
		f.Sort = qs.Get("sort")
		f.Desc = qs.Get("dir") == "desc"
	}
	apps, err := s.Store.ListApplications(r.Context(), f, s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	counts, err := s.Store.Counts(r.Context(), s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	responded := counts.Interviewing + counts.Rejected + counts.Offer
	rate := 0
	if counts.Total > 0 {
		rate = responded * 100 / counts.Total
	}
	resumes, err := s.Store.ListResumes(r.Context(), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	// The status cards keep the current sort, search and resume filter.
	statusURLs := map[string]string{}
	for _, st := range []string{"", "applied", "stale", "interviewing", "rejected", "offer"} {
		f2 := f
		f2.Status = st
		statusURLs[st] = filterURL(f2)
	}
	s.render(w, "index", map[string]any{
		"C":          s.common(r, "Applications", "apps"),
		"Apps":       apps,
		"Counts":     counts,
		"Filter":     f,
		"Cols":       sortColumns(f),
		"StaleDays":  s.StaleDays,
		"RespRate":   rate,
		"StatusURLs": statusURLs,
		"Resumes":    resumes,
		"LastResume": s.Store.LastResume(r.Context()),
		"Here":       r.URL.RequestURI(),
	})
}

type column struct {
	Label string
	URL   string
	Arrow string // "▲", "▼" or ""
	Num   bool
}

// sortColumns builds the table headers. Clicking the active column reverses it;
// clicking another starts in its natural direction (A–Z for text, newest/most first
// for dates and counts). The status filter and search are kept.
func sortColumns(f store.ListFilter) []column {
	defs := []struct {
		key, label string
		descFirst  bool
		num        bool
	}{
		{"company", "Company", false, false},
		{"role", "Role", false, false},
		{"status", "Status", false, false},
		{"applied", "Applied", true, false},
		{"days", "Days", true, true},
		{"activity", "Last activity", true, false},
		{"emails", "Emails", true, true},
		{"resume", "Resume", false, false},
	}
	active, desc := f.Sort, f.Desc
	if active == "" {
		active, desc = "applied", true // the default order
	}
	cols := make([]column, len(defs))
	for i, d := range defs {
		q := filterValues(store.ListFilter{Status: f.Status, Search: f.Search, Resume: f.Resume})
		q.Set("sort", d.key)
		nextDesc := d.descFirst
		c := column{Label: d.label, Num: d.num}
		if d.key == active {
			nextDesc = !desc
			c.Arrow = "▲"
			if desc {
				c.Arrow = "▼"
			}
		}
		if nextDesc {
			q.Set("dir", "desc")
		} else {
			q.Set("dir", "asc")
		}
		c.URL = "/?" + q.Encode()
		cols[i] = c
	}
	return cols
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.Store.GetApplication(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	msgs, err := s.Store.MessagesForApplication(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	picker, last, err := s.resumePicker(r.Context(), a.ResumeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var lastName string
	for _, res := range picker {
		if res.ID == last {
			lastName = res.Name
		}
	}
	post, err := s.Store.GetPosting(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "detail", map[string]any{
		"Posting":  post,
		"Pending":  post.URL != "" && post.Text == "" && post.Attempts < store.MaxPostingAttempts,
		"C":        s.common(r, a.Company, "apps"),
		"App":      a,
		"Msgs":     msgs,
		"Resumes":  picker,
		"Picked":   a.ResumeID.Int64, // only what's saved; 0 = none
		"Last":     last,
		"LastName": lastName,
	})
}

func formApp(r *http.Request, a *store.Application) error {
	a.Company = strings.TrimSpace(r.FormValue("company"))
	a.Role = strings.TrimSpace(r.FormValue("role"))
	a.Notes = strings.TrimSpace(r.FormValue("notes"))
	a.Status = r.FormValue("status")
	if a.Company == "" {
		return errors.New("company is required")
	}
	ok := false
	for _, st := range statuses {
		ok = ok || st == a.Status
	}
	if !ok {
		return fmt.Errorf("invalid status %q", a.Status)
	}
	d, err := time.ParseInLocation("2006-01-02", r.FormValue("applied_at"), time.Local)
	if err != nil {
		return errors.New("applied date is required")
	}
	a.AppliedAt = d.Add(12 * time.Hour) // midday avoids timezone edge cases
	a.CompanyKey = classify.Key(a.Company)
	a.RoleKey = classify.RoleKey(a.Role)
	a.Interviewed = r.FormValue("interviewed") == "on"
	a.ResumeID = sql.NullInt64{}
	if id, err := strconv.ParseInt(r.FormValue("resume_id"), 10, 64); err == nil && id > 0 {
		a.ResumeID = sql.NullInt64{Int64: id, Valid: true}
	}
	return nil
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.Store.GetApplication(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := formApp(r, a); err != nil {
		redirect(w, r, fmt.Sprintf("/applications/%d", id), "error", err.Error())
		return
	}
	if err := s.Store.UpdateApplication(r.Context(), a); err != nil {
		s.fail(w, err)
		return
	}
	if a.ResumeID.Valid {
		_ = s.Store.SetLastResume(r.Context(), a.ResumeID.Int64)
	}
	redirect(w, r, fmt.Sprintf("/applications/%d", id), "flash", "Saved.")
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.Store.DeleteApplication(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/", "flash", "Application deleted. Its emails were moved to the review queue.")
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	picker, picked, err := s.resumePicker(r.Context(), sql.NullInt64{})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "new", map[string]any{
		"C":       s.common(r, "Add application", "new"),
		"Today":   time.Now(),
		"Resumes": picker,
		"Picked":  picked,
	})
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	a := &store.Application{Source: "manual", PostingURL: strings.TrimSpace(r.FormValue("posting_url"))}
	if err := formApp(r, a); err != nil {
		redirect(w, r, "/applications/new", "error", err.Error())
		return
	}
	a.StatusUpdatedAt = time.Now()
	if err := store.CreateApplication(r.Context(), s.Store.DB, a); err != nil {
		s.fail(w, err)
		return
	}
	if a.ResumeID.Valid {
		_ = s.Store.SetLastResume(r.Context(), a.ResumeID.Int64)
	}
	msg := "Application added."
	if a.PostingURL != "" {
		s.captureAsync(a.ID, a.PostingURL)
		msg = "Application added. Fetching the job posting in the background; reload in a few seconds."
	}
	redirect(w, r, fmt.Sprintf("/applications/%d", a.ID), "flash", msg)
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	queue, err := s.Store.ReviewQueue(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	other, err := s.Store.OtherMessages(r.Context(), 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	apps, err := s.Store.ListApplications(r.Context(), store.ListFilter{}, s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Sort apps by company for the dropdown.
	byCompany := append([]store.Application(nil), apps...)
	sortApps(byCompany)
	s.render(w, "review", map[string]any{
		"C":     s.common(r, "Review", "review"),
		"Queue": queue,
		"Other": other,
		"Apps":  byCompany,
	})
}

func sortApps(a []store.Application) {
	sort.SliceStable(a, func(i, j int) bool { return strings.ToLower(a[i].Company) < strings.ToLower(a[j].Company) })
}

func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ignore := r.FormValue("action") == "ignore"
	appID, _ := strconv.ParseInt(r.FormValue("application_id"), 10, 64)
	err = tracker.Resolve(r.Context(), s.Store, id,
		r.FormValue("kind"), strings.TrimSpace(r.FormValue("company")), strings.TrimSpace(r.FormValue("role")),
		appID, ignore)
	if err != nil {
		redirect(w, r, "/review", "error", err.Error())
		return
	}
	redirect(w, r, "/review", "flash", "Done.")
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m, err := s.Store.GetMessage(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "message", map[string]any{
		"C":   s.common(r, m.Subject, ""),
		"Msg": m,
	})
}

func (s *Server) exportCSV(w http.ResponseWriter, r *http.Request) {
	apps, err := s.Store.ListApplications(r.Context(), store.ListFilter{}, s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="applications-`+time.Now().Format("2006-01-02")+`.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"Company", "Role", "Status", "Applied", "Days since applied", "Last activity", "Emails", "Resume", "Posting link", "Source", "Notes"})
	for _, a := range apps {
		cw.Write([]string{
			a.Company, a.Role, s.statusLabel(a), a.AppliedAt.Local().Format("2006-01-02"),
			strconv.Itoa(int(time.Since(a.AppliedAt).Hours() / 24)), a.LastActivity.Local().Format("2006-01-02"),
			strconv.Itoa(a.MessageCount), a.ResumeName, a.PostingURL, a.Source, a.Notes,
		})
	}
	cw.Flush()
}

func back(r *http.Request) string {
	if ref, err := url.Parse(r.Referer()); err == nil && ref.Path != "" {
		return ref.Path
	}
	return "/"
}

func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	s.Syncer.Trigger()
	// Give quick syncs a moment so the page shows the result.
	time.Sleep(1500 * time.Millisecond)
	redirect(w, r, back(r), "flash", "Sync started.")
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if _, err := s.Auth.StartDeviceLogin(ctx); err != nil {
		redirect(w, r, "/", "error", "Couldn't start Microsoft sign-in: "+err.Error())
		return
	}
	redirect(w, r, "/", "", "")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.Auth.SignOut(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/", "flash", "Signed out of Microsoft 365.")
}

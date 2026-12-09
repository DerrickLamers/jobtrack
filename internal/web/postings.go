package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lamers/jobtrack/internal/classify"
	"github.com/lamers/jobtrack/internal/posting"
	"github.com/lamers/jobtrack/internal/store"
	"github.com/lamers/jobtrack/internal/tracker"
)

// postingAction handles the Job posting form on an application page.
func (s *Server) postingAction(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	back := fmt.Sprintf("/applications/%d#posting", id)
	link := strings.TrimSpace(r.FormValue("url"))
	switch r.FormValue("action") {
	case "fetch":
		if link == "" {
			redirect(w, r, back, "error", "Paste the posting's link first.")
			return
		}
		if err := store.SetPostingURL(r.Context(), s.Store.DB, id, link, false); err != nil {
			s.fail(w, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := tracker.CapturePosting(ctx, s.Store, s.Postings, id, link); err != nil {
			redirect(w, r, back, "error", "Couldn't fetch the posting: "+err.Error())
			return
		}
		redirect(w, r, back, "flash", "Job posting captured.")
	case "save":
		text := strings.TrimSpace(r.FormValue("text"))
		if text == "" {
			redirect(w, r, back, "error", "Paste the job description first.")
			return
		}
		if len(text) > posting.MaxTextBytes {
			text = text[:posting.MaxTextBytes]
		}
		if err := s.Store.SavePosting(r.Context(), id, link, "", text, "pasted", ""); err != nil {
			s.fail(w, err)
			return
		}
		redirect(w, r, back, "flash", "Job posting saved.")
	case "clear":
		if err := s.Store.ClearPosting(r.Context(), id); err != nil {
			s.fail(w, err)
			return
		}
		redirect(w, r, back, "flash", "Job posting removed.")
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// captureAsync fetches a posting in the background (used after adding an application).
func (s *Server) captureAsync(appID int64, link string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := tracker.CapturePosting(ctx, s.Store, s.Postings, appID, link); err != nil {
			s.Log.Warn("couldn't capture job posting", "application", appID, "error", err)
		}
	}()
}

// ---------- bookmark button ----------

// origin is the dashboard's public origin as the browser sees it (behind Traefik too).
func origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

// bookmarklet sends the page you're viewing to jobtrack's capture page. If you've
// selected text, only the selection is sent (handy on cluttered pages like LinkedIn).
func bookmarklet(jobtrackOrigin string) string {
	js := `(()=>{const J=` + strconv.Quote(jobtrackOrigin) + `;` +
		`const d={url:location.href,title:document.title,` +
		`text:String(getSelection()).trim()||document.body.innerText,` +
		`ld:[...document.querySelectorAll('script[type="application/ld+json"]')].map(s=>s.textContent)};` +
		`const w=window.open(J+'/capture','jobtrack_capture');` +
		`if(!w){alert('Allow pop-ups for this site to send it to jobtrack.');return}` +
		`const h=e=>{if(e.origin===J&&e.data==='jobtrack-ready'){w.postMessage(d,J);removeEventListener('message',h)}};` +
		`addEventListener('message',h)})()`
	return "javascript:" + url.PathEscape(js)
}

func (s *Server) captureSetup(w http.ResponseWriter, r *http.Request) {
	s.render(w, "capture-setup", map[string]any{
		"C":           s.common(r, "Bookmark button", "capture"),
		"Bookmarklet": template.URL(bookmarklet(origin(r))), // built here, not from user input
		"Origin":      origin(r),
	})
}

func (s *Server) capturePage(w http.ResponseWriter, r *http.Request) {
	apps, err := s.Store.ListApplications(r.Context(), store.ListFilter{}, s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	sortApps(apps)
	s.render(w, "capture", map[string]any{
		"C":    s.common(r, "Capture job posting", "capture"),
		"Apps": apps,
		"URL":  r.URL.Query().Get("url"),
	})
}

type captureIn struct {
	URL   string   `json:"url"`
	Title string   `json:"title"`
	Text  string   `json:"text"`
	LD    []string `json:"ld"`
}

type captureOut struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Company string `json:"company"`
	Text    string `json:"text"`
	Source  string `json:"source"`
	MatchID int64  `json:"matchId"`
	Note    string `json:"note"`
}

// captureParse turns what the bookmark button sent into form values: structured job
// data from the page if it has any, else a clean copy from the job board's API for
// known hiring systems, else the page text as sent.
func (s *Server) captureParse(w http.ResponseWriter, r *http.Request) {
	var in captureIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	out := captureOut{URL: in.URL, Title: in.Title, Text: strings.TrimSpace(in.Text), Source: "page text"}
	if jp := posting.FindJobPosting(in.LD); jp != nil && len(jp.Text) > 200 {
		out.Title, out.Company, out.Text, out.Source = jp.Title, jp.Company, jp.Text, jp.Source
	} else if in.URL != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		p, err := s.Postings.Fetch(ctx, in.URL)
		fromJobBoard := err == nil && (strings.HasSuffix(p.Source, "API") || strings.HasPrefix(p.Source, "LinkedIn"))
		if fromJobBoard {
			out.Title, out.Company, out.Text, out.Source = p.Title, p.Company, p.Text, p.Source
		} else {
			out.Note = "Captured the page text as shown. If it includes menus or other clutter, select just the description on the page and click the bookmark button again."
		}
	}
	if len(out.Text) > posting.MaxTextBytes {
		out.Text = out.Text[:posting.MaxTextBytes]
	}
	if out.Source == "page text" {
		out.Title = cleanPageTitle(out.Title) // browser tab titles carry " | Company Careers" etc.
	}
	out.MatchID = s.matchApplication(r.Context(), out.URL, out.Company)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// cleanPageTitle trims " | Company Careers" style suffixes from browser titles.
func cleanPageTitle(t string) string {
	t = strings.TrimSpace(t)
	for _, sep := range []string{" | ", " - ", " – ", " at "} {
		if i := strings.Index(t, sep); i > 3 {
			if classify.RoleKey(t[:i]) != "" {
				return strings.TrimSpace(t[:i])
			}
		}
	}
	return t
}

// matchApplication finds the application a captured posting most likely belongs to:
// one with the same posting link, else the newest open application at that company.
func (s *Server) matchApplication(ctx context.Context, link, company string) int64 {
	var id int64
	if link != "" {
		if err := s.Store.DB.QueryRowContext(ctx, `SELECT id FROM applications WHERE posting_url=$1 ORDER BY applied_at DESC LIMIT 1`, link).Scan(&id); err == nil {
			return id
		}
	}
	if company == "" {
		return 0
	}
	apps, err := store.FindApplicationsByCompany(ctx, s.Store.DB, classify.Key(company))
	if err != nil {
		return 0
	}
	for i := len(apps) - 1; i >= 0; i-- {
		if apps[i].Status != "rejected" && apps[i].Status != "withdrawn" {
			return apps[i].ID
		}
	}
	return 0
}

// captureSave attaches the captured posting to an application, creating one if asked.
func (s *Server) captureSave(w http.ResponseWriter, r *http.Request) {
	text := strings.TrimSpace(r.FormValue("text"))
	link := strings.TrimSpace(r.FormValue("url"))
	title := strings.TrimSpace(r.FormValue("role"))
	source := strings.TrimSpace(r.FormValue("source"))
	if source == "" {
		source = "bookmark button"
	}
	if text == "" {
		redirect(w, r, "/capture", "error", "There's no description to save.")
		return
	}
	if len(text) > posting.MaxTextBytes {
		text = text[:posting.MaxTextBytes]
	}
	appID, _ := strconv.ParseInt(r.FormValue("application_id"), 10, 64)
	if appID <= 0 {
		company := strings.TrimSpace(r.FormValue("company"))
		if company == "" {
			redirect(w, r, "/capture", "error", "Enter the company to create a new application.")
			return
		}
		now := time.Now()
		a := &store.Application{
			Company: company, CompanyKey: classify.Key(company), Role: title, RoleKey: classify.RoleKey(title),
			Status: "applied", AppliedAt: now, StatusUpdatedAt: now, Source: "manual", PostingURL: link,
		}
		if err := store.CreateApplication(r.Context(), s.Store.DB, a); err != nil {
			s.fail(w, err)
			return
		}
		appID = a.ID
	}
	if err := s.Store.SavePosting(r.Context(), appID, link, title, text, source, classify.RoleKey(title)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	redirect(w, r, fmt.Sprintf("/applications/%d#posting", appID), "flash", "Job posting saved.")
}

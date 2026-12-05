package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lamers/jobtrack/internal/store"
)

const maxResumeBytes = 10 << 20 // 10 MB

var resumeTypes = map[string]string{
	".pdf":  "application/pdf",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".doc":  "application/msword",
	".rtf":  "application/rtf",
	".odt":  "application/vnd.oasis.opendocument.text",
	".txt":  "text/plain; charset=utf-8",
	".md":   "text/markdown; charset=utf-8",
}

// filterValues turns a list filter into query parameters.
func filterValues(f store.ListFilter) url.Values {
	q := url.Values{}
	if f.Status != "" {
		q.Set("status", f.Status)
	}
	if f.Search != "" {
		q.Set("q", f.Search)
	}
	if f.Resume != "" {
		q.Set("resume", f.Resume)
	}
	if f.Sort != "" {
		q.Set("sort", f.Sort)
		if f.Desc {
			q.Set("dir", "desc")
		} else {
			q.Set("dir", "asc")
		}
	}
	return q
}

func filterURL(f store.ListFilter) string {
	if q := filterValues(f).Encode(); q != "" {
		return "/?" + q
	}
	return "/"
}

// resumePicker returns the resumes to offer in a dropdown (active ones, plus the
// current one even if archived) and the most recently picked active resume (0 if none).
// It never decides what to preselect: the add form preselects the last-used resume,
// the edit form only offers it, so an unrelated edit can't assign one by accident.
func (s *Server) resumePicker(ctx context.Context, current sql.NullInt64) ([]store.Resume, int64, error) {
	all, err := s.Store.ListResumes(ctx, true)
	if err != nil {
		return nil, 0, err
	}
	last := s.Store.LastResume(ctx)
	var out []store.Resume
	lastOK := false
	for _, r := range all {
		if !r.Archived || (current.Valid && r.ID == current.Int64) {
			out = append(out, r)
			if r.ID == last && !r.Archived {
				lastOK = true
			}
		}
	}
	if !lastOK {
		last = 0
	}
	return out, last, nil
}

func (s *Server) resumes(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListResumes(r.Context(), true)
	if err != nil {
		s.fail(w, err)
		return
	}
	unassigned, err := s.Store.ListApplications(r.Context(), store.ListFilter{Resume: "none"}, s.StaleDays)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "resumes", map[string]any{
		"C":          s.common(r, "Resumes", "resumes"),
		"Resumes":    list,
		"Unassigned": len(unassigned),
		"MaxMB":      maxResumeBytes >> 20,
	})
}

func (s *Server) uploadResume(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxResumeBytes+1<<20)
	if err := r.ParseMultipartForm(maxResumeBytes); err != nil {
		redirect(w, r, "/resumes", "error", fmt.Sprintf("Upload failed (files must be under %d MB).", maxResumeBytes>>20))
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		redirect(w, r, "/resumes", "error", "Choose a file to upload.")
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	ctype, ok := resumeTypes[ext]
	if !ok {
		redirect(w, r, "/resumes", "error", "Unsupported file type. Use PDF, DOCX, DOC, RTF, ODT, TXT or MD.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxResumeBytes+1))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(data) > maxResumeBytes {
		redirect(w, r, "/resumes", "error", fmt.Sprintf("File is over %d MB.", maxResumeBytes>>20))
		return
	}
	if len(data) == 0 {
		redirect(w, r, "/resumes", "error", "That file is empty.")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(hdr.Filename), filepath.Ext(hdr.Filename))
	}
	res := &store.Resume{
		Name:        name,
		Notes:       strings.TrimSpace(r.FormValue("notes")),
		Filename:    filepath.Base(hdr.Filename),
		ContentType: ctype,
	}
	if err := s.Store.CreateResume(r.Context(), res, data); err != nil {
		if errors.Is(err, store.ErrResumeNameTaken) {
			redirect(w, r, "/resumes", "error", fmt.Sprintf("You already have a resume named %q. Pick another name.", name))
			return
		}
		s.fail(w, err)
		return
	}
	redirect(w, r, "/resumes", "flash", fmt.Sprintf("Uploaded %q.", name))
}

func (s *Server) resumeFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	res, data, err := s.Store.ResumeFile(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	disp := "attachment"
	if strings.HasPrefix(res.ContentType, "application/pdf") || strings.HasPrefix(res.ContentType, "text/") {
		disp = "inline" // open PDFs and text in the browser
	}
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename*=UTF-8''%s`, disp, url.PathEscape(res.Filename)))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Write(data)
}

func (s *Server) updateResume(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		redirect(w, r, "/resumes", "error", "Name can't be empty.")
		return
	}
	err = s.Store.UpdateResume(r.Context(), id, name, strings.TrimSpace(r.FormValue("notes")), r.FormValue("archived") == "on")
	if errors.Is(err, store.ErrResumeNameTaken) {
		redirect(w, r, "/resumes", "error", fmt.Sprintf("You already have a resume named %q.", name))
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/resumes", "flash", "Saved.")
}

func (s *Server) deleteResume(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	err = s.Store.DeleteResume(r.Context(), id)
	if errors.Is(err, store.ErrResumeInUse) {
		redirect(w, r, "/resumes", "error", "That resume is linked to applications, so it can't be deleted. Archive it instead.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	redirect(w, r, "/resumes", "flash", "Resume deleted.")
}

// bulkResume sets (or clears) the resume on the applications ticked on the dashboard.
func (s *Server) bulkResume(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	dest := r.FormValue("back")
	if !strings.HasPrefix(dest, "/") || strings.HasPrefix(dest, "//") {
		dest = "/"
	}
	if u, err := url.Parse(dest); err == nil { // drop an old flash message
		q := u.Query()
		q.Del("flash")
		q.Del("error")
		u.RawQuery = q.Encode()
		dest = u.String()
	}
	var ids []int64
	for _, v := range r.Form["ids"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		redirect(w, r, dest, "error", "Tick at least one application first.")
		return
	}
	var resumeID sql.NullInt64
	if v := r.FormValue("resume_id"); v != "clear" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			redirect(w, r, dest, "error", "Choose a resume.")
			return
		}
		resumeID = sql.NullInt64{Int64: id, Valid: true}
	}
	n, err := s.Store.SetResume(r.Context(), ids, resumeID)
	if err != nil {
		s.fail(w, err)
		return
	}
	msg := fmt.Sprintf("Resume set on %d application(s).", n)
	if !resumeID.Valid {
		msg = fmt.Sprintf("Resume cleared on %d application(s).", n)
	}
	redirect(w, r, dest, "flash", msg)
}

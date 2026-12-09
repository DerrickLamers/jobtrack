// Package posting fetches job descriptions from posting URLs, so the description is
// kept even after the employer takes the posting down.
//
// Known hiring systems are read through their public job-board APIs, which return the
// description directly (the pages themselves are often JavaScript-only):
//
//	Greenhouse  boards.greenhouse.io/{board}/jobs/{id}, job-boards.greenhouse.io/...
//	Lever       jobs.lever.co/{company}/{id}
//	Ashby       jobs.ashbyhq.com/{org}/{id}
//	Workday     {tenant}.wdN.myworkdayjobs.com/[{locale}/]{site}/job/...
//	LinkedIn    linkedin.com/jobs/view/{id} (public guest view)
//
// Anything else is fetched as a web page: schema.org JobPosting data if the page has it
// (most careers sites do, for Google Jobs), otherwise the page's main text.
package posting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lamers/jobtrack/internal/textutil"
)

// Posting is a captured job description.
type Posting struct {
	URL     string
	Title   string
	Company string
	Text    string
	Source  string // how it was captured, e.g. "Greenhouse API"
}

// MaxTextBytes caps how much description text is stored.
const MaxTextBytes = 200_000

// minUsefulText: less than this and the page probably needed JavaScript.
const minUsefulText = 200

var ErrNeedsBrowser = errors.New("this page doesn't include the job description without a browser (it needs JavaScript or a sign-in); use the bookmark button or paste the text")

// Fetcher fetches postings. The zero value is not usable; use New.
type Fetcher struct {
	Client *http.Client
}

// New returns a Fetcher whose HTTP client refuses to connect to private, loopback and
// link-local addresses, since URLs can come from emails.
func New() *Fetcher {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
				ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
				return fmt.Errorf("refusing to fetch from private address %s", host)
			}
			return nil
		},
	}
	tr := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        10,
		IdleConnTimeout:     30 * time.Second,
	}
	return &Fetcher{Client: &http.Client{
		Timeout:   25 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}}
}

const userAgent = "Mozilla/5.0 (compatible; jobtrack/1.0; personal job application tracker)"

func (f *Fetcher) get(ctx context.Context, u string, accept string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return nil, "", err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil, "", fmt.Errorf("the posting is gone (HTTP %d); it may have been closed", resp.StatusCode)
	case resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 999:
		return nil, "", fmt.Errorf("the site refused the request (HTTP %d): %w", resp.StatusCode, ErrNeedsBrowser)
	case resp.StatusCode != http.StatusOK:
		return nil, "", fmt.Errorf("HTTP %d from %s", resp.StatusCode, req.URL.Host)
	}
	return body, resp.Request.URL.String(), nil
}

func (f *Fetcher) getJSON(ctx context.Context, u string, out any) error {
	body, _, err := f.get(ctx, u, "application/json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("unexpected response from %s: %w", hostOf(u), err)
	}
	return nil
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return u
}

// Fetch captures the posting at rawURL.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) (*Posting, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("that isn't a web address (it should start with https://)")
	}
	host := strings.ToLower(u.Hostname())
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })

	var p *Posting
	switch {
	case host == "boards.greenhouse.io" || host == "job-boards.greenhouse.io" ||
		strings.HasSuffix(host, ".greenhouse.io") && strings.Contains(u.Path, "/jobs/"):
		p, err = f.greenhouse(ctx, u, parts)
	case host == "jobs.lever.co" || host == "jobs.eu.lever.co":
		p, err = f.lever(ctx, host, parts)
	case host == "jobs.ashbyhq.com":
		p, err = f.ashby(ctx, parts)
	case strings.Contains(host, ".myworkdayjobs.com") || strings.Contains(host, ".myworkdaysite.com"):
		p, err = f.workday(ctx, u, parts)
	case host == "linkedin.com" || strings.HasSuffix(host, ".linkedin.com"):
		p, err = f.linkedin(ctx, u, parts)
	default:
		p, err = f.page(ctx, u.String())
	}
	if err != nil {
		return nil, err
	}
	if p.URL == "" {
		p.URL = u.String()
	}
	p.Text = clip(strings.TrimSpace(p.Text))
	p.Title = strings.TrimSpace(html.UnescapeString(p.Title))
	p.Company = strings.TrimSpace(html.UnescapeString(p.Company))
	if len(p.Text) < minUsefulText {
		return nil, ErrNeedsBrowser
	}
	return p, nil
}

func clip(s string) string {
	if len(s) <= MaxTextBytes {
		return s
	}
	return s[:MaxTextBytes] + "\n\n[truncated]"
}

// ---------- Greenhouse ----------

func (f *Fetcher) greenhouse(ctx context.Context, u *url.URL, parts []string) (*Posting, error) {
	var board, id string
	// /{board}/jobs/{id} or /embed/job_app?for={board}&token={id}
	for i := 0; i+2 < len(parts); i++ {
		if parts[i+1] == "jobs" {
			board, id = parts[i], parts[i+2]
			break
		}
	}
	if board == "" {
		board, id = u.Query().Get("for"), u.Query().Get("token")
	}
	if board == "" || id == "" {
		return f.page(ctx, u.String())
	}
	var job struct {
		Title       string `json:"title"`
		Content     string `json:"content"`
		CompanyName string `json:"company_name"`
		AbsoluteURL string `json:"absolute_url"`
		Location    struct {
			Name string `json:"name"`
		} `json:"location"`
	}
	api := fmt.Sprintf("https://boards-api.greenhouse.io/v1/boards/%s/jobs/%s", url.PathEscape(board), url.PathEscape(id))
	if err := f.getJSON(ctx, api, &job); err != nil {
		return nil, err
	}
	// Greenhouse returns the HTML entity-escaped.
	text := textutil.HTMLToText(html.UnescapeString(job.Content))
	return &Posting{
		URL: firstNonEmpty(job.AbsoluteURL, u.String()), Title: job.Title, Company: job.CompanyName,
		Text: withHeader(job.Title, job.CompanyName, job.Location.Name, text), Source: "Greenhouse API",
	}, nil
}

// ---------- Lever ----------

func (f *Fetcher) lever(ctx context.Context, host string, parts []string) (*Posting, error) {
	if len(parts) < 2 {
		return nil, errors.New("Lever link doesn't point to a single job")
	}
	company, id := parts[0], parts[1]
	apiHost := "api.lever.co"
	if host == "jobs.eu.lever.co" {
		apiHost = "api.eu.lever.co"
	}
	var job struct {
		Text             string `json:"text"`
		DescriptionPlain string `json:"descriptionPlain"`
		Lists            []struct {
			Text    string `json:"text"`
			Content string `json:"content"`
		} `json:"lists"`
		AdditionalPlain string `json:"additionalPlain"`
		HostedURL       string `json:"hostedUrl"`
		Categories      struct {
			Location   string `json:"location"`
			Commitment string `json:"commitment"`
			Team       string `json:"team"`
		} `json:"categories"`
	}
	api := fmt.Sprintf("https://%s/v0/postings/%s/%s", apiHost, url.PathEscape(company), url.PathEscape(id))
	if err := f.getJSON(ctx, api, &job); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(job.DescriptionPlain))
	for _, l := range job.Lists {
		b.WriteString("\n\n" + strings.TrimSpace(l.Text) + "\n")
		b.WriteString(textutil.HTMLToText("<ul>" + l.Content + "</ul>"))
	}
	if a := strings.TrimSpace(job.AdditionalPlain); a != "" {
		b.WriteString("\n\n" + a)
	}
	return &Posting{
		URL: job.HostedURL, Title: job.Text,
		Text:   withHeader(job.Text, "", job.Categories.Location, b.String()),
		Source: "Lever API",
	}, nil
}

// ---------- Ashby ----------

func (f *Fetcher) ashby(ctx context.Context, parts []string) (*Posting, error) {
	if len(parts) < 2 {
		return nil, errors.New("Ashby link doesn't point to a single job")
	}
	org, id := parts[0], parts[1]
	var board struct {
		Jobs []struct {
			ID               string `json:"id"`
			Title            string `json:"title"`
			Location         string `json:"location"`
			DescriptionPlain string `json:"descriptionPlain"`
			DescriptionHTML  string `json:"descriptionHtml"`
			JobURL           string `json:"jobUrl"`
		} `json:"jobs"`
	}
	api := "https://api.ashbyhq.com/posting-api/job-board/" + url.PathEscape(org) + "?includeCompensation=true"
	if err := f.getJSON(ctx, api, &board); err != nil {
		return nil, err
	}
	for _, j := range board.Jobs {
		if !strings.EqualFold(j.ID, id) {
			continue
		}
		text := j.DescriptionPlain
		if text == "" {
			text = textutil.HTMLToText(j.DescriptionHTML)
		}
		return &Posting{URL: j.JobURL, Title: j.Title, Text: withHeader(j.Title, "", j.Location, text), Source: "Ashby API"}, nil
	}
	return nil, errors.New("the posting is no longer on the company's Ashby job board; it may have been closed")
}

// ---------- Workday ----------

func (f *Fetcher) workday(ctx context.Context, u *url.URL, parts []string) (*Posting, error) {
	tenant := strings.SplitN(u.Hostname(), ".", 2)[0]
	// [{locale}/]{site}/job/{rest...}
	jobAt := -1
	for i, p := range parts {
		if p == "job" || p == "details" {
			jobAt = i
			break
		}
	}
	if jobAt < 1 || jobAt == len(parts)-1 {
		return f.page(ctx, u.String())
	}
	site := parts[jobAt-1]
	rest := strings.Join(parts[jobAt+1:], "/")
	api := fmt.Sprintf("https://%s/wday/cxs/%s/%s/job/%s", u.Host, tenant, site, rest)
	var resp struct {
		JobPostingInfo struct {
			Title          string `json:"title"`
			JobDescription string `json:"jobDescription"`
			Location       string `json:"location"`
			ExternalURL    string `json:"externalUrl"`
		} `json:"jobPostingInfo"`
		HiringOrganization struct {
			Name string `json:"name"`
		} `json:"hiringOrganization"`
	}
	if err := f.getJSON(ctx, api, &resp); err != nil {
		return nil, err
	}
	j := resp.JobPostingInfo
	return &Posting{
		URL: firstNonEmpty(j.ExternalURL, u.String()), Title: j.Title, Company: resp.HiringOrganization.Name,
		Text:   withHeader(j.Title, resp.HiringOrganization.Name, j.Location, textutil.HTMLToText(j.JobDescription)),
		Source: "Workday API",
	}, nil
}

// ---------- LinkedIn ----------

var (
	reLinkedInID      = regexp.MustCompile(`(\d{6,})/?$`)
	reLITitle         = regexp.MustCompile(`(?s)<h[12][^>]*class="[^"]*top-card-layout__title[^"]*"[^>]*>(.*?)</h[12]>`)
	reLICompany       = regexp.MustCompile(`(?s)class="[^"]*topcard__org-name-link[^"]*"[^>]*>(.*?)</a>`)
	reLIDescription   = regexp.MustCompile(`(?s)<div[^>]*class="[^"]*show-more-less-html__markup[^"]*"[^>]*>(.*?)</div>\s*(?:<button|</section>|<div[^>]*class="[^"]*show-more-less-html__)`)
	reLIDescriptionLo = regexp.MustCompile(`(?s)<div[^>]*class="[^"]*show-more-less-html__markup[^"]*"[^>]*>(.*)`)
)

// LinkedInJobID extracts the job id from a LinkedIn job link.
func LinkedInJobID(u *url.URL) string {
	if id := u.Query().Get("currentJobId"); id != "" {
		return id
	}
	if !strings.Contains(u.Path, "/jobs/view/") {
		return ""
	}
	if m := reLinkedInID.FindStringSubmatch(strings.TrimSuffix(u.Path, "/")); m != nil {
		return m[1]
	}
	return ""
}

func (f *Fetcher) linkedin(ctx context.Context, u *url.URL, _ []string) (*Posting, error) {
	id := LinkedInJobID(u)
	if id == "" {
		return nil, errors.New("LinkedIn link doesn't point to a single job (expected linkedin.com/jobs/view/…)")
	}
	body, _, err := f.get(ctx, "https://www.linkedin.com/jobs-guest/jobs/api/jobPosting/"+id, "text/html")
	if err != nil {
		return nil, err
	}
	page := string(body)
	desc := ""
	if m := reLIDescription.FindStringSubmatch(page); m != nil {
		desc = m[1]
	} else if m := reLIDescriptionLo.FindStringSubmatch(page); m != nil {
		desc = m[1]
	}
	if desc == "" {
		return nil, ErrNeedsBrowser
	}
	title, company := "", ""
	if m := reLITitle.FindStringSubmatch(page); m != nil {
		title = textutil.HTMLToText(m[1])
	}
	if m := reLICompany.FindStringSubmatch(page); m != nil {
		company = textutil.HTMLToText(m[1])
	}
	return &Posting{
		URL: "https://www.linkedin.com/jobs/view/" + id + "/", Title: title, Company: company,
		Text: withHeader(title, company, "", textutil.HTMLToText(desc)), Source: "LinkedIn public job page",
	}, nil
}

// ---------- any other page ----------

var (
	reLDJSON = regexp.MustCompile(`(?is)<script[^>]+type\s*=\s*["']application/ld\+json["'][^>]*>(.*?)</script>`)
	reTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reMain   = regexp.MustCompile(`(?is)<(main|article)\b[^>]*>(.*?)</(?:main|article)>`)
	reChrome = regexp.MustCompile(`(?is)<(nav|header|footer|aside|form)\b[^>]*>.*?</(?:nav|header|footer|aside|form)>`)
)

func (f *Fetcher) page(ctx context.Context, u string) (*Posting, error) {
	body, final, err := f.get(ctx, u, "text/html,application/xhtml+xml")
	if err != nil {
		return nil, err
	}
	return FromHTML(final, string(body), nil)
}

// FromHTML extracts a posting from a page's HTML. extraLD holds JSON-LD blocks captured
// separately (the bookmarklet sends them).
func FromHTML(pageURL, page string, extraLD []string) (*Posting, error) {
	blocks := extraLD
	for _, m := range reLDJSON.FindAllStringSubmatch(page, -1) {
		blocks = append(blocks, m[1])
	}
	if jp := FindJobPosting(blocks); jp != nil {
		jp.URL = firstNonEmpty(jp.URL, pageURL)
		return jp, nil
	}
	p := &Posting{URL: pageURL, Source: "page text (no structured job data)"}
	if m := reTitle.FindStringSubmatch(page); m != nil {
		p.Title = textutil.HTMLToText(m[1])
	}
	content := page
	if m := reMain.FindStringSubmatch(page); m != nil {
		content = m[2]
	}
	content = reChrome.ReplaceAllString(content, "")
	p.Text = textutil.HTMLToText(content)
	return p, nil
}

// FindJobPosting looks for a schema.org JobPosting in JSON-LD blocks.
func FindJobPosting(blocks []string) *Posting {
	for _, b := range blocks {
		var v any
		if err := json.Unmarshal([]byte(strings.TrimSpace(b)), &v); err != nil {
			continue
		}
		if jp := findJP(v); jp != nil {
			return jp
		}
	}
	return nil
}

func findJP(v any) *Posting {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			if p := findJP(x); p != nil {
				return p
			}
		}
	case map[string]any:
		if isType(t["@type"], "JobPosting") {
			p := &Posting{Source: "job data on the page (schema.org)"}
			p.Title, _ = t["title"].(string)
			desc, _ := t["description"].(string)
			if org, ok := t["hiringOrganization"].(map[string]any); ok {
				p.Company, _ = org["name"].(string)
			} else if s, ok := t["hiringOrganization"].(string); ok {
				p.Company = s
			}
			p.URL, _ = t["url"].(string)
			loc := ""
			if jl, ok := t["jobLocation"].(map[string]any); ok {
				if addr, ok := jl["address"].(map[string]any); ok {
					city, _ := addr["addressLocality"].(string)
					region, _ := addr["addressRegion"].(string)
					loc = strings.Trim(city+", "+region, ", ")
				}
			}
			if lt, _ := t["jobLocationType"].(string); strings.EqualFold(lt, "TELECOMMUTE") {
				loc = strings.Trim("Remote, "+loc, ", ")
			}
			// Descriptions are HTML, sometimes entity-escaped twice.
			text := textutil.HTMLToText(html.UnescapeString(desc))
			p.Text = withHeader(p.Title, p.Company, loc, text)
			return p
		}
		if g, ok := t["@graph"]; ok {
			return findJP(g)
		}
	}
	return nil
}

func isType(v any, want string) bool {
	switch t := v.(type) {
	case string:
		return t == want
	case []any:
		for _, x := range t {
			if s, _ := x.(string); s == want {
				return true
			}
		}
	}
	return false
}

func withHeader(title, company, location, body string) string {
	var head []string
	for _, s := range []string{title, company, location} {
		if s = strings.TrimSpace(s); s != "" {
			head = append(head, s)
		}
	}
	if len(head) == 0 {
		return body
	}
	return strings.Join(head, " · ") + "\n\n" + strings.TrimSpace(body)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---------- finding posting links in emails ----------

var reURL = regexp.MustCompile(`https?://[^\s<>"'\])}]+`)

// FindPostingURL returns the first link in an email body that points at a single job
// posting on a known hiring system or LinkedIn. Unknown links are ignored: emails are
// full of tracking, unsubscribe and logo links.
func FindPostingURL(body string) string {
	for _, raw := range reURL.FindAllString(body, -1) {
		raw = strings.TrimRight(raw, ".,;:!?")
		u, err := url.Parse(html.UnescapeString(raw))
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		path := u.Path
		switch {
		case (host == "boards.greenhouse.io" || host == "job-boards.greenhouse.io") && strings.Contains(path, "/jobs/"):
			return clean(u)
		case (host == "jobs.lever.co" || host == "jobs.eu.lever.co") && len(strings.Split(strings.Trim(path, "/"), "/")) >= 2:
			u.Path = strings.TrimSuffix(path, "/apply")
			return clean(u)
		case host == "jobs.ashbyhq.com" && len(strings.Split(strings.Trim(path, "/"), "/")) >= 2:
			u.Path = strings.TrimSuffix(path, "/application")
			return clean(u)
		case strings.Contains(host, ".myworkdayjobs.com") && strings.Contains(path, "/job/"):
			return clean(u)
		case host == "linkedin.com" || strings.HasSuffix(host, ".linkedin.com"):
			if id := LinkedInJobID(u); id != "" {
				return "https://www.linkedin.com/jobs/view/" + id + "/"
			}
		}
	}
	return ""
}

// clean drops tracking parameters.
func clean(u *url.URL) string {
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || lk == "trk" || lk == "trackingid" || lk == "refid" || lk == "source" || lk == "gh_src" || lk == "lever-source" {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String()
}

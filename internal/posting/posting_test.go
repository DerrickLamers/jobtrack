package posting

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// fakeNet serves canned responses by exact URL and records what was requested.
type fakeNet struct {
	pages map[string]string
	asked []string
}

func (f *fakeNet) RoundTrip(r *http.Request) (*http.Response, error) {
	f.asked = append(f.asked, r.URL.String())
	body, ok := f.pages[r.URL.String()]
	code := http.StatusOK
	if !ok {
		code, body = http.StatusNotFound, "not found"
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Request: r, Header: http.Header{}}, nil
}

func fetcher(pages map[string]string) (*Fetcher, *fakeNet) {
	n := &fakeNet{pages: pages}
	return &Fetcher{Client: &http.Client{Transport: n}}, n
}

var longDesc = strings.Repeat("Own the AWS landing zone, Terraform modules and CI/CD pipelines. ", 6)

func TestFetchKnownSystems(t *testing.T) {
	f, n := fetcher(map[string]string{
		"https://boards-api.greenhouse.io/v1/boards/inductiveautomation/jobs/4012345": `{"title":"Senior Cloud Engineer I","company_name":"Inductive Automation","location":{"name":"Remote"},
			  "absolute_url":"https://boards.greenhouse.io/inductiveautomation/jobs/4012345",
			  "content":"&lt;h3&gt;About the role&lt;/h3&gt;&lt;p&gt;` + longDesc + `&lt;/p&gt;&lt;ul&gt;&lt;li&gt;Kubernetes&lt;/li&gt;&lt;li&gt;AWS&lt;/li&gt;&lt;/ul&gt;"}`,
		"https://api.lever.co/v0/postings/expo/9f1c-uuid": `{"text":"Infrastructure Engineer","hostedUrl":"https://jobs.lever.co/expo/9f1c-uuid",
			  "descriptionPlain":"` + longDesc + `","categories":{"location":"Remote - US"},
			  "lists":[{"text":"What you'll do","content":"<li>Run EAS build infrastructure</li><li>On-call</li>"}],
			  "additionalPlain":"Benefits: yes"}`,
		"https://api.ashbyhq.com/posting-api/job-board/elicit?includeCompensation=true": `{"jobs":[{"id":"other","title":"Nope"},{"id":"AB12-cd","title":"IT Engineer","location":"Oakland",
			  "descriptionPlain":"` + longDesc + `","jobUrl":"https://jobs.ashbyhq.com/elicit/AB12-cd"}]}`,
		"https://everus.wd5.myworkdayjobs.com/wday/cxs/everus/External/job/Remote-USA/Systems-Architect_R1234": `{"jobPostingInfo":{"title":"Systems Architect","location":"Remote, USA",
			  "jobDescription":"<p>` + longDesc + `</p>","externalUrl":"https://everus.wd5.myworkdayjobs.com/External/job/Remote-USA/Systems-Architect_R1234"},
			  "hiringOrganization":{"name":"Everus Construction Group"}}`,
		"https://www.linkedin.com/jobs-guest/jobs/api/jobPosting/4087654321": `<section><h2 class="top-card-layout__title font-sans">Senior Cloud Solutions Architect</h2>
			 <a class="topcard__org-name-link topcard__flavor--black-link" href="#">  Magna Legal Services </a>
			 <div class="description__text"><section class="show-more-less-html"><div class="show-more-less-html__markup show-more-less-html__markup--clamp-after-5">
			 <p>` + longDesc + `</p><ul><li>Azure</li></ul></div><button class="show-more-less-html__button">Show more</button></section></div></section>`,
	})

	cases := []struct {
		url, title, company, source, contains string
	}{
		{"https://boards.greenhouse.io/inductiveautomation/jobs/4012345?gh_src=abc", "Senior Cloud Engineer I", "Inductive Automation", "Greenhouse API", "• Kubernetes"},
		{"https://job-boards.greenhouse.io/inductiveautomation/jobs/4012345", "Senior Cloud Engineer I", "Inductive Automation", "Greenhouse API", "About the role"},
		{"https://jobs.lever.co/expo/9f1c-uuid/apply", "Infrastructure Engineer", "", "Lever API", "• Run EAS build infrastructure"},
		{"https://jobs.ashbyhq.com/elicit/AB12-cd/application", "IT Engineer", "", "Ashby API", "Oakland"},
		{"https://everus.wd5.myworkdayjobs.com/en-US/External/job/Remote-USA/Systems-Architect_R1234", "Systems Architect", "Everus Construction Group", "Workday API", "Remote, USA"},
		{"https://www.linkedin.com/jobs/view/senior-cloud-solutions-architect-at-magna-legal-services-4087654321/?trk=x", "Senior Cloud Solutions Architect", "Magna Legal Services", "LinkedIn public job page", "• Azure"},
		{"https://www.linkedin.com/jobs/search/?currentJobId=4087654321&keywords=cloud", "Senior Cloud Solutions Architect", "Magna Legal Services", "LinkedIn public job page", "Terraform"},
	}
	for _, c := range cases {
		p, err := f.Fetch(context.Background(), c.url)
		if err != nil {
			t.Errorf("%s: %v (requested %v)", c.url, err, n.asked[len(n.asked)-1])
			continue
		}
		if p.Title != c.title || p.Company != c.company || p.Source != c.source || !strings.Contains(p.Text, c.contains) {
			t.Errorf("%s:\n got title=%q company=%q source=%q\n text=%.200q", c.url, p.Title, p.Company, p.Source, p.Text)
		}
	}
}

func TestFetchGenericPages(t *testing.T) {
	f, _ := fetcher(map[string]string{
		"https://careers.agelessrx.com/jobs/sr-it-sysadmin": `<html><head><title>Careers</title>
			<script type="application/ld+json">{"@context":"https://schema.org","@graph":[{"@type":"Organization","name":"x"},
			 {"@type":"JobPosting","title":"Senior IT Systems Administrator","jobLocationType":"TELECOMMUTE",
			  "hiringOrganization":{"@type":"Organization","name":"AgelessRx"},
			  "description":"&lt;p&gt;` + longDesc + `&lt;/p&gt;"}]}</script></head><body>app</body></html>`,
		"https://example-co.com/careers/123": `<html><head><title>Network Engineer | Example Co</title></head><body>
			<nav>Home About Careers</nav><main><h1>Network Engineer</h1><p>` + longDesc + `</p></main><footer>© 2026</footer></body></html>`,
		"https://spa.example.com/job/1": `<html><head><title>Loading…</title></head><body><div id="root"></div><script>app()</script></body></html>`,
	})

	p, err := f.Fetch(context.Background(), "https://careers.agelessrx.com/jobs/sr-it-sysadmin")
	if err != nil || p.Title != "Senior IT Systems Administrator" || p.Company != "AgelessRx" || !strings.Contains(p.Text, "Remote") {
		t.Fatalf("json-ld: %+v %v", p, err)
	}
	p, err = f.Fetch(context.Background(), "https://example-co.com/careers/123")
	if err != nil || strings.Contains(p.Text, "Home About") || strings.Contains(p.Text, "©") || !strings.Contains(p.Text, "Network Engineer") {
		t.Fatalf("main text: %+v %v", p, err)
	}
	if _, err = f.Fetch(context.Background(), "https://spa.example.com/job/1"); !errors.Is(err, ErrNeedsBrowser) {
		t.Fatalf("JS-only page should ask for the browser button, got %v", err)
	}
	if _, err = f.Fetch(context.Background(), "https://example-co.com/careers/gone"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("404 should say the posting is gone, got %v", err)
	}
	if _, err = f.Fetch(context.Background(), "ftp://x"); err == nil {
		t.Fatal("non-web URL should be rejected")
	}
}

func TestPrivateAddressesRefused(t *testing.T) {
	_, err := New().Fetch(context.Background(), "http://127.0.0.1:1/job")
	if err == nil || !strings.Contains(err.Error(), "private address") {
		t.Fatalf("want private-address refusal, got %v", err)
	}
}

func TestFindPostingURL(t *testing.T) {
	cases := map[string]string{
		"View job: https://www.linkedin.com/comm/jobs/view/4087654321/?trackingId=abc&refId=x":               "https://www.linkedin.com/jobs/view/4087654321/",
		"See the role <https://boards.greenhouse.io/inductiveautomation/jobs/4012345?gh_src=e1>.":            "https://boards.greenhouse.io/inductiveautomation/jobs/4012345",
		"Logo https://cdn.example.com/x.png then https://jobs.lever.co/expo/9f1c-uuid/apply?lever-source=Li": "https://jobs.lever.co/expo/9f1c-uuid",
		"https://jobs.ashbyhq.com/elicit/AB12-cd/application":                                                "https://jobs.ashbyhq.com/elicit/AB12-cd",
		"Unsubscribe https://example.com/u?x=1 and https://www.linkedin.com/jobs/ (no id)":                   "",
	}
	for in, want := range cases {
		if got := FindPostingURL(in); got != want {
			t.Errorf("FindPostingURL(%q) = %q, want %q", in, got, want)
		}
	}
}

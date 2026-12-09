# jobtrack

A self-hosted tracker for a job search. It watches the Microsoft 365 mail folder where you
file application emails and keeps a record of every application: when you applied, which
resume you sent, the job posting, and whether you heard back.

- **Reads your applications folder** through Microsoft Graph, read-only.
- **Sorts each email** as *applied*, *rejected*, *interview* or *other*, pulls out the
  company and job title, and links it to the right application. If a rejection arrives with
  no confirmation on file, it creates the application anyway.
- **Review queue** for anything it can't place, where you fix the details and pick the application.
- **Resumes:** keeps every version you send, records which one went with each application,
  and shows response rates per version.
- **Job postings:** saves a copy of each posting (from emails, a link, a bookmark button or
  pasted text), so you still have it after the employer takes it down.
- **Dashboard:** status counts, sortable columns, search (including posting text), filters by
  status and resume, bulk resume assignment, per-application email timeline, and CSV export.
- Go, with Postgres for storage. Runs as two containers (the app and Postgres) with Docker Compose.

## Contents

1. [Set up Microsoft sign-in](#1-set-up-microsoft-sign-in-one-time)
2. [Run it](#2-run-it)
3. [Configuration](#configuration)
4. [How emails are classified](#how-emails-are-classified)
5. [How status works](#how-status-works)
6. [Interviews](#interviews)
7. [Resumes](#resumes)
8. [Job postings](#job-postings)
9. [Upgrading](#upgrading)
10. [Backups](#backups)
11. [Security notes](#security-notes)
12. [Troubleshooting](#troubleshooting)
13. [Development](#development)

## 1. Set up Microsoft sign-in (one time)

jobtrack signs in with a device code, which needs no client secret and no redirect URL.

1. Go to **entra.microsoft.com → Identity → Applications → App registrations → New registration**.
   - Name: `jobtrack`
   - **Supported account types:** this has to match the kind of mailbox:
     - **Work or business mailbox** (your own domain on Microsoft 365): choose
       *Accounts in this organizational directory only*.
     - **Personal mailbox** (outlook.com, hotmail.com, Microsoft 365 Personal/Family): choose
       *Personal Microsoft accounts only*.
   - Redirect URI: leave blank.
2. On the app's **Overview**, copy the **Application (client) ID**, plus the
   **Directory (tenant) ID** if it's a work account.
3. **Authentication → Advanced settings → Allow public client flows → Yes**, then Save.
4. **API permissions → Add a permission → Microsoft Graph → Delegated permissions → `Mail.Read`**.
   `offline_access` is requested at sign-in automatically. On a work tenant that doesn't
   let users consent on their own, click **Grant admin consent**.

Then set `GRAPH_TENANT_ID` (see [Configuration](#configuration)): your tenant ID for a work
account, or `consumers` for a personal one. The account type can't easily be changed later,
so if you picked the wrong one, create a new registration.

## 2. Run it

```sh
cp .env.example .env      # fill in GRAPH_CLIENT_ID, GRAPH_TENANT_ID, POSTGRES_PASSWORD
docker compose up -d --build
```

Open the dashboard and click **Sign in to Microsoft 365**. It shows a code: enter it at
microsoft.com/devicelogin and sign in, then reload the dashboard. The first sync starts
right away and imports everything already in the folder, then runs every `POLL_INTERVAL`.

### Reaching the dashboard

**Directly:** add this under the `jobtrack` service in `compose.yaml` (4-space indent, at
the same level as `networks`), then browse to port 8080:

```yaml
    ports:
      - "8080:8080"
```

**Through Traefik on the same Docker host:** `compose.yaml` includes labels for an
external network called `proxy`. Change the `Host()` rule and the network name to match
your setup. To get a trusted certificate, uncomment the `certresolver` label and set it to
the **exact name** of a resolver in Traefik's static config (`certificatesResolvers.<name>`).
If the name doesn't match, or the line stays commented out, Traefik serves its self-signed
"TRAEFIK DEFAULT CERT" and the browser warns.

**Through Traefik on a different machine:** Docker labels are only read by a Traefik
running on the same Docker host. Instead, remove the `labels:` block and `proxy` from
`networks`, publish port 8080 as above, and add a route to Traefik's file-provider config:

```yaml
http:
  routers:
    jobtrack:
      rule: Host(`jobs.example.com`)
      entryPoints: [websecure]
      service: jobtrack
      tls:
        certResolver: cloudflare        # your resolver's name
  services:
    jobtrack:
      loadBalancer:
        servers:
          - url: http://<jobtrack-host-ip>:8080
```

**Protect the dashboard.** It has no login of its own unless you set
`BASIC_AUTH_USER`/`BASIC_AUTH_PASS`, or put an auth middleware in front of it in Traefik.

## Configuration

Set in `.env`:

| Variable | Default | |
|---|---|---|
| `POSTGRES_PASSWORD` | (required) | Used by compose for the database and `DATABASE_URL` |
| `GRAPH_CLIENT_ID` | (required) | App registration's client ID |
| `GRAPH_TENANT_ID` | `common` | Work account: your Directory (tenant) ID (or `organizations`). Personal account: `consumers` |
| `MAIL_FOLDER` | `Applications` | Folder name; use a path like `Inbox/Applications` if it's nested |
| `POLL_INTERVAL` | `15m` | How often to check for mail (Go duration: `5m`, `1h`) |
| `STALE_DAYS` | `30` | After this many days at Applied with no reply, an application shows as "No response" |
| `BASIC_AUTH_USER` / `BASIC_AUTH_PASS` | | Optional dashboard login; set both or neither |
| `LISTEN_ADDR` | `:8080` | Address the app listens on inside the container |
| `DATABASE_URL` | (set by compose) | Postgres URL; only set it yourself if you run without compose |

## How emails are classified

The rules live in `internal/classify` and are plain phrase matching, so they're
predictable and easy to test. Each email's page shows a **Why** line with the rule that
decided it.

In order:

1. **Rejection** if it contains a rejection phrase ("decided to move forward with other
   candidates", "will not be moving forward", "position has been filled", …). This wins over
   everything else, so "thanks for interviewing, but we've decided…" is a rejection.
2. **Applied** if the subject is a confirmation ("Thank you for applying", "We've received
   your…") and doesn't mention an interview or assessment. The body can say anything after
   that.
3. **Interview** if a sentence in the body is a real invitation ("we'd like to schedule an
   interview", "please complete the online assessment", a Calendly link). Phrases inside
   hedged sentences don't count, e.g. "*if* you're a fit, we'll reach out to schedule a phone
   screen", "qualified candidates *will be contacted*", "our process *typically* includes…".
4. **Interview** if the subject mentions an interview, assessment or phone screen.
5. **Rejection, sent to review** if it only has soft signals ("unfortunately", "keep your
   resume on file", "wish you the best"), so you confirm it.
6. **Applied** if the body has a confirmation phrase.
7. **Other** otherwise. "Other" emails are linked to an application if one clearly matches,
   or listed under the review page's "other" section, where you can reclassify them.

The company comes from the hiring system's sender name (Greenhouse, Lever, Workday, Ashby,
iCIMS and others), from the text ("…the X position at Company"), or from the sender's
domain. The job title comes from the text or the subject. Emails are matched to an
existing application by company plus a loose match on the job title. If it isn't clear
which of several applications at one company an email is about, it goes to review.

## How status works

- **Applied → Interviewing → Rejected/Offer.** Interview emails set Interviewing, and
  rejection emails set Rejected. Confirmation emails never change status. They only fill in
  the job title and move the applied date back to the earliest confirmation.
- **Newer wins.** An email only changes the status if it's at least as new as the last
  status change. So a status you set by hand (an interview arranged by phone, an offer)
  isn't undone by an older email, but a newer rejection still updates it.
- **"No response"** isn't stored. It's shown for any application still at Applied after
  `STALE_DAYS`.
- The **Interviewing** card on the dashboard counts applications at that status *now*.
  For "ever reached an interview", see [Interviews](#interviews).
- **Deleting** an application sends its emails back to the review queue.

## Interviews

Each application has a **Reached interview or assessment** checkbox, kept separately from
its status so a later rejection doesn't erase it.

- **Turned on by** interview or assessment emails, and by setting the status to
  Interviewing or Offer.
- **Tick it yourself** for interviews arranged outside email. **Untick it** if an email
  was misread.
- The **Interviews** column on the Resumes page counts this flag.

## Resumes

The **Resumes** page keeps each version you send: PDF, DOCX, DOC, RTF, ODT, TXT or MD,
up to 10 MB. Files are stored in Postgres, so database backups cover them.

- **Setting the resume:**
  - On an application's page: the dropdown starts at "None" unless one is saved. A
    **Use last** link fills in the resume you used most recently. Nothing is saved until
    you click Save, so editing an application's notes never assigns a resume by accident.
  - On the **Add** page: the dropdown preselects the resume you used last.
  - **In bulk:** tick applications on the dashboard and click **Set resume**.
- **Finding gaps:** filter the dashboard by resume, including "No resume set".
- **Stats per resume:** how many applications used it, the share that heard back
  (rejection, interview or offer), the share that reached an interview, and offers. Rates
  are greyed out below 10 applications, because a handful of results is mostly chance.
- **Old versions:** upload a new version rather than replacing a file, so the record of
  what each company saw stays accurate. Archive old versions to hide them from the
  dropdowns; they stay on the applications that used them. A resume can only be deleted if
  no application uses it.

## Job postings

Each application can keep a copy of its job posting, so you still have the description after
the employer takes it down, which is often right before an interview or callback.

- **From emails, automatically.** If an email links to the posting (LinkedIn's confirmations
  always do; Greenhouse, Lever, Ashby and Workday links are recognised too), jobtrack saves
  the link and fetches the description after the next sync. It tries up to 3 times, and the
  application page shows the last error if it can't. The first time a version with this
  feature starts, it also scans emails you already have.
- **Paste a link** in the Job posting section of an application, or on the Add page, and click
  Fetch. How each site is read:
  - **Greenhouse, Lever, Ashby and Workday:** through their public job-board APIs.
  - **LinkedIn:** through its public job page.
  - **Other sites:** through the structured job data most careers pages include for search
    engines, falling back to the page's main text.
- **Bookmark button** (the **Bookmark button** page in the menu): drag it to your bookmarks bar
  once, then click it on any posting. A jobtrack window opens with the description filled in and
  the matching application picked, either the one with the same posting link or the newest open
  application at that company. Check it and click Save. This works on pages a server can't
  fetch, like ones behind a sign-in or that need JavaScript. On cluttered pages, select just the
  description first; only the selection is sent. If nothing happens, allow pop-ups for that site.
  The button is tied to the dashboard's address, so drag it again if that address changes.
- **Paste the text** directly as a last resort.

If an application has no job title, the posting's title fills it in. Dashboard search
covers posting text too: searching "Terraform" finds every application whose posting mentions it.

## Upgrading

```sh
# replace the project folder with the new version, keeping your .env, then:
docker compose up -d --build
```

Everything else happens at startup, and the container log says what changed:

- **Database changes** (numbered files in `internal/store/migrations`) apply automatically.
- **Re-check after rule changes:** when the classification rules change (`RulesVersion` in
  `classify.go`), jobtrack re-checks every email it sorted on its own, not ones you resolved
  by hand. It corrects statuses and interview flags those emails had set.

Back up first (below) before a big upgrade.

## Backups

Everything is in Postgres: applications, emails, resumes, postings, and the Microsoft
sign-in token. Back up the database, not the container.

```sh
# from the project folder
docker compose exec -T db pg_dump -U jobtrack -Fc jobtrack > jobtrack-$(date +%F).dump

# restore (replaces what's currently in the database)
docker compose exec -T db pg_restore -U jobtrack -d jobtrack --clean --if-exists < jobtrack-2026-12-09.dump
```

Run the dump on a schedule (cron, or a small backup container) and copy the files somewhere
off the host, such as a NAS that's itself backed up offsite.

## Security notes

- **Mailbox access:** `Mail.Read` covers the whole mailbox, because Graph has no
  delegated permission limited to one folder. jobtrack only ever reads the folder you set.
- **Treat the database as sensitive.** The sign-in token lives in Postgres
  (`sync_state` table). Use **Disconnect mailbox** at the bottom of the dashboard to forget it.
- **Put a login in front of the dashboard:** basic auth or a Traefik auth middleware. Form
  posts from other sites are rejected.
- **Fetching postings:** jobtrack only fetches public internet addresses, never private,
  loopback or link-local ones, since posting links can arrive in emails. Links found in
  emails are only followed when they point at a known job board.
- **Bookmark button:** it only pre-fills a form. Nothing is saved until you click Save.

## Troubleshooting

| Symptom | Fix |
|---|---|
| `AADSTS9002346 … configured for use by Microsoft Account users only` | The registration is for personal accounts: set `GRAPH_TENANT_ID=consumers`. |
| Sign-in says the app isn't available for your account, or your account isn't in the tenant | The registration's account type doesn't match your mailbox. Work registration: set `GRAPH_TENANT_ID` to your tenant ID and sign in with the work account. Otherwise see [step 1](#1-set-up-microsoft-sign-in-one-time). |
| "Microsoft sign-in expired or was revoked" banner | Click **Sign in to Microsoft 365** again. Long inactivity, a password change or tenant policy can revoke the token. |
| `mail folder "Applications" not found` | Check `MAIL_FOLDER`; for a folder inside the inbox use `Inbox/Applications`. The error lists the folders it found. |
| `go-yaml … did not find expected key` when deploying | Indentation in `compose.yaml` is off, usually around an edited `ports:` block. Use spaces only; `ports:` lines up with `networks:` (4 spaces), and its `- "8080:8080"` item is 6 spaces in. |
| Browser shows "TRAEFIK DEFAULT CERT" | The router has no working cert resolver. See [Reaching the dashboard](#reaching-the-dashboard). Traefik's log shows the exact reason: `docker logs traefik 2>&1 \| grep -iE "jobtrack\|acme\|resolver"`. |
| An email was sorted wrong | Open it from the application or review page to see the **Why** line, fix it by hand (review page or application page), and see [Development](#development) to adjust the rules. |
| A posting says "Couldn't fetch it" | Use the bookmark button on the posting, or paste the text. LinkedIn sometimes blocks server requests, and closed postings return "gone". |

The container log (`docker compose logs -f jobtrack`) records each sync, every email
processed (type, company, role), posting fetches and errors. `GET /healthz` returns `ok`
when the app can reach the database; the container's health check uses it.

## Development

```sh
go test ./...                     # unit tests (classifier, posting fetcher, HTML→text)

# integration tests need a throwaway Postgres database; they drop and recreate its schema
TEST_DATABASE_URL='postgres://postgres@localhost:5432/jobtrack_test?sslmode=disable' go test ./...
```

**Fixing a misclassified email:** add it to `internal/classify/classify_test.go` as a test
case, then adjust the phrase lists at the top of `classify.go` until the test passes. If the
fix should apply to emails already stored, bump `RulesVersion` in `classify.go`.

### Code map

| Path | |
|---|---|
| `cmd/jobtrack` | Entry point: config, startup tasks, sync loop, web server, `healthcheck` subcommand |
| `internal/config` | Environment variables |
| `internal/graph` | Microsoft Graph: device code sign-in, token refresh, folder lookup, delta sync |
| `internal/syncer` | Poll loop: fetch new mail, hand it to the tracker, then fetch pending postings |
| `internal/classify` | Email rules (`classify.go`), company/title extraction and hiring-system domains (`extract.go`), matching (`match.go`) |
| `internal/tracker` | Turns emails into applications; review decisions; re-check after rule changes; posting capture |
| `internal/posting` | Fetches job postings from hiring systems, LinkedIn and generic pages; finds posting links in emails |
| `internal/store` | Postgres queries and numbered migrations |
| `internal/textutil` | HTML to plain text |
| `internal/web` | Dashboard handlers, templates and CSS (embedded in the binary) |

## Not built yet

- Moving or labeling emails in the mailbox (would need `Mail.ReadWrite`)
- LLM fallback for emails the rules can't classify
- Interview dates and stages, follow-up reminders, and tracking where each application came from
- Scheduled backups, Prometheus metrics, and CI/CD

# jobtrack

Watches a Microsoft 365 mail folder full of job application emails and keeps a tracker
of every application: when you applied, whether you got a rejection or an interview
request, and which ones have gone quiet.

- Reads one folder (default `Applications`) through Microsoft Graph, read-only.
- Sorts each email as **applied**, **rejected**, **interview** or **other** using
  phrase rules, and pulls out the company and job title.
- Links rejections and interview requests to the matching application by company and
  a loose job title match. If a rejection arrives with no confirmation on file, it
  creates the application anyway and adds a note.
- Anything it can't place goes to a **Review** queue in the dashboard, where you fix the
  details and choose the application.
- Dashboard: status counts, filters, search, per-application email timeline, manual
  add/edit, CSV export.
- Postgres for storage; one Go binary; one Docker container.

## 1. Register an app in Entra ID (one time)

1. Go to **entra.microsoft.com → Identity → Applications → App registrations → New registration**.
   - Name: `jobtrack`
   - Supported account types: *Accounts in this organizational directory only*
   - Redirect URI: leave blank
2. On the new app's **Overview**, copy the **Application (client) ID** and the
   **Directory (tenant) ID**.
3. **Authentication → Advanced settings → Allow public client flows → Yes**, then Save.
   (This turns on device code sign-in. No client secret is needed.)
4. **API permissions → Add a permission → Microsoft Graph → Delegated permissions →
   `Mail.Read`**. `offline_access` is requested at sign-in automatically. If your tenant
   doesn't let users consent on their own, click **Grant admin consent**.

About the permission: Graph has no delegated scope limited to one folder, so `Mail.Read`
covers the whole mailbox. jobtrack only ever asks for the folder you configure. The
refresh token is stored in Postgres (`sync_state` table), so treat the database as sensitive.

## 2. Run it

```sh
cp .env.example .env    # fill in GRAPH_CLIENT_ID, GRAPH_TENANT_ID, POSTGRES_PASSWORD
docker compose up -d --build
```

`compose.yaml` includes Traefik labels for an external `proxy` network. Change the
`Host()` rule and the network name to match your setup, or reach
it directly on 8080 by adding `ports: ["8080:8080"]` under the `jobtrack` service.

Open the dashboard and click **Sign in to Microsoft 365**. It shows a code; enter it at
microsoft.com/devicelogin and sign in. The first sync starts right away and imports
everything already in the folder, then runs every `POLL_INTERVAL`.

## Configuration

| Variable | Default | |
|---|---|---|
| `DATABASE_URL` | (required) | Postgres URL. Set by compose. |
| `GRAPH_CLIENT_ID` | (required) | App registration client ID |
| `GRAPH_TENANT_ID` | `common` | Your tenant ID (recommended), or `organizations` |
| `MAIL_FOLDER` | `Applications` | Folder name; use `Inbox/Applications` if it's nested |
| `POLL_INTERVAL` | `15m` | Go duration |
| `STALE_DAYS` | `30` | After this many days with no reply, an application shows as "No response" |
| `LISTEN_ADDR` | `:8080` | |
| `BASIC_AUTH_USER` / `BASIC_AUTH_PASS` | | Optional dashboard login. Traefik middleware works too. |

## How status works

- An application's status changes only when an email is **at least as new** as the last
  status change. If you set something by hand (an interview arranged by phone, an offer),
  an older email won't undo it, but a newer rejection still will.
- Confirmation emails never change status. They only fill in the job title and pull the
  applied date back to the earliest one.
- "No response" isn't stored. It's shown for any application still at *Applied* after
  `STALE_DAYS`.
- Deleting an application sends its emails back to the review queue.

## Resumes

The **Resumes** page keeps each resume version you send (PDF, DOCX, DOC, RTF, ODT, TXT or MD,
up to 10 MB). Files are stored in Postgres, so your database backups cover them.

- Set the resume on an application's page, or tick several applications on the dashboard and
  use **Set resume**. Pickers preselect the resume you used last.
- Filter the dashboard by resume, including "No resume set" for backfilling.
- The Resumes page shows, for each version, how many applications used it, how many heard
  back, and how many reached an interview (counted even if the application was later rejected).
  Rates are greyed out below 10 applications, because a handful of results is mostly chance.
- Upload a new version instead of replacing a file, so the record of what each company saw
  stays accurate. Archive old versions to hide them from the pickers. A resume can only be
  deleted if no application uses it.

## Job postings

Each application can keep a copy of its job posting, so you still have the description
after the employer takes it down (often right before an interview or callback).

- **From emails, automatically.** If a confirmation email links to the posting (LinkedIn's
  always do; Greenhouse, Lever, Ashby and Workday links are recognised too), jobtrack saves
  the link and fetches the description after the next sync. It tries up to 3 times.
  The first time this version starts, it also scans emails you already have.
- **Paste a link** in the Job posting section of an application (or on the Add form) and
  click Fetch. Greenhouse, Lever, Ashby and Workday are read through their public job-board
  APIs, LinkedIn through its public job page, and other sites through the job data most
  careers pages include for search engines, falling back to the page text.
- **Bookmark button** (see the Bookmark button page): drag it to your bookmarks bar, then
  click it on any posting. It sends the page to jobtrack, which matches it to an application
  for you to confirm. This works on pages a server can't fetch (sign-in or JavaScript only).
  Select just the description first on cluttered pages; only the selection is sent.
- **Paste the text** directly as a last resort.

Dashboard search also searches posting text, e.g. "Terraform" finds every application whose
posting mentions it. jobtrack only fetches public internet addresses, never private or
local ones, since links can arrive in emails.

## Interviews

Each application has a **Reached interview or assessment** flag, separate from its status,
so a later rejection doesn't erase it. Interview and assessment emails turn it on, and so does
setting the status to Interviewing or Offer. You can tick or untick it on the application page.
The Interviews column on the Resumes page counts this flag.

## Tuning the rules

Classification is in `internal/classify`. The phrase lists are at the top of
`classify.go`, sender domains for hiring systems and job boards are in `extract.go`,
and `classify_test.go` holds realistic sample emails. When an email gets sorted wrong,
add it as a test case, then adjust the phrases until the test passes. Each email's page shows
*why* it was classified the way it was. When a change should apply to emails already stored,
bump `RulesVersion` in `classify.go`: on the next start, jobtrack re-checks every email it
placed on its own (not ones you resolved by hand) and fixes statuses those emails set.

```sh
go test ./internal/classify/
# integration tests need a throwaway database:
TEST_DATABASE_URL='postgres://postgres@localhost:5432/jobtrack_test?sslmode=disable' go test ./...
```

## Not in v1

- Moving or labeling emails in the mailbox (that would need `Mail.ReadWrite`)
- LLM fallback for emails the rules can't classify

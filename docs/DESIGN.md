# proton-mcp contract (shared by all pieces)

## Purpose
Go MCP server that lets Claude (claude.ai connector and Claude Code) work on a Proton
mailbox through an existing in-cluster Proton Bridge (IMAP 1143 STARTTLS, SMTP 1025
STARTTLS). Public repo github.com/zekihan/proton-mcp, AGPL-3.0-only like family-tab.
Nothing personal or secret in the repo: no real addresses, chat IDs, hostnames other than
examples. Tests use fake IMAP/SMTP servers.

## Image
ghcr.io/zekihan/proton-mcp, built like family-tab (goreleaser + zekihan/release-workflows
decide/publish, distroless base ghcr.io/zekihan/distroless, USER 25120:25120).
Ports: 8080 http, 9090 metrics (internal listener, go-commons metrics like family-tab).
Volume /data (SQLite at /data/proton-mcp.db, the compiled PDF library in /data/cache).
/tmp emptyDir. readOnlyRootFilesystem. Memory limit 512Mi, see [Reading limits](#reading-limits).

## Environment (all names fixed)
PUBLIC_URL            https://proton-mcp.example.com
LISTEN_ADDR           :8080
METRICS_ADDR          :9090
DB_PATH               /data/proton-mcp.db
LOG_LEVEL             INFO
OIDC_ISSUER           https://auth.example.com
OIDC_CLIENT_ID        browser client for the approval page (homelab: proton-mcp)
OIDC_CLIENT_SECRET    secret
OWNER_SUBJECT         the only Authelia subject accepted (both browser and MCP tokens)
MCP_CLIENT_ID         MCP clients, comma-separated (homelab: proton-mcp-mcp, -chatgpt); empty disables /mcp
MCP_AUDIENCE          defaults to PUBLIC_URL + /mcp
COOKIE_INSECURE       "false"
IMAP_ADDR             bridge.example.com:1143
SMTP_ADDR             bridge.example.com:1025
BRIDGE_USERNAME       secret
BRIDGE_PASSWORD       secret
BRIDGE_CA_FILE        optional PEM CA bundle used exclusively for Bridge STARTTLS; other HTTPS uses system roots
TELEGRAM_BOT_TOKEN    secret
TELEGRAM_CHAT_ID      secret
SEND_DELAY            3m   (Go duration)
APPROVAL_TTL          1h
MAX_BODY_BYTES        40960   (one part of a body in read_message; larger values count as 40960)
TELEGRAM_API_URL      https://api.telegram.org (HTTPS required except on loopback)
SAVE_SENT_COPY        false

## HTTP surface
/livez                        200 when SQLite is OK; 503 otherwise, JSON detail; no Bridge checks
/healthz                      200 when DB ok AND IMAP login AND SMTP auth to Bridge succeed (cached ~30s, one shared check with a 5s total budget and 3s per probe); 503 otherwise, JSON detail
/mcp                          MCP streamable HTTP, bearer JWT (RS256, issuer JWKS, aud=MCP_AUDIENCE, sub=OWNER_SUBJECT)
/.well-known/oauth-protected-resource  resource metadata naming OIDC_ISSUER
/auth/login, /auth/callback, /auth/logout   browser OIDC (PKCE) session for approval pages; renewal rotates the session token
/approve/{id}                 GET shows the exact pending action; POST approve / reject (CSRF-protected, owner session required)
/queued/{id}/cancel           POST cancel a queued action (owner session, CSRF)
Security headers, no external assets. The server fetches nothing from the internet for a
page. Only read_linked_picture downloads anything a mail names.

## Tools (MCP)
Ungated:
- list_folders
- list_messages(folder, limit<=100, cursor, unread_only)
- search_messages(folder, query fields: from,to,subject,text,since,before, limit<=100, cursor)
  From, to and subject are compared here with the decoded names, addresses and subject,
  because Bridge searches the encoded headers and never finds words with other letters than
  ASCII in them. Text is searched by Bridge in the raw mail, also in its quoted-printable form.
  It misses phrases that a line break divides and bodies in base64.
  Both listings return each mail's Message-ID, because All Mail repeats what is in Spam and
  Trash under other UIDs.
- read_message(folder, uid, format?, offset?)  -> BODY.PEEK (never sets \Seen); see
  [Reading mail](#reading-mail)
- read_attachment(folder, uid, number, pages?, as?)  a PDF or picture in the mail
- read_linked_picture(folder, uid, number)  downloads one picture the mail links to
- mark_messages(folder, uids[], read bool), up to 100 UIDs
- move_messages(folder, uids[], to_folder)  (incl. Trash; discard_draft == move to Trash), up to 100 UIDs
  Without MOVE, the service copies once and removes only the selected UIDs. When COPYUID
  confirms the exact set, it retries an explicitly refused flag update once on the same
  selection. A lost reply or failed cleanup calls for checking both folders before another move.
- save_draft(to[], cc[], subject, body_text, in_reply_to_folder?, in_reply_to_uid?, replace_draft_uid?)
  -> APPEND to Drafts with \Draft; sets In-Reply-To/References when replying.
  When replace_draft_uid is given AND that UID is recorded in the DB as created by this server,
  the old copy is expunged (UID EXPUNGE) without approval; otherwise refuse to expunge.
  If the APPEND reply is lost or lacks a usable APPENDUID, leave the old draft alone,
  claim no new UID and tell the caller to check Drafts before saving again.
  No attachments in v1.
- cancel_send(action_id)  cancel a queued or pending action
- get_action(action_id)   status: pending|approved_queued|cancelled|rejected|expired|stalled|sent|failed|done
- Gated and get_action results include approval_url (PUBLIC_URL/approve/{id}) while the action is pending, stalled or queued, so the link can be shared even when Telegram is unavailable.
Gated (create a pending action, Telegram ping with link PUBLIC_URL/approve/{id}, return action id + status, NEVER "sent"):
- send_draft(draft_uid)  snapshot the draft (full RFC822 bytes + sha256) at request time;
  approval page renders From/To/Cc/Bcc(reject any Bcc)/Subject/body from the snapshot.
- forward_message(folder, uid, to[], note_text)  body-only forward, no attachments; snapshot built at request time.
- delete_permanently(folder, uids[])  up to 100 UIDs in Trash or Spam; snapshot lists the messages.

## Reading mail
read_message returns the visible text. Hidden elements, comments, styles and scripts are
dropped, table cells in a row are separated with " | ", and the description of a picture
appears as "[picture: ...]". The body is wrapped in
<untrusted_email from="..." subject="...">...</untrusted_email>, and every reading result says
that names and descriptions are untrusted too.

- **Versions.** A mail with a plain-text and an HTML version returns the plain text, or the
  HTML text when the plain one has less than a third of its length. `format` names the
  version returned, `other_format` the one also there, and the `format` argument (`plain` or
  `html`) asks for it. The approval page and forwarding keep using the plain text.
- **Parts.** A body over MAX_BODY_BYTES comes in parts that end with a line. `next_offset`
  is the `offset` of the next part, in bytes of the text before escaping.
- **Numbers.** Attachments and embedded pictures share one numbering, for read_attachment.
  Linked pictures have their own, with host and description, for read_linked_picture. Hidden
  pictures and those of one pixel are left out. The first 100 of each are listed.
- **sender_verified** is true when all of this holds: there is exactly one address in one
  From header; at least one `Authentication-Results: mail.protonmail.ch` header has a DMARC
  result; every such result is a pass for exactly the domain of that address; the newest
  Received header was added by a server under protonmail.ch; and X-Pm-Origin says external.
  The last two tell mail that Proton received from imported mail, whose results were there
  before. A forged pass beside a real result fails, because every result counts. Results by
  another name, such as mailin036.protonmail.ch in mail from 2022, don't count.

read_attachment decides by content, not by the declared type. It returns text and pictures as
MCP content without a structured result, because clients that prefer one leave pictures out.

- A PDF page with text returns the text, with a note when the page also has pictures. A page
  without text, or any page with `as: picture`, returns a JPEG of the page. `pages` is a page
  or a range such as `3-8`. `next_page` names the first page not returned.
- Some PDFs, such as the statements of one bank, have text whose fonts do not say which
  characters it is. A page whose text is more than a quarter control characters, private
  characters or Latin-1 symbols and accented letters returns a picture, and says why.
- Text is only divided between pages. A single page with more text than one call returns is
  cut and says so. Filled-in form fields and notes count as text of the page.
- A picture (PNG, JPEG, WebP, GIF) returns as a new JPEG, turned as its camera says, so no crafted file is passed on.
- Password-protected and damaged PDFs are reported as such. Other files are listed but not
  read.

read_linked_picture takes a number and never an address, so a mail cannot make an agent send
data out in a link. HTTPS on port 443 only, at most three redirects, no cookies, no referrer.
The address of every connection is checked after name resolution and must be public. The
sender can see the download, so it only happens on request.

## Reading limits
The server has to stay within 512 MB, whatever a mail contains.

| What | Limit |
| --- | --- |
| Mail | 64 MB; text parts 16 MB together; 1,000 parts; 1 MB of headers for each part; 2 MB for one tag or run of text in HTML |
| Attachment | 20 MB |
| PDF | 100 pages; 192 MB of memory for the library |
| One read_attachment call | 20 pages, 40 KiB of text, 4 pictures |
| Returned picture | 1,568 pixels a side, 1 MB |
| Picture before decoding | 40 million pixels, and 200 MB of memory for decoding |
| Linked picture | 10 MB |

One document, or mail over 5 MB, is fetched and read at a time, for at most 30 seconds, and
waits up to 30 seconds for its turn. Requesting or reviewing a large message takes a turn too. Work that outlives its time keeps its turn until it ends.
At most two smaller mails are read at once. Errors that can pass say "try again later".

PDFs are read by PDFium as WebAssembly (go-pdfium on wazero), without cgo. It gets no files
and no network, and a fresh instance for each document. Compiling it takes some 10 seconds and
300 MB, once for each version and kind of processor; the result is cached beside the database.

## Lifecycle
pending --approve--> approved_queued (run_at = now+SEND_DELAY) --timer--> sent/done | failed
pending --reject--> rejected ; pending --TTL--> expired ; queued --cancel--> cancelled (draft untouched)
Cancellation stays available while the scheduler prepares the Bridge connection. A
transaction checks cancellation and records the start of execution immediately
before the first SMTP or IMAP write. Later cancellation attempts return a conflict.
On startup, overdue queued actions that have not started execution are marked
stalled. Telegram sends a link to /approve/{id} for reconfirmation. The action
expires after APPROVAL_TTL from the stall. Re-approval queues it with a fresh
SEND_DELAY. Interrupted execution is marked failed and never replayed.
If writing the outcome to SQLite fails, later ticks retry only the database transition for
the same claim. The scheduler retains the outcome in memory until it is recorded or the
claim changes. A restart follows the recovery rules above.
Sending: SMTP via Bridge with the snapshot bytes exactly. After SMTP accepts, expunge the
draft (send_draft only). Do NOT append to Sent (Proton files it); make this behavior a flag
SAVE_SENT_COPY default false.
Telegram messages: approval request, queued ("sending at HH:MM", cancel link), sent, failed,
stalled. Never include message bodies in Telegram; subject + recipients only.
Pending, queued and stalled reminders expire with their action state. Starting execution
also retires the queued reminder. A delivery retry must still match the current state and
approval deadline.
No rate limits. Any recipient allowed (approval is the check).

## Audit
Every tool call and state transition logged as structured JSON on stdout (action, ids,
folder, uids, recipients, status). Never log bodies, attachments, picture addresses or secrets. Also stored in SQLite audit table.

## Concurrency
Single replica (Recreate). One scheduler goroutine; DB is the source of truth; execution
transitions use a conditional UPDATE so an action can run at most once.

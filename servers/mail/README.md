# eriphe-mail

MCP server for the user's mail: one tool set for every provider and every account, over IMAP
(`go-imap` v2) and SMTP. Only the way to log in changes per provider: an app password, or an OAuth
access token lent by eriphe-core and used with XOAUTH2 (the server never runs an OAuth flow).

## Tools

Every tool has a title (`titles` in `tools.go`, « Move to the trash »): eriphe-core says with it
what a call does when it has no words of its own for it. The tools that change or send also say
one call of theirs in French and English, for eriphe-core's cards (`says.go`, the tool's
`_meta: {"eriphe/says": …}`, core/README.md « A tool that says its own call »): `move`
« Déplacer « Facture » vers les archives », `trash` « Mettre 2 mails à la corbeille » (« dans les
indésirables » with `junk`), `mark` « Marquer « Facture » comme lu », `send_message` « Envoyer un
message à Sam : « Devis » », `create_draft` « Écrire un brouillon … », the mails by their subject
as eriphe-core read them, never their ids; `move`, `trash` and `mark` count mails
(`items`, « 2 mails ») and say what they did (`done`, « 2 déplacés »). `read_message` declares that it
reads one mail by its `id`, and the fields of what it reads (`_meta: {"eriphe/open": …}`: id,
subject, from, date, body): eriphe-core reads with it a mail a node's page references
(`[m1]: mail:<id>`), for a card's words and to open it in place.

| Tool | What | Hints |
|---|---|---|
| `list_accounts` | configured accounts | read-only |
| `test_account` | setup only (`_meta: {"eriphe/setup": true}`, never given to a task or the brain): sign one account in over IMAP as the server will, and say whether it works, or why not, never the secret | read-only |
| `list_folders` | folders with their role (inbox, drafts, sent, trash, archive, junk, all) and counts | read-only |
| `search_messages` | search one or all accounts (text, from, to, subject, since, before, unread, flagged, folder, limit), newest first, with snippets; from the cache when it can; a list cut at the limit says so (`more`); `matched` says how many matched, when known | read-only |
| `read_message` | headers, text body (HTML converted), attachments listed, not downloaded; body fenced as untrusted; from the cache when it can | read-only |
| `preview_message` | what `send_message` would send with the same arguments: every recipient, those the user never wrote to (`new`), the subject, a draft's text | read-only |
| `create_draft` | plain text draft appended to Drafts; `reply_to` sets In-Reply-To/References, recipients and subject | not destructive |
| `send_message` | send a draft (`draft_id`) or a new message; a separate tool so the policy can leave it to the user | destructive, open world |
| `mark` | read/unread, flagged/unflagged | idempotent |
| `move` | archive, inbox or any folder but the trash and the junk folder, known by their role or name, subfolders included | not destructive |
| `trash` | to the trash, or with `junk` to the junk folder, where the server may delete it | destructive |

Message ids are opaque (account, folder, UIDVALIDITY, UID). A folder can be named by its role, so
"archive" is `[Gmail]/All Mail` on Gmail and `Archive` elsewhere.

Every tool takes an optional `account` (its `name`). The reads without one cover every account;
`create_draft` and `send_message` need one when there are several. `read_message`, `mark`, `move`
and `trash` work from the ids, and refuse an id of another account than the one named, so a caller
that names the account it means cannot act on another by mistake. An account with `read_only`
can be searched and read, never written from: no draft, no send, no mark, no move, no trash
(`list_accounts` shows it, with `can_send` false).

A message found in several accounts or folders (sent from one account to another, forwarded, sent
to both) is shown once by `search_messages`: the newest copy, the others in its `copies` (id,
account, folder, unread), matched by Message-ID; a message without one is never matched. `mark`,
`move` and `trash` act on the id given only.

Dates are shown in the zone of the process (`TZ`, which eriphe-core sets to the user's zone, e.g.
`Europe/Paris`) with their offset, e.g. `2026-10-19T10:00:00+02:00`; search and read results also
name that zone in `timezone`. Without `TZ` they are in UTC.

**Who the user already wrote to** (`known.go`): the recipients of the Sent folder of each account
(the newest 20000 messages), read once when the cache starts then kept up with what is sent, in
memory only. `search_messages`, `read_message` and the arrivals of `mail://events` carry
`known_sender`: true when the user wrote to that address from any account, false when not, absent
when it is not known (cache off, or Sent not read yet). `send_message` declares that
`preview_message` says what it does (`_meta: {"eriphe/reads": …}`): eriphe-core's card shows the
recipients, « Tu ne leur as jamais écrit » and a draft's text before the user's yes. It serves to
sort mail and to notice a wrong address, never to allow anything: anyone can write any From.

## Cache

Reads are answered from memory when they can be, so `search_messages` and `read_message` take
milliseconds instead of a 1-2 s IMAP session. Nothing is written to disk: the cache starts empty
at each start, and the container stays read-only.

- **What**: for each account, the headers (from, to, cc, reply-to, subject, date, flags,
  Message-ID, In-Reply-To, attachments, snippet) of the messages received in INBOX and Sent over
  the last 30 days, up to 2000 per folder (the newest); and the decoded text of bodies, fetched
  on first read (and ahead for the 20 newest INBOX messages), kept up to 50 MB for all accounts
  together, least recently read first out.
- **Fresh**: one connection per account stays open. With IDLE (Gmail, iCloud, most servers) a
  new message, a flag change or an expunge in INBOX is seen within a second; every cached
  folder is also checked every 2 minutes (only what changed is fetched: UIDs, then flags,
  `CHANGEDSINCE` with CONDSTORE; nothing at all when `HIGHESTMODSEQ` did not move). Writes
  (`mark`, `move`, `trash`, drafts, `send_message`) still go to the server, update the cache at once and
  trigger a sync. A dropped connection is retried with backoff (5 s doubling to 5 min).
- **Fallback**: the server answers what the cache cannot answer for sure: a `text` search
  (bodies), another folder, a `since` older than the window or fewer matches than the limit in
  the window when the folder has older mail, a cache not warm yet (right after start) or not
  synced for two poll periods (connection down).
- **Events**: each sync that finds something reports a change per folder (new, gone, flags):
  `Mailer.OnChange`, the hook for change notifications, and one log line with counts and
  duration (no subjects, addresses or bodies are ever logged).
- **Mail events for eriphe-core**: the MCP resource `mail://events` holds the recent movements
  of each account's INBOX after the cache's first sync, its last 200 events, oldest first:
  `{"events": [{"id", "kind", "message", "account", "from", "subject", "date", "snippet", "known_sender"}]}`.
  `kind` is `added` (a message landed, received less than 24 hours ago; `id` is
  `added:<message>`) or `gone` (a message deleted or moved out of INBOX, from any mail app or
  this server; `id` is `gone:<message>`, its header as the cache held it, no snippet).
  `message` is the message's id as the tools give it. A flag change (read, starred) is no event,
  nor a message still in INBOX that only fell out of the window or the cap (the cache asks the
  server which of the messages it drops are still there); nothing is said at a folder's first
  sync nor when its UIDVALIDITY changed. A monitor of eriphe-core reads it (core/README.md,
  Monitors: `cond: new`, `path: events`, `id: id`) and writes one `monitor.new` per event; a
  skill tells arrivals from departures by `kind`. Without the cache nothing is listed.
- **Nothing lost across a restart**: that log lives as long as the server, so an arrival while
  it was stopped, moved to another machine or disconnected is not in it. Every read of
  `mail://events` also returns `"position"`, an opaque string: where the reader stands in each
  account's INBOX (its UIDVALIDITY and the last UID told). Reading
  `mail://events?after=<position>` (the resource template `mail://events{?after}`) returns every
  INBOX arrival numbered after it, from the cache, its first sync included, oldest first and at
  most 200 (the next read goes on from there), then the `gone` events of the log, and the next
  `position`. A reader keeps the last position and passes it back: an outage of any length is
  caught up. An account whose INBOX was renumbered (another UIDVALIDITY) gives its last 7 days
  once; one the position does not hold (added since), or only by a time (its cache was not warm
  when the position was given), gives what arrived after that time; an account whose cache is not
  warm or not followed keeps its place. Arrivals received more than 24 hours before the account was last caught up are old
  messages moved back to INBOX, not news. Departures cannot be found again from the numbers:
  they are only those seen live (the reader tells those it already had by their ids). Without
  `after`, the read is the log as above, and its position is where a first reader starts.
- **Changes**: the MCP resource `mail://changes` says when each cached folder of each account
  last changed, with counts and no message, `{"folders": [{"account", "folder", "changed",
  "new", "gone", "flags"}]}`, wherever the change was made (another mail app, the webmail, this
  server).
- **Subscriptions**: the server offers resource subscriptions: a subscriber hears
  `notifications/resources/updated` for `mail://changes` at each change and for `mail://events`
  when an event was added. Without the cache nothing is told.
- Gmail labels and categories are not cached: `go-imap` v2 does not fetch `X-GM-LABELS`.

| Env | Default | |
|---|---|---|
| `MAIL_CACHE` | on | `off` serves everything live |
| `MAIL_CACHE_DAYS` | 30 | window, by date received |
| `MAIL_CACHE_MAX_MESSAGES` | 2000 | per folder |
| `MAIL_CACHE_FOLDERS` | `inbox,sent` | names or roles; IDLE watches INBOX |
| `MAIL_CACHE_BODY_MB` | 50 | bodies kept, all accounts |
| `MAIL_CACHE_PREFETCH` | 20 | newest INBOX bodies fetched ahead; 0 for none |
| `MAIL_CACHE_POLL` | `2m` | check of every cached folder (at least `10s`) |
| `MAIL_CACHE_IDLE` | on | `off` polls only |

Memory: about 1-2 KB per cached header, so some 5 MB for an account with two full folders, plus
the bodies (50 MB at most).

## Configuration

JSON in `TOOL_CONFIG`, or a file in `TOOL_CONFIG_FILE` (or `-config`). With a known provider (given
or guessed from the address), an account needs only `address` and `auth`:

```json
{
  "accounts": [
    {"name": "perso", "address": "someone@gmail.com", "display_name": "Some One",
     "auth": {"password_env": "GMAIL_APP_PASSWORD"}},
    {"name": "work", "address": "me@corp.example", "provider": "office365",
     "auth": {"token_file": "/data/ms-token"}},
    {"name": "own", "address": "me@self.example",
     "imap": {"host": "mail.self.example", "port": 993},
     "smtp": {"host": "mail.self.example", "port": 587},
     "auth": {"password_file": "/run/secrets/own"}, "folders": {"archive": "Old"}}
  ]
}
```

- Presets: `gmail`, `icloud`, `outlook` (Outlook.com, Hotmail), `office365`, `orange`, `ovh`,
  `fastmail`. Guessed from gmail.com, icloud.com/me.com/mac.com, outlook.*/hotmail.*/live.*,
  orange.fr/wanadoo.fr, fastmail.com.
- `auth`: exactly one of `password_env`, `password_file`, `token_env`, `token_file`. The
  secret is read again at each connection, so a token file refreshed by eriphe-core is picked up.
  A token file may hold the bare token or an OAuth JSON response with `access_token`. It may also
  hold a refresh grant, `{"client_id", "client_secret", "refresh_token", "token_url"}`, as
  eriphe-core lends it for an account connected with a provider's sign-in (`token_url` is where to
  refresh it, required; Gmail with XOAUTH2, scope `https://mail.google.com/`): the access token is
  then refreshed here, in memory (`refresh.go`), never written nor logged; a refresh token Google
  refuses gives an error that says to reconnect the account in Eriphe.
- `read_only`: the account is only read (eriphe-core sets it for an account it gives read-only
  access).
- `security`: `tls` (implicit, default on 993/465) or `starttls` (default otherwise). There is no
  plaintext mode; certificates are verified (`ca_file` adds roots for a self-hosted server).
- `username` defaults to the address; `save_sent` (copy sent mail to Sent) defaults to false for
  Gmail, Outlook, Office 365 and Fastmail, which file SMTP submissions themselves.
- Limits: `max_results` (200), `max_body_chars` (20000), `timeout_seconds` (60); 100 recipients,
  500 ids per call, 4 MB read per body part, 25 MB per draft sent.

## Running

```sh
docker run -i --rm --read-only --cap-drop ALL -e TOOL_CONFIG -e GMAIL_APP_PASSWORD \
  ghcr.io/alexis-marcel/eriphe-mail                  # stdio
docker run --rm --read-only --cap-drop ALL -p 8080:8080 -e TOOL_CONFIG -e GMAIL_APP_PASSWORD \
  -e MCP_TOKEN_FILE=/run/secrets/token ghcr.io/alexis-marcel/eriphe-mail -transport http
```

`-transport stdio|http` (`MCP_TRANSPORT`), `-addr` (`MCP_ADDR`, default `:8080`), bearer token
optional on HTTP (`MCP_TOKEN` or `MCP_TOKEN_FILE`); `GET /health`. The server answers at once at
start; the cache fills in the background. Logs go to stderr: tool name, duration and error, and
one line per cache sync with counts; never arguments, subjects, addresses, bodies or secrets.

```sh
go build ./... && go vet ./... && go test -race ./...   # tests run in-process IMAP and SMTP servers
```

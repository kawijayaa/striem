# Striem

Striem is a desktop app that opens log files and lets you query them in KQL,
offline. It reads JSON, CSV, Windows EVTX, Zeek, IIS and plain text logs,
plain or gzipped.

**[Download for Linux](https://github.com/kawijayaa/striem/releases/download/v2.2.0/Striem-2.2.0-x86_64.AppImage)** ·
**[Download for Windows (preview)](https://github.com/kawijayaa/striem/releases/download/v2.2.0/Striem-2.2.0-x64-setup.exe)** ·
[All releases](https://github.com/kawijayaa/striem/releases)

![Striem: a query over its results, with the tables on the left and the open row's details on the right](screenshot.png)

There is also [a server for CTFs](#server-for-ctfs): players hunt through your
logs in the browser, answer your questions and get a flag.

## Install

**Linux.** The AppImage is for 64-bit systems with GTK 4.10 and WebKitGTK 6.0,
as in Ubuntu 24.04, Debian 13 and Fedora 40 or later. It says what to install
if either is missing.

```bash
chmod +x Striem-2.2.0-x86_64.AppImage
./Striem-2.2.0-x86_64.AppImage
```

`--install` copies it to `~/.local/bin` and adds it to the menu with its icon
and file types; `--remove` undoes that.

**Windows.** The installer is for 64-bit Windows and needs no administrator. It
is not signed, so Windows warns before running it. This build is a preview: its
window has not been tried on a real PC. It needs the WebView2 Runtime, which
Windows 11 and updated Windows 10 have.

There is no macOS build. Removing Striem leaves its workspaces and imported
copies.

## Open files

Drop log files on the window, choose **Open files…**, name them on the command
line, or use "Open with" in your file manager. Striem suggests the format, the
table's name and the time field, and shows the first records, so you can
correct it before it imports them. Each file becomes a table, and `Events` has
all of them.

Files opened together are a workspace, kept with its queries for the next
start. **Files** adds and removes files. Your log files are only read, never
changed. The imported copies take disk space, which **Free up space** in a
workspace's `⋯` menu gives back; the files are imported again when needed.

## Use

Everything has a visible control; the keys are shortcuts.

- **Run** (Ctrl+Enter or Shift+Enter) runs the query under the cursor: blank
  lines separate queries in one editor. A selection runs on its own. While a
  query runs, the button stops it.
- **Time range**, or dragging across the histogram, limits every table.
- **Save** keeps the query under a name, listed under **Queries** on the left
  with the recent ones. The app keeps it with the workspace; on a server it
  stays in your browser. Saving under a name in use offers to replace that
  query; `⋯` beside it renames or deletes it.
  Clicking one, or a table, goes to that query if the editor has it, takes
  the place of an opened query you have not edited, or is added below.
- **Export**, in the app, saves the whole result as CSV or JSON, including the
  rows past those on screen.
- **The search field** (Ctrl+K) finds tables, fields, queries and actions.
- **Settings** has the theme, vim keys and the version. Ctrl+B hides the
  schema.
- In the results, click a header to sort and a row to open its details.
  Arrows or `hjkl` move, Enter opens the row, `c` copies a cell and `s` sorts
  by the column.
- In the details, `=` keeps rows with the value, `-` drops them, `c` copies
  it, `p` adds it as a column and `v` counts the field's top values.
- `/` or Alt+1 focuses the editor, Alt+2 the results, Alt+3 the details.

The editor completes tables, columns, functions and operators, and underlines
errors as you type. [DESIGN.md](DESIGN.md) describes the interface.

Queries stop after 5 seconds and show the first 1,000 rows or 4 MiB. An export
has every row and may take ten minutes.

Not supported: `hll` and `tdigest` sketches, `reduce`,
`sliding_window_counts`, `declare query_parameters`, `declare pattern`, and
management commands other than `.show tables`.

## Server for CTFs

The server gives each team the same workspace in the browser, with your logs,
your questions and a flag at the end. Without questions it is a plain workspace
for a team. It is one static Go binary of about 10 MB, with the interface
embedded. On a server there are also:

- **Copy link** copies a link to the query and its time range for a teammate.
  Opening it adds the query to their editor without running it.
- **Tasks** (`t`) opens the questions; the flag appears there once all are
  solved.

### Docker

```bash
docker run --name striem --restart unless-stopped -p 8080:8080 \
  -v striem-data:/data -v "/path/to/config:/config:ro" \
  -e STRIEM_CONFIG=/config/challenge.yaml \
  -e STRIEM_ACCESS_KEY="$KEY" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --memory 3g --cpus 4 --pids-limit 256 ghcr.io/kawijayaa/striem:2.2.0
```

Pin the version you tested the event with. `latest` is the newest release and
`main` the newest build. [CHANGELOG.md](CHANGELOG.md) says what to do when
upgrading.

The image is `FROM scratch`: the binary, Go's time zone database and an empty
`/data` owned by an unprivileged user. It has no shell or `wget`, so its
built-in health check runs the binary itself: `striem healthcheck` succeeds
once `/api/ready` does, after the datasets are loaded. Build locally with
`docker build -t striem .`.

**A deployment per team.** [compose.example.yaml](compose.example.yaml) runs
one team's instance; start it once per team with its own project name, port
and key. Each has its own volume, and so its own progress and flag. The
instances can share one read-only config directory. Plan for each team:

| Resource | Suggested | Least |
|---|---|---|
| Memory | 3 GB | 1 GB: two queries at once, each with 170 to 340 MB |
| CPU | 4 | 1 |
| Disk | about the size of the uncompressed datasets | |

An idle instance takes under 100 MB, and the rest is only used while queries
run, so a host can carry more teams than the limits add up to. The first
start imports the datasets, which takes roughly a minute for 2 GB; start the
instances ahead of the event, a few at a time.

**HTTPS.** Put a reverse proxy in front, such as Caddy, which obtains the
certificates itself and sets `X-Forwarded-For` and `X-Forwarded-Proto`:

```
red.ctf.example {
    reverse_proxy 127.0.0.1:8101
}
```

**Monitoring.** `/metrics` has Prometheus metrics: queries by outcome and
duration, queries waiting, worker restarts, records left out of the import,
wrong access keys and questions solved. It needs the access key, as a bearer
token. Watch `/api/ready`, growth of
`striem_queries_total{outcome="failed"}`, and `striem_queries_waiting`
staying above zero. Every query is logged with its client, outcome, duration
and size, without its text.

**State.** `/data/segments` holds the imported columns and can always be
rebuilt from the manifest; damaged segments are detected and rebuilt at the
next start. `/data/progress.json` holds the team's progress;
it is replaced atomically on every change, so copying it is a safe backup.
Delete it, with the container stopped, to reset progress. One server uses a
data directory at a time.

### Manifest

```yaml
challengeName: Northstar Investigation
flag: striem{northstar_investigation_complete}
submissionCooldown: 3s

questions:
  - id: failed-signin-source
    revision: 1
    title: Trace the failed sign-ins
    prompt: Which source IP generated the most failed sign-ins?
    acceptedAnswers: [198.51.100.77]

datasets:
  - name: Northstar Microsoft 365 audit logs
    table: UAL
    path: events.csv
    source: microsoft365
    timestampPath: CreationDate
    timestampFormat: 2/01/2006 3:04:05 PM
  - name: Sysmon workstation 01
    table: Sysmon
    path: workstation-01.evtx
    source: workstation-01
    timestampPath: Event.System.TimeCreated.SystemTime
```

- Paths are relative to the manifest and may not leave its directory.
  `*`, `?` and `[...]` in a path name several files, as in
  `cloudtrail/*.json.gz`, which are read in the order of their names;
  `STRIEM_MAX_INPUT_BYTES` applies to each. See [Formats](#formats).
- Several datasets may share a `table`; `Events` is reserved for the union of
  all of them. Every table has `TimeGenerated`, `Source` and `RawData`, plus
  a column per top-level field. JSON held in strings, such as CSV cells or
  `AuditData`, is parsed, so `AuditData.ClientIP` works directly. Other
  CSV cells stay strings, since CSV has no types: convert numbers in the
  query, as in `sort by tolong(Bytes) desc`.
- `timestampPath` and `sourcePath` are dotted paths; write a dot inside a
  key as `\.`, as in `host\.name`. A record without a valid
  timestamp fails the import unless the dataset sets
  `invalidTimestamps: skip`.
- A malformed record, or a damaged part of an EVTX file, also fails the
  import, and the error says where it is. `invalidRecords: skip` imports the
  rest; the log and `/metrics` count what was left out.
- `timestampFormat` is `auto` (the default), `rfc3339`, `unix`, `unix_ms` or
  a Go layout. `auto` reads common datetime text and Unix time, as a number
  or as text, in seconds, milliseconds, microseconds or nanoseconds, told
  apart by magnitude.
- Imports are cached by content hash; unchanged files are not read again
  beyond hashing, and segments no dataset uses are removed. Records are at
  most 4 MiB.
- Questions are optional; omit both `questions` and `flag` for a plain
  workspace. Answers match case-insensitively after NFKC normalization, with
  `acceptedAnswers` as aliases. After ten wrong answers to a question each
  further one doubles its cooldown, up to `maxSubmissionCooldown` (default
  2m). Bump a question's `revision` to reset it. The flag is shown only when
  every question is solved. Keep the manifest away from players.
- `fullTextIndex` and `indexedPaths` from v1 manifests are accepted and
  ignored: every segment has a term index.

### Formats

`format` is `auto` unless set: the file's extension decides, and for others,
such as `.log`, its first bytes. UTF-16 files that start with a byte order
mark, as Windows PowerShell writes them, are converted.

| `format` | Reads |
|---|---|
| `json` | Objects one per line or one after another, or an array of them. `recordsPath: Records` reads the array at that path instead, as in CloudTrail's files; the rest of the object is left out. |
| `csv`, `tsv` | A header, then records. `delimiter: ';'` sets another separator for `csv`. |
| `evtx` | Windows event logs. |
| `text` | One record per line, whole in the `Message` column. Blank lines are left out. |
| `zeek` | Zeek's tab-separated logs, with their types. Use `timestampPath: ts`. |
| `w3c` | IIS, CloudFront and other logs with a `#Fields:` line. Values are strings. `date` and `time` together become `timestamp`, for `timestampPath: timestamp`. |

For `text`, the named groups of `pattern`, a
[Go regular expression](https://pkg.go.dev/regexp/syntax), become columns too.
A line it does not match is a malformed record, so
`invalidRecords: skip` leaves it out. Without a pattern the lines have no
timestamp; KQL's `parse` and `parse-kv` can still split them.

```yaml
  - name: Web server sign-ins
    table: Auth
    path: auth.log
    pattern: '^(?P<time>\w{3} [ \d]\d [\d:]{8}) (?P<host>\S+) (?P<process>[^\[:]+)(?:\[(?P<pid>\d+)\])?: (?P<text>.*)$'
    timestampPath: time
    timestampFormat: Jan _2 15:04:05
    timestampYear: 2024
    timezone: Australia/Sydney
  - name: Web server requests
    table: Access
    path: access.log*
    pattern: '^(?P<client>\S+) \S+ (?P<user>\S+) \[(?P<time>[^\]]+)\] "(?P<request>(?:[^"\\]|\\.)*)" (?P<status>\d+) (?P<bytes>\S+)(?: "(?P<referrer>(?:[^"\\]|\\.)*)" "(?P<agent>(?:[^"\\]|\\.)*)")?'
    timestampPath: time
    timestampFormat: 02/Jan/2006:15:04:05 -0700
```

`timezone` applies to timestamps that name no zone, which are otherwise
UTC. `timestampYear` is the year of each file's first record, for formats
without one; later records follow it past New Year. Give rotated files that
start in different years a dataset each, with the same `table`. Both need a
`timestampFormat` layout.

### Configure

| Variable | Default | Purpose |
|---|---|---|
| `STRIEM_CONFIG` | required | Deployment manifest (YAML) |
| `STRIEM_ADDR` | `:8080` | Listen address |
| `STRIEM_DATA_DIR` | `./data` | Segments and progress |
| `STRIEM_MAX_INPUT_BYTES` | `4294967296` | Largest input file after decompression |
| `GOMEMLIMIT` | `2GiB`, or ⅔ of the container's memory if less | Memory all queries share |
| `STRIEM_QUERY_WORKERS` | 2 to 4 | Queries that run at once |
| `STRIEM_ACCESS_KEY` | unset | Key every visitor must present |
| `STRIEM_CLIENT_IP_HEADER` | unset | Header a trusted proxy writes the client address to |
| `STRIEM_RESULT_BUDGET_MB` | `50` | Result MiB each client receives per ten minutes; `0` turns it off |
| `STRIEM_SECURE_COOKIES` | `false` | Trust `X-Forwarded-Proto: https` for the access cookie |
| `STRIEM_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `STRIEM_LOG_FORMAT` | `text` | `text` or `json` |

**Access.** Striem has no accounts. For team CTFs give each team its own
deployment with its own `STRIEM_ACCESS_KEY` (`openssl rand -hex 24`; at least
16 characters are required) and share `https://host/#key=<key>`. The part
after `#` never leaves the browser, so proxies do not log the key, as they
would with `/?key=<key>`, which also works. Opening the link, or typing the
key into the sign-in page, sets an HttpOnly session cookie; scripts can send
`Authorization: Bearer <key>`. Without the key every route except
`/api/health` and `/api/ready` returns 401. To end every session, change the
key and restart. Serve over HTTPS.

**AI agents.** Requests whose user agent names a known AI crawler or
assistant fetcher (GPTBot, ChatGPT-User, ClaudeBot, Claude-User,
PerplexityBot, CCBot and others) get 403 before the access check, and
`/robots.txt` disallows everything. A user agent is easy to change, and
agents driving a real browser look like a person, so this keeps out
well-behaved agents and casual use rather than a determined player.

**Limits.** Queries stop after 5 seconds, at 32 KiB of text and at a memory
budget; results show the first 1,000 rows or 4 MiB and say when they are
cut. Each client receives at most `STRIEM_RESULT_BUDGET_MB` (50) MiB of
results per ten minutes, refilling steadily, so the query API cannot copy a
dataset out in bulk; a client that uses it up is logged as a warning. Each
client runs two queries at a time, with a few more waiting; free
slots go to the client running fewest. Behind a reverse proxy set
`STRIEM_CLIENT_IP_HEADER` (such as `CF-Connecting-IP` or `X-Forwarded-For`,
whose last entry is used), and only when clients cannot reach Striem directly.

**Workers.** Queries run in worker processes that Striem starts itself. One
that runs out of memory or does not stop in time ends with its worker, which
is replaced within milliseconds; the server, the team's progress and the
other queries are unaffected. A query may take half of the shared memory
while the other workers are idle, and less while they are busy.

### API

| Route | Purpose |
|---|---|
| `GET /api/health` | Liveness |
| `GET /api/ready` | 200 once the deployment is loaded, 503 before |
| `GET /metrics` | Prometheus metrics |
| `GET /api/schema` | Tables, columns, functions, operators and the version |
| `POST /api/query` | `{"query": "...", "timeRange": {"start", "end"}}` |
| `POST /api/query/validate` | Checks a query without data |
| `GET /api/questions` | Tasks and progress |
| `POST /api/questions/{id}/answer` | `{"answer": "..."}` |

POST requests need `Content-Type: application/json` and
`X-Striem-Request: 1`. Results come as `columns` and `rows` (arrays);
integers beyond 2^53 are sent as strings.

## Develop

Development needs Go 1.27 or later and Node.js 22. This runs the server:

```bash
cd web && npm ci && npm run build && cd ..
STRIEM_CONFIG=/path/to/challenge.yaml go run ./cmd/striem
```

Open <http://localhost:8080>. The Go binary embeds `web/dist`, so build the
interface before compiling. For interface work, keep the server on port 18081
(`STRIEM_ADDR=127.0.0.1:18081`) and run `npx vite` in `web/`, which proxies
`/api` to it.

Build the desktop packages into `dist/` with:

```bash
docker build -f desktop/Dockerfile --build-arg VERSION=2.2.0 -o dist .
```

Test with:

```bash
go test ./...
(cd desktop && go test -tags production .)
docker build -t striem . && tools/smoke.sh striem
cd web && npm run build && npm run budget && npx playwright test
python3 -I tools/diff/diff.py tools/diff/hunts.kql tools/diff/golden-v1.json http://127.0.0.1:8080
```

The last line compares 199 hunts against v1's recorded output over the local
`testdata` deployment. `go test -fuzz FuzzRun ./internal/engine` fuzzes the
evaluator; run fuzzers under a memory cap.

## Licence

[MIT](LICENSE). The fonts are under the SIL Open Font License, in
`web/licenses/`, and the examples in `tools/docs-conformance/` come from
Microsoft's documentation. The desktop packages carry the licences of
everything they contain.

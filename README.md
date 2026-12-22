# Striem

Striem is a KQL workspace over prepared security telemetry:
JSON, NDJSON, CSV and Windows EVTX, plain or gzipped. It runs as an ordinary
hunting workspace, or adds investigation tasks and a flag for team CTFs.

It is one static Go binary (about 10 MB, no cgo) that evaluates KQL directly
over memory-mapped column segments, with the interface embedded.

![Striem: the query editor over its results, with the schema on the left and the open row's details on the right](screenshot.png)

## Run

Development needs Go 1.27 or later and Node.js 22.

```bash
cd web && npm ci && npm run build && cd ..
STRIEM_CONFIG=/path/to/challenge.yaml go run ./cmd/striem
```

Open <http://localhost:8080>. The Go binary embeds `web/dist`, so build the
interface before compiling. For interface work, keep the server on port 18081
(`STRIEM_ADDR=127.0.0.1:18081`) and run `npx vite` in `web/`, which proxies
`/api` to it.

## Use

Everything has a visible control; the keys are shortcuts.

- **Run** (Ctrl+Enter or Shift+Enter) runs the query under the cursor: blank
  lines separate queries in one editor. A selection runs on its own. While a
  query runs, the button stops it.
- **Time range**, or dragging across the histogram, limits every table.
- **Save** keeps the query as a hunt in this browser, listed under
  **Queries** on the left with the recent ones.
- **Copy link** copies a link to the query and its time range for a teammate.
  Opening it adds the query to their editor without running it.
- **The search field** (Ctrl+K) finds tables, fields, hunts, tasks and
  actions.
- **Tasks** (`t`) opens the questions; the flag appears there once all are
  solved.
- **Settings** has the theme, vim keys and the version. Ctrl+B hides the
  schema.
- In the results, click a header to sort and a row to open its details.
  Arrows or `hjkl` move, Enter opens the row, `c` copies a cell and `s` sorts
  by the column.
- In the details, `=` keeps rows with the value, `-` drops them, `c` copies
  it, `p` adds it as a column and `v` counts the field's top values.
- `/` or Alt+1 focuses the editor, Alt+2 the results, Alt+3 the details.

The editor completes tables, columns, functions and operators, and underlines
errors as you type. See [DESIGN.md](DESIGN.md) and [PRODUCT.md](PRODUCT.md).

## Configure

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

## Manifest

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
  `format` is `auto` (by extension), `json`, `csv` or `evtx`.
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

## Docker

```bash
docker run --name striem --restart unless-stopped -p 8080:8080 \
  -v striem-data:/data -v "/path/to/config:/config:ro" \
  -e STRIEM_CONFIG=/config/challenge.yaml \
  -e STRIEM_ACCESS_KEY="$KEY" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --memory 3g --cpus 4 --pids-limit 256 ghcr.io/kawijayaa/striem:2.0.0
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

## API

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

## Test

```bash
go test ./...
docker build -t striem . && tools/smoke.sh striem
cd web && npm run build && npm run budget && npx playwright test
python3 -I tools/diff/diff.py tools/diff/hunts.kql tools/diff/golden-v1.json http://127.0.0.1:8080
```

The last line compares 199 hunts against v1's recorded output over the local
`testdata` deployment. `go test -fuzz FuzzRun ./internal/engine` fuzzes the
evaluator; run fuzzers under a memory cap.

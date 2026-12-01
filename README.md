# Striem

Striem is a log investigation and lightweight SIEM application for prepared JSON, CSV, or Windows EVTX telemetry. It can run as a normal KQL hunting workspace or add optional investigation questions and a completion flag for team CTF challenges.

The interface includes live preflight query diagnostics, table and field completion, sortable and resizable results, an event timeline, mobile result cards, saved hunts, and recent hunt history. When questions are configured, it also provides shared task progress and keeps correctly submitted answers visible after each task is solved.

![Striem investigation workspace showing an active task, KQL query, fields, and populated results](screenshot.png)

## Run

Local development requires Node.js 22, a supported Go release (1.27 or later; Go fixes security issues only in its two newest releases), a C toolchain for SQLite, and the independent [KSQL repository](https://github.com/kawijayaa/ksql) checked out at `../ksql`. Striem uses that sibling Go module directly; compiler source is not bundled here.

```bash
npm ci
npm run build
STRIEM_CONFIG=/path/to/challenge.yaml go run -tags sqlite_fts5 ./cmd/striem
```

Open <http://localhost:8080>. Data is stored in `./data/striem.db` by default.

For frontend development with hot reload, keep the Go service running on port 8080 and start Vite in another terminal:

```bash
npm run dev
```

Open the Vite URL shown in the terminal. Requests under `/api` are proxied to the Go service.

## Frontend

The browser application uses strict TypeScript, Vite, Tailwind CSS 4, and CodeMirror 6. The entry point is `web/src/app.ts`. Shared API contracts are defined in `web/src/types.ts`, while editor, result, timeline, storage, and UI behavior are separated into modules under `web/src/features`, `web/src/kql`, and `web/src/ui`.

Static layout additions use Tailwind utilities directly in `web/index.html` and TypeScript-generated elements. `web/src/style.css` contains the established component styles plus specialized rules for CodeMirror, result tables, JSON highlighting, timelines, and responsive behavior.

Frontend commands:

```bash
npm run check  # Strict TypeScript check
npm run build  # Type-check and create web/dist
npm run dev    # Vite development server
```

The Go binary embeds `web/dist`, so run `npm run build` before compiling or running the Go service from a clean checkout.

## Architecture

```text
cmd/striem/          Process startup and HTTP lifecycle
internal/api/        JSON API, query validation, and static serving
internal/database/   SQLite schema, progress, and KQL SQL functions
internal/deployment/ YAML loading and deployment reconciliation
internal/ingest/     Streaming JSON, NDJSON, CSV, and gzip ingestion
internal/kql/        Independent KSQL compiler adapters and SQLite mappings
web/src/             TypeScript application and Tailwind/CSS interface
```

Read-only management commands use the logical database namespace `striem`: `.show tables`, `.show tables (Telemetry)`, and `.show table Telemetry cslschema` or `schema as json`. Their results support ordinary query pipelines, such as `.show tables | project TableName`. See [KQL implementation status](docs/KQL_IMPLEMENTATION.md) for remaining management and service work. See [production readiness](docs/PRODUCTION_READINESS.md) for the verified security and deployment checklist.

The local query API parses and compiles queries into parameterized SQLite SQL. `POST /api/query/validate` stops after compilation, while `POST /api/query` executes the same compiled representation with a five-second deadline. Results stop at 1,000 rows (or 32 MB); a truncated response carries `truncated` (`"rows"` or `"size"`) and `rowLimit`, and the interface says the rows shown are not the whole result. `take`, `top` and `sample` accept larger counts, which matter before `summarize`.

Each client may run two queries at a time. Up to eight more wait as long as five seconds for a slot; beyond that, queries get HTTP 429. All clients share the query connections: when every connection is busy, a freed one goes to the waiting client running the fewest queries, then to the client served least recently, so a few busy clients cannot keep the others waiting. Clients are identified by their connection address, with IPv6 addresses grouped by /64. Behind a reverse proxy every request comes from the proxy, so set `STRIEM_CLIENT_IP_HEADER` to the header the proxy writes the client address into, such as `CF-Connecting-IP` for Cloudflare Tunnel, `X-Real-IP`, or `X-Forwarded-For` (Striem uses its last entry). Set it only when Striem is reachable solely through that proxy: clients that reach Striem directly can forge the header.

Striem has no user accounts. Anyone who can reach a deployment can query it, submit answers and, once every question is solved, read the flag. For team CTFs, give each team its own deployment and set `STRIEM_ACCESS_KEY` to a random key of at least 16 letters, digits, `-`, `_`, `.` or `~` (for example `openssl rand -hex 24`). Give the team the link `https://host/?key=<key>`: opening it stores a session token derived from the key in an HttpOnly cookie and removes the key from the address bar. Over HTTPS the cookie is `Secure` with the `__Host-` prefix. Behind a TLS-terminating proxy, Striem trusts the proxy's `X-Forwarded-Proto` when `STRIEM_CLIENT_IP_HEADER` is set; set `STRIEM_SECURE_COOKIES=true` when only the scheme should be trusted. Scripts can send `Authorization: Bearer <key>` instead. Every route except `/api/health` and `/api/ready` returns 401 without the key, and `/api/ready` omits the challenge name without it. Serve deployments over HTTPS so the key cannot be read in transit.

[Query parameters](docs/QUERY_PARAMETERS.md) can supply typed JSON values through
the local API or scalar literal defaults through `declare query_parameters(...)`.

Optional [native Kusto API routes](docs/NATIVE_KUSTO.md) execute query language,
management commands and external-service features on a configured Kusto service.
They use server-side credentials and preserve multiple typed result tables.
The hunting editor continues to use the local SQLite API.

Configuration:

| Variable | Default | Purpose |
|---|---|---|
| `STRIEM_ADDR` | `:8080` | HTTP listen address |
| `STRIEM_DATA_DIR` | `./data` | Persistent data directory |
| `STRIEM_CONFIG` | unset | Deployment YAML manifest |
| `STRIEM_MAX_INPUT_BYTES` | `2147483648` | Maximum expanded input size in bytes |
| `STRIEM_SQLITE_MEMORY_LIMIT` | `1073741824` | Memory SQLite may allocate, in bytes; a query beyond it fails |
| `GOMEMLIMIT` | `1GiB` | Soft limit for the Go heap (Go's own variable); Striem sets 1 GiB when unset |
| `STRIEM_ACCESS_KEY` | unset | Key every visitor must present; see below |
| `STRIEM_CLIENT_IP_HEADER` | unset | Header a trusted reverse proxy sets to the client address, such as `CF-Connecting-IP` |
| `STRIEM_SECURE_COOKIES` | `false` | Trust `X-Forwarded-Proto: https` from the proxy to mark the access cookie Secure |
| `STRIEM_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`; `debug` adds one line per HTTP request |
| `STRIEM_KUSTO_ENDPOINT` | unset | Optional native Kusto cluster HTTPS URL |
| `STRIEM_KUSTO_DATABASE` | unset | Native service database |
| `STRIEM_KUSTO_TOKEN_FILE` | unset | Server-side bearer token file |
| `STRIEM_KUSTO_MANAGEMENT` | `false` | Enable native management commands |

### Logs

Striem writes compact, human-readable logs to standard output. Normal startup output summarizes the loaded deployment instead of printing one line per dataset:

```text
2026-12-01 23:48:35 INFO  Server listening  address=:8080
2026-12-01 23:48:35 INFO  Deployment loaded  datasets=3  events=805192
```

Routine HTTP access messages are logged at debug level (`STRIEM_LOG_LEVEL=debug`) and are omitted from the default output. Each answer is logged with whether it was correct and the challenge's progress. Warnings and errors remain visible; multiline errors are printed as indented text rather than escaped `\n` sequences. Container deployments can collect the same stream through `docker logs` or their configured logging driver.

## Provision datasets

The browser interface has no ingestion or dataset-management controls. Set `STRIEM_CONFIG` to a manifest mounted alongside the prepared logs. Striem opens its HTTP listener while datasets are imported. The loading screen remains visible until provisioning finishes. If provisioning fails, Striem logs the error and exits with status 1, so a restart policy retries transient failures such as a full disk and orchestration sees permanent ones. `SIGINT` or `SIGTERM` during ingestion stops it cleanly; the next start resumes with the datasets that were not yet imported.

Example manifest:

```yaml
challengeName: Northstar Investigation
flag: striem{northstar_investigation_complete}
submissionCooldown: 3s
fullTextIndex: true

questions:
  - id: failed-signin-source
    revision: 1
    title: Trace the failed sign-ins
    prompt: Which source IP generated the most failed sign-ins?
    acceptedAnswers:
      - 198.51.100.77
    caseSensitive: false

datasets:
  - name: Northstar Microsoft 365 audit logs
    table: UAL
    path: events.csv
    format: csv
    source: microsoft365
    timestampPath: CreationDate
    timestampFormat: 2/01/2006 3:04:05 PM
    indexedPaths: [ClientIP, AuditData.ActorIpAddress]
```

`challengeName` is optional, limited to 120 characters, and displayed in the navigation bar. Each dataset requires a `table` name, and multiple datasets may use the same name to combine several inputs into one logical KQL table. Shared table names must use identical casing. Table names must be KQL identifiers and `Events`, in any casing, is reserved for the union of all configured datasets. Relative paths are resolved from the manifest directory. Supported inputs are NDJSON, JSON arrays, CSV with a header row, Windows EVTX, and gzip-compressed variants. The optional `format` is `auto`, `json`, `csv`, or `evtx`; auto-detection selects CSV for `.csv` and `.csv.gz`, EVTX for `.evtx` and `.evtx.gz`, and JSON otherwise. Explicit `format` can override the extension.

For example, two EVTX inputs can contribute to the same `Sysmon` table while retaining their machine identity in `Source`:

```yaml
datasets:
  - name: Sysmon workstation 01
    table: Sysmon
    path: workstation-01.evtx
    source: workstation-01
    timestampPath: System.TimeCreated.SystemTime
  - name: Sysmon workstation 02
    table: Sysmon
    path: workstation-02.evtx
    source: workstation-02
    timestampPath: System.TimeCreated.SystemTime
```

The former `fieldPaths` dataset option is no longer supported. Root fields are discovered and exposed automatically; remove `fieldPaths` from older manifests before upgrading. The normalized `EventType`, `Host`, `User`, and `Message` columns have also been removed; query the corresponding discovered root fields instead. Existing raw event data is preserved when the legacy physical columns are dropped.

The deployment schema change causes configured datasets to be re-ingested on the first upgraded start so their logical field catalogues can be rebuilt. With `fullTextIndex: true`, this also rebuilds the FTS5 index and can take several minutes for a large deployment. The workspace becomes available after provisioning completes; later starts reuse unchanged imported data.

`indexedPaths` adds SQLite expression indexes for frequently filtered JSON paths. Paths are unioned, deduplicated, and sorted across all datasets, and each segment must be a KQL identifier. Use these indexes for selective equality predicates such as `src_ip == "198.51.100.77"` or `AuditData.ActorIpAddress == "198.51.100.77"`; an explicit cast changes the SQLite expression and cannot use the index. Striem does not push ordinary predicates through the KQL pipeline because SQLite already flattens the generated subqueries.

`fullTextIndex` defaults to `false`. Enabling it builds a contentless FTS5 trigram index over raw JSON plus the system timestamp and source, which accelerates a literal `search` when it is the first operator after a physical table source. The original KQL search remains as an exact recheck. Plan for at least an additional 1.5-2.5x the raw JSON size in disk usage and comparable extra ingestion work; trigram density can cost more. The bundled 805,192-event corpus measured 2.29 GB of additional database space, about 3.2x its source files. Local binaries need `go run -tags sqlite_fts5`; the Docker image includes this build tag by default.

Investigation questions are optional. Omit both `questions` and `flag` to use Striem as a normal SIEM workspace; the task strip and Tasks tab are then removed from the interface. When configured, questions share progress across everyone using the deployment. Question IDs must be unique lowercase identifiers. Answers are matched case-insensitively by default after Unicode NFKC normalization, so full-width digits and decomposed accents match their ordinary forms, and runs of whitespace count as one space; `acceptedAnswers` can contain aliases. Incorrect submissions are tracked and limited by `submissionCooldown`, which defaults to three seconds. After ten wrong answers to a question, each further wrong answer doubles its cooldown, up to `maxSubmissionCooldown` (default two minutes, at most one hour), so short answer lists cannot be guessed exhaustively. With `submissionCooldown: 0s` the first ten wrong answers wait for nothing, and escalation then starts from one second, so guessing stays bounded. A wrong answer's response reports the cooldown it starts. The final `flag` is returned only after every configured question is solved. Increment a question's `revision` to reset that question's progress. Changing `acceptedAnswers` or `caseSensitive` without a new revision keeps solves whose recorded answer is still accepted and reopens the others, so a corrected answer cannot leave stale solves unlocking the flag. A `flag` without questions is refused, since it could never be revealed. Progress for a question removed from the manifest is kept, so putting the question back restores its solve. The successfully submitted answer is persisted with shared progress and shown after a task is solved. Configured accepted answers and the flag remain in process memory, so the YAML manifest must be supplied on every startup and kept inaccessible to users.

A record whose timestamp is missing or unparseable fails the import by default, since prepared evidence should be clean. Set `invalidTimestamps: skip` on a dataset to drop such records instead; the startup log names the dataset and how many were skipped, and an input where every record is invalid still fails.

CSV headers become top-level query columns and cells remain strings, preserving identifiers such as `00123`. Empty or duplicate headers and inconsistent row lengths are rejected. Numeric CSV timestamps require an explicit `unix` or `unix_ms` timestamp format. Headers containing dots use escaped [GJSON paths](https://github.com/tidwall/gjson/blob/master/SYNTAX.md) for `timestampPath` or `sourcePath`, such as `host\.name`.

EVTX records expose the dynamic top-level columns `System`, `EventData`, and any `UserData`. Common paths include `System.TimeCreated.SystemTime` for `timestampPath` and `System.Provider.Name` for `sourcePath`; values can then be queried directly as `System.EventID.Value`, `System.Computer`, or `EventData.Image`. Human-readable Windows messages are not embedded in most EVTX files.

`timestampPath` and `sourcePath` use GJSON paths for every format. JSON objects or arrays encoded inside string fields are parsed automatically, including JSON stored in CSV cells, so fields such as `AuditData.ClientIP` can be queried directly. Embedded JSON paths discovered during sampling are normalized on later records, and every stored `RawData` object is minified without changing JSON scalar types or number text. Changed datasets atomically replace previous datasets with the same name, while unchanged files and configuration reuse their existing imported data. Changes are detected by hashing each file's content, so edits that keep a file's size and modification time are still imported. Each start reads every dataset file once to hash it. Datasets absent from the manifest are removed. Timestamps are normalized to UTC but are not rebased.

Valid root-level JSON keys are automatically exposed as logical KQL columns backed by `json_extract`; Striem does not create a physical SQLite column for each field. Nested objects remain dynamic, so a discovered root `process` can be queried as `process.name`. `TimeGenerated`, `Source`, and `RawData` are reserved system names. A conflicting raw key remains available through `RawData`, as do keys that are not valid KQL identifiers. Root keys that differ only by case are omitted from any schema in which they collide because KQL names are case-insensitive.

The field catalogue drives both logical schemas and editor autocomplete. Striem fully discovers fields in records 1 through 5,000 inclusive. After record 5,000, it performs full discovery only for the first record whose exact set of top-level key names has not appeared earlier in the input. Consequently, a nested field first appearing after record 5,000 under an already-seen top-level key set remains queryable but may be absent from autocomplete.

Expanded input is limited to 2 GiB by default and each event is limited to 4 MiB. Set `STRIEM_MAX_INPUT_BYTES` to a positive base-10 integer number of bytes to change the expanded-input limit; invalid, zero, negative, or overflowing values stop startup with a configuration error. The expanded limit applies after gzip decompression.

## Docker

Prebuilt Linux images for AMD64 and ARM64 are published to GitHub Container Registry. `latest` follows the `main` branch; versioned releases are also available as `1.2.3`, `1.2`, and `1`. The examples below use `latest`; pin a version tag for repeatable deployments.

The directory mounted at `/config` must contain `challenge.yaml` and any dataset files referenced by relative path from that manifest.

### Docker

```bash
docker pull ghcr.io/kawijayaa/striem:latest
docker run --name striem --restart unless-stopped -p 8080:8080 \
  -v striem-data:/data \
  -v "/path/to/config:/config:ro" \
  -e STRIEM_CONFIG=/config/challenge.yaml \
  ghcr.io/kawijayaa/striem:latest
```

Open <http://localhost:8080>. The web server is available during startup and shows an ingestion screen until the deployment is fully loaded and indexed. To upgrade, pull the desired tag and recreate the container; the named `striem-data` volume preserves the database.

Give the container a hard memory limit, such as `--memory 3g`. SQLite may use up to 1 GiB (`STRIEM_SQLITE_MEMORY_LIMIT`) and the Go heap aims to stay under 1 GiB (`GOMEMLIMIT`); hostile queries are refused rather than allowed past those limits, and the hard limit keeps the host safe if they are raised.

### Docker Compose

Create `compose.yaml` alongside a `config` directory containing the manifest and datasets:

```yaml
services:
  striem:
    image: ghcr.io/kawijayaa/striem:latest
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      STRIEM_CONFIG: /config/challenge.yaml
    volumes:
      - striem-data:/data
      - ./config:/config:ro
    read_only: true
    tmpfs:
      - /tmp:size=64m,mode=1777
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    mem_limit: 3g
    stop_grace_period: 30s
    # Liveness: /api/health answers while datasets are still ingesting, so
    # a long import is never restarted. Use /api/ready, which stays 503
    # until ingestion finishes, only to decide when to route players.
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/api/health"]
      interval: 10s
      timeout: 3s
      retries: 6

volumes:
  striem-data:
```

Start or upgrade the deployment with:

```bash
docker compose pull
docker compose up -d
```

Set the image tag in `compose.yaml` to a published version such as `1.2.3` when the deployment must not change until explicitly upgraded. If the GHCR package is private, authenticate first with a GitHub personal access token that has `read:packages` permission:

```bash
echo "$CR_PAT" | docker login ghcr.io -u USERNAME --password-stdin
```

Striem has no user accounts. Set `STRIEM_ACCESS_KEY` for each team's deployment (see above), serve it over HTTPS, and when a reverse proxy sits in front, publish the container port only to that proxy (for example `127.0.0.1:8080:8080`) so clients cannot bypass it or forge `STRIEM_CLIENT_IP_HEADER`.

### Backups and resets

All state lives in `/data/striem.db`: imported events, indexes and the team's challenge progress. Ingested data can always be rebuilt from the manifest, so the progress is what needs protecting during an event. The database runs in WAL mode, so copying the file while Striem runs can produce a corrupt copy. Back up a running deployment with SQLite's online backup instead:

```bash
# Run on the host, against the volume's directory, with the sqlite3 CLI.
sqlite3 /var/lib/docker/volumes/striem-data/_data/striem.db "VACUUM INTO '/backups/striem-$(date +%F).db'"
```

`VACUUM INTO` reads a consistent snapshot while Striem keeps serving. Alternatively, stop the container and copy the volume. To reset a team's progress, stop the container and delete the database (events are re-imported on the next start), or bump each question's `revision` to keep the imported data. After a replaced or removed dataset leaves more than 1 GiB, or half the file, unused, Striem reclaims the space with `VACUUM` at startup; that needs as much free disk space as the database while it runs.

### Build locally

```bash
docker build --build-context ksql=../ksql -t striem .
```

The Dockerfile uses separate Node.js and Go build stages. The Node.js stage installs the locked frontend dependencies, performs the strict TypeScript check, and builds the Tailwind/Vite assets. The Go stage embeds those generated assets into a single stripped binary. The runtime image contains only the binary and its writable `/data` volume; Node.js, the TypeScript sources, and build tools are not included.

## Query

Query a configured dataset directly by its manifest table name:

```kusto
UAL
| where Operations == "UserLoginFailed"
| take 100
```

`Events` remains available as a union of every configured table. Its schema contains the union of discovered root fields, and fields absent from a particular event evaluate to null. Conflicting field types are exposed as `dynamic`.

Every table exposes these system columns plus its discovered root fields. The complete source record remains in `RawData`.

Available columns:

```text
TimeGenerated  datetime
Source         string
RawData        dynamic
```

Example:

```kusto
Events
| where Operations == "UserLoginFailed"
| extend ClientIP = tostring(AuditData.ClientIP)
| summarize Failures=count() by ClientIP
| order by Failures desc
```

The web interface lists every available data source and groups discovered JSON fields by table. Selecting a source updates the current query; selecting a field inserts its path into the editor, and its **Top** button counts the field's ten most common values in the active table (within any time range), each of which filters the query at the cursor. Selecting a value in a summarized result offers **Matching events**, which adds a query for the events behind that row (its group-by columns as filters) below the summary and runs it. Keys that are not valid KQL identifiers use bracket access:

```kusto
Events
| project TimeGenerated, Value = RawData["field.with.dots"]
| order by TimeGenerated desc
```

Press `Shift+Enter` or `Ctrl+Enter` in the query editor to run the query at the cursor, as on the native console page. Query tabs (**+**, up to 12) each keep their own query, undo history and results; they persist in the browser, a shared link opens in a tab of its own, and Delete or middle-click on a tab closes it. As in Sentinel, one editor can also hold several queries separated by blank lines: the one under the cursor is marked and runs, or the selection when text is selected. Error positions, pivots and time filters apply to that query. Press `Alt+Enter` to insert a new pipeline line beginning with `|`. **Format** (`Shift+Alt+F`) puts each operator on its own line without touching strings or comments, and **Shortcuts** (or `?`) lists every keyboard shortcut. Vim keybindings load the first time they are turned on. Dynamic cells show a one-line preview of their value; selecting one opens it in the searchable event viewer, whose **Fields** view lists every nested value with Filter and Exclude actions (nested values compare as text, such as `tostring(details.action) == "login"`). Selecting a value offers filter, exclude, copy value and copy row (as JSON). When a result is cut off at 1,000 rows, a notice above the results says so.

**Time range** limits every table a query reads, including both sides of joins and unions, as Sentinel's picker does: choose the last hour, day or week before the latest event (CTF data is rarely near the current time) or a custom start and end. The range persists in the browser, travels in share links, and a notice above the results names it. Leave it at **Set in query** to filter with `where` instead.

The navigation bar shows the project and challenge names. The browser keeps the 50 most recent hunts, named saved hunts, and answer drafts in local storage. Saved hunts can be renamed, exported to a JSON file and imported in another browser. If the access cookie expires, a banner asks for the access link again. Copy link creates a URL containing the current query. Results that include `TimeGenerated` display a selectable histogram of the visible rows. Datetimes read the same in the table, cards, value toolbar and histogram, as `2024-01-01 00:00:00.5 UTC` with their stored precision; **Times: UTC** switches them to the browser's zone, and copying or pivoting still uses the stored value.

KQL parsing, schema binding, and relational SQL lowering are provided by [`github.com/kawijayaa/ksql`](https://github.com/kawijayaa/ksql) from the independent sibling checkout at `../ksql`. Supported tabular operators are:

```text
where, filter, search, project, project-away, project-keep, project-rename,
project-reorder, extend, summarize, distinct, count, serialize,
order by, sort by, top, take, limit, sample, sample-distinct, as,
mv-expand, mv-apply, union, join, lookup, getschema
```

`getschema` returns column names, zero-based positions, .NET type names, and KQL types from the bound input schema. Unknown types and `kind=csl` remain unsupported.

`project-away`, `project-keep`, and `project-reorder` accept case-sensitive `*` column patterns. Reordering supports `asc`, `desc`, `granny-asc`, and `granny-desc`; the latter two sort embedded ASCII numbers numerically. Overlapping reorder patterns keep each column at its first matching position. Zero-column results remain unsupported.

`join` supports `innerunique` (the KQL default), `inner`, `leftouter`, `rightouter`, `fullouter`, `leftsemi`, `leftanti`, `rightsemi`, and `rightanti`. The default deduplicates the left side by the complete equality-key tuple and keeps one complete representative row; duplicate representatives are unspecified. Use `kind=inner` to retain all matching left rows. Semi/anti joins return only columns from the retained side. `lookup` supports `inner` and `leftouter`. `union` aligns columns by name and type. The default `kind=outer` includes every column, fills missing cells with null, and suffixes conflicting types (for example, `value_long` and `value_string`). `kind=inner` retains common name/type pairs. Standalone `union TableA, TableB` and pipeline unions both work. Wildcard inputs, `withsource`, fuzzy resolution, and zero-column results remain unsupported.

`parse` and `parse-where` extract typed columns from text in `simple`, `regex` (with `flags=imsU`) and `relaxed` modes, for example `| parse-where Message with "Failed password for " User " from " SourceIp " port " Port:int`. Unmatched rows get null columns with `parse` and are dropped by `parse-where`; strict modes null every column when one typed conversion fails. Timespans (`1d`, `90m`, `datetime(...) + 1h`, `End - Start > 5m`) are typed and displayed as `d.hh:mm:ss`; `ago`, `now(offset)`, `bin`, `totimespan` and `dayofweek` accept them.

`evaluate bag_unpack(AuditData)` turns each property of a dynamic column into its own column (an output schema such as `: (*, UserId:string)` skips data discovery).

A final `render` draws a chart above a **Table** tab that keeps every value: `timechart`, `linechart` and `anomalychart` as lines with a hover and keyboard readout, `areachart` and `stackedareachart` as areas, `columnchart` and `barchart` as bars (`kind=stacked` and `stacked100` stack them), `scatterchart` as points and `card` as one large value. `piechart` draws as sorted bars, which compare slices more accurately. Charts honor `title`, `xtitle`, `ytitle`, `xcolumn`, `ycolumns`, `series`, `ymin`, `ymax`, `legend`, `accumulate`, and log axes. At most eight series get their own color (three for scatter); the rest are combined as Other. `ladderchart`, `pivotchart`, `timepivot`, `treemap` and `table` stay tables, and the status line names the visualization.

After `sort`, `top` or `serialize`, the window functions `prev`, `next`, `row_number`, `row_cumsum`, `row_rank_dense` and `row_rank_min` work in `extend`, `project`, `serialize` and `where`, for example `| sort by Time asc | extend Gap=datetime_diff('second', Time, prev(Time))`.

`parse-kv` extracts requested keys with explicit delimiters (optionally quoted, escaped or greedy), free-form non-alphanumeric delimiters, or a two-group regex, for example `| parse-kv Line as (action, src, dport:int) with (pair_delimiter=' ', kv_delimiter='=')`. `todatetime` accepts ISO 8601 plus Microsoft's RFC 822, RFC 850 and Sortable spellings, and `toguid` normalizes GUID text.

Supported scalar operators include arithmetic and comparisons, Boolean `and`/`or`, membership with `in`, `!in`, `in~`, and `!in~`, ranges with `between`, and `contains`, `startswith`, and `endswith` string matching. Striem's bounded SQLite regular-expression adapter also supports literal alphanumeric terms with `has`, `has_cs`, `hasprefix`, `hassuffix`, their negated forms, `has_any`, and `has_all`.

The compiler supports common casts, conditionals, string and mathematical functions, plus `count`, `countif`, `sumif`, `sum`, `min`, `max`, and `avg`. Striem also maps its bounded SQLite helpers and aggregates: `now`, `ago`, `todatetime`, `parse_json`, `array_length`, `bag_keys`, `bag_has_key`, `set_has_element`, `base64_decode_tostring`, `url_decode`, `ipv4_is_private`, `ipv4_is_in_range`, `split`, `extract`, `trim`, `replace_string`, `make_set`, `make_list`, `make_bag`, `make_bag_if`. KSQL implements `take_any`, `take_anyif`, and deprecated `any`/`anyif` as coherent row selectors rather than independent column minima.

`toint`, `tolong`, `toreal`, and `todouble` return null for invalid numeric text or overflow. Integer conversions truncate toward zero; `toint` enforces signed 32-bit bounds and `tolong` enforces signed 64-bit bounds. `tobool` and `toboolean` accept Boolean text and numeric inputs.

Additional hunting functions include `not`, `bin`, `startofday`, `endofday`, `startofweek`, `endofweek`, `startofmonth`, `endofmonth`, `startofyear`, `endofyear`, `dcount`, `dcountif`, `count_distinct`, `count_distinctif`, `avgif`, `minif`, and `maxif`.

```kusto
Events
| where not(Source == "noise")
| summarize Events=count(), Sources=dcount(Source) by Hour=bin(TimeGenerated, 1h)
| order by Hour asc
```

`not(expression)` preserves null and returns a Boolean value. `bin` supports numeric values and UTC datetimes with a constant duration (including a scalar `let` binding); timespan-valued bins are not yet supported. Calendar functions accept an optional integer period offset, weeks begin on Sunday, and end-of-period values use Kusto's 100 ns precision. Null or invalid datetime values return null.

Distinct counts ignore nulls. Striem computes `dcount`/`dcountif` **exactly**, unlike Kusto's approximate implementation; their optional constant accuracy argument accepts 0–4 but does not change the exact result. Distinct state is limited to 100,000 values or 4 MiB per group, returning an error instead of a partial count when exceeded. Conditional average/minimum/maximum return null when no non-null values satisfy the predicate.

`variance`, `variancep`, `stdev`, and `stdevp`, together with their `if` variants, accept numeric values and ignore nulls. Sample statistics use Bessel’s correction; population statistics divide by the number of values. Empty groups return null, and sample statistics require at least two values. Non-finite inputs and accumulation overflow return explicit query errors.

`make_bag(expr [, maxSize])` and `make_bag_if(expr, predicate [, maxSize])` merge dynamic property bags and skip non-bag values. Duplicate keys keep an unspecified input value. Empty groups return `{}`. `maxSize` must be a constant integer from 1 to 1,048,576 (the default); the deprecated `make_dictionary` alias defaults to 128. Each input bag and aggregate result is limited to 4 MiB; exceeding the byte limit returns a query error.

Reference semantics: [Kusto `not()`](https://learn.microsoft.com/en-us/kusto/query/not-function), [time buckets](https://learn.microsoft.com/en-us/kusto/query/bin-function), and [distinct count](https://learn.microsoft.com/kusto/query/dcount-aggfunction).

Dynamic object properties can use dot or bracket access, and arrays support zero-based bracket indexing:

```kusto
Events
| project Command=tostring(process.name), FirstTag=tags[0]
```

`mv-expand` supports one dynamic array, an explicit output alias, `with_itemindex`, `limit`, and `to typeof(...)`. `mv-apply` supports one dynamic array and row-wise `where`, `extend`, and `serialize` operators. Its inner pipeline does not yet support row-reducing operators such as `summarize`, `top`, or `take`:

```kusto
Events
| mv-apply Item=items on (
    where Item > 1
    | extend Doubled=Item * 2
  )
| project host, Item, Doubled
```

Scalar variables and reusable tabular pipelines can be declared before the main query:

```kusto
let threshold = 5;
let selectedSource = "sysmon";
let selectedEvents = Events | where Source == selectedSource;
selectedEvents
| top threshold by TimeGenerated
```

Bindings are resolved case-insensitively and can be reused as the main source or inside relational pipelines.

This is a relational KQL subset, not a complete Kusto engine. Recognized features without a safe SQLite lowering return a line and column diagnostic rather than being passed through as unchecked SQL. Query source is limited to 32 KiB, execution to five seconds, and returned results to 1,000 rows; truncated results are reported as such.

## API

```text
GET    /api/schema
GET    /api/fields
GET    /api/questions
POST   /api/questions/{id}/answer
POST   /api/query
POST   /api/query/validate
GET    /api/health
GET    /api/ready
```

There are no user accounts; `STRIEM_ACCESS_KEY` gates every route except the two health checks.

`GET /api/health` reports whether the database is reachable; use it for liveness checks. `GET /api/ready` returns `503` while deployment ingestion is running and changes to `200` only after ingestion, indexing, optimization, and query-catalog publication finish; use it to decide when to route traffic, not to restart the container. Data API routes also return `503` during that window; static web assets remain available.

State-changing API requests require `Content-Type: application/json` and `X-Striem-Request: 1`. Browser requests are additionally checked using `Origin` and `Sec-Fetch-Site`; cross-origin submissions are rejected. These checks provide CSRF protection but do not replace authentication or proxy access controls.

`POST /api/query` and `POST /api/query/validate` accept an optional `"timeRange": {"start": "…", "end": "…"}` of RFC 3339 instants (start inclusive, end exclusive) that limits every table the query reads. `GET /api/schema` reports the earliest and latest event times as `timeSpan`.

`POST /api/query/validate` parses and compiles a query without executing it. Valid queries return `204 No Content`; invalid queries return the same positioned diagnostic as `POST /api/query`.

## Test

```bash
npm run check
npm run build
npm test
npx playwright install chromium
npm run test:e2e
go test ./...
go test -tags sqlite_fts5 ./...
go test -race ./...
```

Browser tests use temporary databases and fixtures on ports 18081 and 18082. They do not modify the configured deployment. See [TESTING.md](TESTING.md) for feature coverage and remaining limits.

KSQL remains a separate repository. Run its tests with `cd ../ksql && go test ./...`. Docker builds receive the sibling checkout as the named `ksql` build context, so no compiler copy is needed in this repository. CI checks out the compiler at the explicit commit recorded in each Docker workflow; that commit must be published to KSQL before remote builds can use it. Full-language implementation progress is tracked in [docs/KQL_IMPLEMENTATION.md](docs/KQL_IMPLEMENTATION.md).

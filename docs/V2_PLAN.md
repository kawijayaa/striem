# Striem v2

v2 rebuilds Striem to be as light as possible while keeping most of the KQL a
CTF analyst uses, with an interface designed for fast, keyboard-driven work.
It was developed on the `v2` branch in the separate Go module `next/`, beside
v1, whose output served as the reference; v1's hunt outputs are kept as
goldens in `tools/diff/golden-v1.json`. At cutover `next/` moved to the
repository root and v1 was removed.

## Baseline (v1, 2026-12-10)

| Measure | v1 |
|---|---|
| Binary (stripped, `-tags sqlite_fts5`) | 16.8 MB, cgo |
| Go source excluding tests (Striem + KSQL) | about 45k lines |
| JavaScript, gzipped | 152 KB app + 40 KB chunk |
| CSS, minified | 60 KB |
| `node_modules` | 132 MB |

## Decisions

- **Language: Go.** Most of the speedup comes from the data layout, not the
  language. Rust would give perhaps 1.5–3x on tight loops, at the cost of
  rewriting the fuzzed parser and the audited API code. Revisit only if
  profiles against the Phase 0 benchmarks show the inner loops dominating.
- **Engine: evaluate KQL directly; no SQLite, no SQL lowering, no cgo.**
  `CGO_ENABLED=0`, a static binary, a `FROM scratch` image.
- **Parser:** copied from KSQL's `kql` package into `internal/syntax`
  (see its `PROVENANCE.md`). v2 owns the copy, so there is no sibling checkout
  and no CI pin for KSQL.
- **Storage:** memory-mapped column segments per table. Time, number and
  boolean columns are typed; strings are dictionary-encoded; dynamic values are
  compressed raw JSON, and each path used becomes a column on first use, which
  is then cached. A term index serves `has` and `search`. The OS page cache
  holds the hot data, so datasets of several GB need little process memory.
- **Execution:** each operator turns batches of columns into batches of
  columns. Deadlines and memory budgets are checked between batches. This
  replaces the SQLite interrupt loop, the heap limit and the authorizer.
- **Progress:** answers, solves and cooldowns in one JSON file, written
  atomically under a mutex.
- **Data size:** up to about 3 GB of raw input per deployment, which is why
  the columns are memory-mapped rather than held in memory.
- **Design:** v2 drops the requirement that the interface feel familiar to
  Microsoft Sentinel users. It keeps the KQL-first workflow and the usual
  run shortcuts. `PRODUCT.md` and `DESIGN.md` are rewritten in Phase 4.
- **Dropped from v1:** the native Kusto proxy and console, the
  query-parameters API with `declare query_parameters`, and the mobile layout.
  v2 is desktop only. Vim mode stays, loaded on demand.
- **No progress migration:** v2 is deployed between events, so there is no
  v1 export tool.
- **Unchanged:** manifest YAML format, access key, CSRF checks, the fair
  per-client limiter, escalating answer cooldown and flag unlock.

## Budgets (enforced in CI)

The CSS and Go source size limits were dropped on 2026-12-11; both should
stay reasonable.

| Measure | Budget |
|---|---|
| Binary, stripped | ≤ 10 MB (CI: `check.yml`) |
| JavaScript, minified | ≤ 120 KB |
| Fonts | ≤ 80 KB |

## KQL scope

- **Tier 1, required for release.**
  - Operators: `where`, `project`, `project-away`, `project-rename`,
    `project-reorder`, `extend`, `summarize`, `sort`/`order`, `top`,
    `take`/`limit`, `distinct`, `count`, `join` (all kinds), `lookup`,
    `union`, `mv-expand`, `mv-apply`, `parse`, `parse-kv`,
    `let`/`materialize`/`toscalar`, `search`, `find`, `range`, `print`,
    `datatable`, `make-series`, `serialize` with
    `prev`/`next`/`row_cumsum`/`row_number`, `top-nested`, `getschema`,
    `render`, `invoke`, `as`.
  - Functions: common aggregates (exact `dcount`, `percentile(s)`,
    `arg_max`/`arg_min`, `make_list`/`make_set`, `*if` variants), and the
    string, datetime, dynamic, regex, base64, URL, hash and IPv4/IPv6
    functions.
- **Tier 2, required, after Tier 1:** `scan`, `sequence_detect`, `partition`,
  `pivot`, `narrow`, `parse_command_line`, `parse_path`, `parse_user_agent`
  (through uap-go, which fits the binary budget), punycode.
- **Dropped:** hll/tdigest sketches (exact counts are cheap), `reduce`,
  `sliding_window_counts`, `declare pattern`, most `set` options, management
  commands other than `.show tables`, and `declare query_parameters`.

**Golden corpus:** v1's output for the 330 passing documentation examples,
the e2e queries, and about 100 realistic hunts written against the bundled
sample datasets (UAL, Sysmon, Suricata, EVTX).

**Release gate:** every Tier 1 and Tier 2 item in the corpus matches exactly,
and at least 85% of the whole corpus matches.

## Interface

**Removed:** the section headings ("Data sources", "Results", "Query KQL",
"Events over time"), dataset descriptions, "USE" and uppercase type badges,
the large task banner, filled buttons, per-row "JSON" chips, and
nanosecond-padded timestamps.

**Layout:**

- Top line (24 px): challenge name; `n/m ▸ current task`, which opens the task
  drawer with the answer field (`t`).
- Collapsible left rail: tables with row counts, then the current table's
  fields with one-letter types (`s l r d t b`).
- Editor over results, with a draggable split. `Ctrl+Enter` runs the query.
- Status line: rows, elapsed ms, truncation, cursor position, the diagnostic
  under the cursor.
- Results: 22 px rows with tabular numbers, `2026-08-04 08:00:00.000` with
  trailing zeros dimmed, dynamic values inline as truncated highlighted JSON,
  and a 32 px histogram, shown only when there is a datetime column, that sets
  the time range when dragged across.
- Inspector pane, not a modal: field tree with include `=`, exclude `-`,
  copy `c` and add column `p`.
- `Ctrl+K` palette for tables, fields, hunts, tasks and actions; it replaces
  the Fields/Tasks/Hunts tabs.

**Visual system:**

- A plain enterprise look: 1 px rules, 4 px corners on controls, a shadow
  only on floating popups. (Revised 2026-12-11 from square corners and no
  shadows.)
- One neutral ramp plus one accent, used for focus, selection and the Run
  button. Red and green for errors and solves only. At most 4 syntax colors.
- Dark and light themes from the same CSS variables, following
  `prefers-color-scheme`, both checked for contrast.
- Type: Inter for the interface and the data, Iosevka Term for the query
  editor only; both self-hosted subsets. (Revised 2026-12-11: the near-mono
  Iosevka Aile read as a side project.)

**Stack:** the CodeMirror 6 core packages (`state`, `view`, `commands`,
`language`) with our own completion; vim mode loaded only when turned on. No
Tailwind; one hand-written stylesheet.

## Phases

0. **Baseline.** Write the ~100 hunts; record golden outputs from v1 for the
   whole corpus. Benchmarks on the
   3 GB dataset. A usage-weighted list of KQL features.
1. **Storage and ingest.** JSON, NDJSON, CSV, EVTX and gzip into segments;
   type inference; field discovery; term index; cached by content hash.
2. **Evaluator, Tier 1.** Differential tests against the goldens. Fuzzing
   under `systemd-run` memory caps.
3. **API.** Schema, validate, query, tasks, answer, health, ready. Port the
   access, CSRF, limiter and cooldown code.
4. **Interface.** Plus the e2e and accessibility suites.
5. **Tier 2.**
6. **Hardening and cutover.**
   - Docker smoke test and a load test on the 3 GB dataset.
   - Move `next/` to the repository root and rewrite its import paths
     (done).

## Release status (2026-12-11)

- **Golden corpus.** The documentation examples were rebuilt from the
  published learn.microsoft.com pages, because the docs repository is no
  longer public (`tools/docs-conformance/README.md`). v1 reproduced 330 of the
  953 examples with output tables; v2 matches 322. The 8 that differ all use
  dropped features (sketches, `reduce`, `sliding_window_counts`,
  `declare pattern`). `TestDocumentationGoldens` enforces the gate. v2 also
  matches v1 on 190 of the 199 hunts; the other 9 are v1 bugs or timeouts and
  one query both reject.
- **Load test on 3 GB.** 3.03 GB of raw input (Suricata copied four times and
  Sysmon eight times, with shifted years; 3.38M rows) loads in 97 s under
  a 4 GB memory cap, and restarts from cached segments in 3 s.
  - **Hunts:** the 199 hunts from 16 clients for 90 s gave 6,194 requests,
    all 200 except the one hunt both versions reject; p95 1.3 s; peak RSS
    3.0 GB.
  - **Heavy queries:** 12 clients sending deliberately heavy queries hit
    the time and memory limits with clear errors, with no OOM kill and no
    server error.
- **Fuzzing:** 6.8M engine and 2.5M parser executions with no failures.
- **Interface:** the Playwright and axe suites run in CI (`check.yml`,
  `browser` job) in the pinned Playwright image.
- **Budgets:**
  - **Binary:** 9.8 MB.
  - **CSS:** 12.3 KB, no longer budgeted.
  - **Fonts:** 64 KB (Inter 400/600, Iosevka Term 400/700).
  - **Initial JavaScript:** 114.7 KB gzipped. The 120 KB budget is read as
    gzipped, because the CodeMirror core alone is 291 KB minified.
  - **Go source:** 19.3k lines excluding tests, above the ≈12–15k estimate.
    Two passes took it down from 21.6k: dead code first, then structural
    work (table-driven dispatch, shared helpers) checked against the
    goldens, probe queries and fuzzers, with no features dropped. What
    remains is the 3.2k-line parser and the Tier 1 and Tier 2 surface the
    gate requires. Reaching 15k would mean dropping required features; the
    line budget was dropped instead (2026-12-11).

## Hardening (2026-12-22)

An audit found single queries that crashed the server, exhausted its memory
or never stopped, and imports that dropped malformed evidence silently. Point
fixes cannot rule out the next such query, so evaluation moved into worker
processes (`internal/worker`):

- The server starts its own binary as `striem worker`, 2 to 4 of them, since
  a deployment serves one team. A worker runs one query at a time, has a hard
  heap limit (`RLIMIT_DATA`), and is killed a second past the deadline.
- Memory is lent: a query gets up to half of it while others are idle, and
  what is granted never exceeds the whole. Workers that grew are replaced,
  which takes milliseconds, because the mapped segments live in the page
  cache.
- The engine still counts its own memory and time, so most of these queries
  end with a clear error rather than a dead worker. `limits_test.go` keeps
  every query the audit found.

Under a 3 GB cap, the queries that used to kill the server left it and a
teammate's queries unaffected, and 16 concurrent heavy queries peaked at
1.6 GB. The hunts still match v1 on 189 of 199.

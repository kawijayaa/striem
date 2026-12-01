# Feature verification

The feature audit exercises documented capabilities using deterministic fixtures, actual SQLite execution, HTTP integration tests, and Chromium browser workflows. Passing these tests does not establish that every possible query, input file, browser, or deployment is bug-free.

## Run the checks

```sh
npm ci
npm test
npm run build
go test ./...
go test -race -tags sqlite_fts5 ./...
npx playwright install chromium
npm run test:e2e
```

The browser suite starts two isolated servers on ports 18081 and 18082. Each server uses a temporary database and generated NDJSON, gzip JSON-array, CSV, and EVTX fixtures. Normal and challenge workspaces are tested independently. The servers and their temporary directories are cleaned up after the run. Chromium can optionally be selected with `STRIEM_TEST_CHROMIUM=/absolute/path/to/chrome`.

For the Docker checks:

```sh
docker build --build-context ksql=../ksql -t striem-feature-test .
python3 tests/e2e/docker-smoke.py
```

The smoke test creates a uniquely named, non-root container with a read-only root filesystem, no external network, a temporary configuration, and an anonymous data volume. It checks readiness, HTML/fonts, FTS queries, challenge completion, and persistence across restart. It removes the container and its volume afterwards; the local test image remains available.

## Coverage

| Area | Verification |
| --- | --- |
| Ingestion | Existing Go tests cover JSON arrays, NDJSON, CSV, EVTX, gzip variants, source/time mappings, embedded JSON, field discovery, size limits, rollback, and record order. Browser fixtures additionally exercise four formats through process startup and HTTP queries. |
| Deployment | Relative paths, file replacement/reuse (content-hashed, including same-size edits with unchanged modification times), removed datasets, shared tables, field indexes, unsafe paths, `events` table names in any casing, flags without questions, `invalidTimestamps`, invalid manifests/questions, optional challenges, and FTS recovery. |
| KQL | Execution matrix covers every documented tabular operator, all documented join/lookup kinds, variables, aggregates, casts, dynamic fields, string/IP/decoding helpers, membership, ranges, and clocks. Existing tests cover diagnostics, limits, unsupported lowering, and FTS. |
| APIs | All data routes, readiness/loading/error transitions, health, schema/fields, validation/execution, truncation reporting, time ranges across joins, cancellation, malformed requests, CSRF checks, access cookies (session tokens, legacy upgrade, `__Host-` behind HTTPS proxies), fair query scheduling across clients, methods, and static routing. |
| Questions | Wrong/correct answers, concurrent answers (every submission must succeed), cooldown and its escalation (including from a zero cooldown), cooldown reported with wrong answers, aliases/case and Unicode normalization, shared progress, revision reset, stale solves after answer changes, kept progress for removed questions, Unicode limits, flag disclosure, drafts, and restart persistence. |
| Desktop browser | Source selection, field filtering/insertion, field top values, autocomplete, diagnostics, execution/cancellation, running the query at the cursor among several, query tabs, time ranges, formatting, shortcuts dialog, Vim toggle, sorting/resizing, keyboard cell navigation, JSON previews, event Fields view pivots, JSON search/copy, safe text rendering, value and row copy, filter/exclusion/undo (including double-click), matching events for summarized rows, UTC/local times, charts for `render` with keyboard readouts, truncation and failure notices, cooldown feedback, the expired-access banner, calculated-column filters, timeline filters, and empty results. |
| Hunts | Save/reopen/rename/remove/undo, export and import, reload persistence, 50 recent hunts/clear, clipboard share links, and URL round trip. |
| Mobile browser | 390×844 layout, view switching, keyboard tabs, query execution, result cards (rendered only on phones), named pivot buttons, expandable task prompts, wrapped flags, JSON details, value pivots, and horizontal overflow check. |
| Browser failure states | Loading/startup-error screens, malformed API JSON, cancellation, and unavailable/malformed local storage. |
| Supporting UI | Sorting and row identity, tabs, toast expiry/action behavior, browser storage validation and failures, query blocks, the formatter, time formatting and ranges, JSON field paths and the chart model. |
| Accessibility | axe-core WCAG 2.1 AA scans of the workspace, results, event viewer and its Fields view, time range and shortcuts dialogs, field top values, query tabs, a chart with its readout, tasks, hunts, phone layout and the native console; keyboard focus is always visible and never trapped. |
| Styling | The CSS consolidation was checked by snapshotting every element's computed style in 42 states (desktop, 1024 px and phone) before and after: no differences. |
| Container | Image build; non-root/read-only runtime; embedded static assets; FTS; persisted challenge/data after restart. |

The suites now hold 67 Chromium scenarios and 16 frontend unit-test files (69 tests). Go statement coverage without the FTS build tag measured **80.2% overall**, including **91.2% API** and **89.9% KQL**. Full Go tests also pass with the FTS build tag and race detector.

## Bugs fixed during this pass

- `between` emitted SQL that SQLite could not execute; bounds now lower to inclusive comparisons.
- API/manifest text limits counted UTF-8 bytes despite advertising characters; they now count Unicode code points.
- Console logger attributes inherited groups added after those attributes were bound; each attribute now retains its original group scope.
- Null and missing result values violated sort-comparator symmetry; they now compare equally.
- Running a toast action could hide the new toast created by that action; the old toast now closes first.
- Field completion included preceding operators such as `project` in the match; ordinary field tokens now match independently while multiword sort operators remain supported.
- Result filters were inserted before projections/aggregations that defined their columns; filters now append to the producing pipeline.
- README startup descriptions contradicted actual loading/error behavior; the descriptions now match the tested lifecycle.

## Remaining limits

- Browser automation covers Chromium on Linux, with desktop and emulated mobile dimensions. Firefox, Safari, real touch devices, screen readers, and clipboard permission behavior on remote insecure origins were not verified.
- The Docker check targets the local architecture. ARM64 images, registry publishing, Cloudflare tunnels, and external authentication proxies were not exercised.
- The fixtures are small. Production-scale ingestion, sustained load, disk exhaustion, power loss, and all combinations of KQL operators require separate testing.
- Charts were reviewed by screenshot at desktop and phone widths on the 805,192-event corpus, not with every render property combination.

## Documentation conformance

`internal/kql/docs_conformance_test.go` compares Striem against the examples
in Microsoft's KQL reference. It is opt-in and needs a local docs checkout:

```bash
git clone --depth 1 --filter=blob:none --sparse https://github.com/MicrosoftDocs/dataexplorer-docs.git docs-src
git -C docs-src sparse-checkout set data-explorer/kusto/query
python3 -I tools/docs-conformance/extract.py docs-src/data-explorer/kusto/query > /tmp/examples.json
DOC_EXAMPLES=/tmp/examples.json DOC_REPORT=/tmp/report.json go test ./internal/kql -run TestDocumentationExamples -v
```

The report groups examples into `pass`, `mismatch`, `names`, `compile`,
`runtime` and `unknown-input` (examples that need tables such as StormEvents).
Run heavy suites under a memory cap, for example
`systemd-run --user --scope -p MemoryMax=4G`.

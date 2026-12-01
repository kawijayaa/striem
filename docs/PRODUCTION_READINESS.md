# Production readiness

Status as verified on 2026-12-01. Each item names the check that verifies it.

## Build and deployment

| Item | Verified by |
|--|--|
| The Docker image builds from a clean context with KSQL as a build context, as CI does. | `docker build --build-context ksql=../ksql .` |
| The container runs as the unprivileged `striem` user, with data on a separate `/data` volume. | `docker exec … id` → `uid=100(striem)` |
| A mounted read-only challenge ingests, reports ready, and serves the UI and native console page. | Container smoke test: `/api/ready`, `/`, `/kusto.html` |
| Dataset and index paths in the config cannot escape the config directory or inject SQL. | `internal/deployment` tests, `ValidateIndexedPath` |
| Base images are pinned by digest (Go 1.27.4) and actions by commit; Dependabot proposes updates weekly, and a weekly check scans the built binary with govulncheck. | `.github/workflows/docker-check.yml`, `.github/dependabot.yml`; `govulncheck -mode=binary` on the image binary: no vulnerabilities (2026-12-01) |
| A failed startup exits with status 1 so restart policies retry it; SIGTERM during ingestion stops cleanly; leftover EVTX buffers are removed at startup. Bad `STRIEM_*` settings stop startup. | Smoke run of the binary (bad manifest, bad settings, SIGTERM mid-ingest), container `docker stop` (exit 0) |
| Liveness is `/api/health`; `/api/ready` only gates traffic, so a long ingestion is never restarted. | README compose example |
| Changed evidence is re-imported even when size and modification time are unchanged. | `TestLoadReimportsSameSizeEditWithSameModificationTime` |
| The write-ahead log is truncated after ingestion and space left by replaced datasets is reclaimed. Backups use `VACUUM INTO`. | `Store.Compact`; smoke run (WAL 0 bytes after load); README backups section |

## Security

| Item | Verified by |
|--|--|
| State-changing requests need `X-Striem-Request`, plus same-origin `Sec-Fetch-Site` and `Origin`. | Container smoke test (403 without the header and for cross-site requests) |
| The access cookie holds an HMAC-derived session token, never the key; behind a trusted HTTPS proxy it is `Secure` with the `__Host-` prefix. `/api/ready` names the challenge only to visitors with the key. | `TestAccessCookieHoldsASessionToken`, `TestReadinessHidesTheChallengeNameWithoutAccess`, container smoke test |
| A panic in any SQLite function or aggregate becomes a query error instead of crashing the server, and its Go text is not shown to players. | `TestAggregatePanicsBecomeQueryErrors`, `TestRecoverFunction` |
| Simultaneous answers all succeed (write lock taken with `BEGIN IMMEDIATE`); they previously failed with "database is locked". | `TestSolvedQuestionsAndConcurrentGuesses`, `TestConcurrentAnswersToDifferentQuestions` |
| Changing accepted answers without a new revision reopens solves whose answer is no longer accepted. Answers compare after NFKC normalization. A zero cooldown still escalates. | `TestChangedAnswersReopenStaleSolves`, `TestAnswerNormalization`, `TestCooldownAfter` |
| The Go heap has a 1 GiB soft limit by default (`GOMEMLIMIT`); hostile aggregate queries measured about 240 MB each. | Memory probe (2026-12-01); README memory guidance |
| Native Kusto management cannot be enabled for a deployment with questions; the guide explains scoping the shared principal. | Startup check in `cmd/striem`; `docs/NATIVE_KUSTO.md` |
| Every response sends a CSP, `X-Frame-Options: DENY`, `nosniff` and `no-referrer`. API responses are never cached. | `TestSecurityHeaders`; 50 browser tests pass under the CSP |
| User queries run on `query_only` connections and cannot write. | `TestQueryDatabaseIsReadOnly` |
| Queries see only catalog tables, not progress or SQLite internals. | Container smoke test: `table("investigation_progress")` is unknown |
| Answers are compared in constant time over SHA-256 hashes. The flag appears only when every task is solved. | `TestChallengeProgressAndCompletion` |
| Concurrent guesses cannot bypass the submission cooldown. | `TestSolvedQuestionsAndConcurrentGuesses` (30 parallel guesses record 1 attempt) |
| Request bodies, queries, answers and results are bounded: 64 KiB, 32 KiB, 512 characters, and 1,000 rows or 32 MB; larger results are truncated and say so. Queries stop after 5 s. | `TestScanRowsTruncatesLargeResults`, `TestQueryReportsTruncatedResults` |
| A query that outlives its 5-second deadline is interrupted repeatedly until it stops, so runaway queries cannot hold connections. The API stays responsive meanwhile, and limit errors explain themselves. | `TestRunawayQueriesStopAtTheirDeadline`, `TestQueryLimitErrorsAreExplained`, container test (6 runaway queries all stop at 5 s) |
| Hostile queries keep server memory bounded (318 MB peak across range, make_list, cross join and strrep attacks). SQLite may allocate at most 1 GiB (`STRIEM_SQLITE_MEMORY_LIMIT`), so a GROUP BY over many large distinct values, which once reached 7 GB in 5 s, fails with an explanation. | Local load test, `TestQueriesStopAtTheMemoryLimit` |
| One 5-second deadline covers compilation and execution. Pivot and bag_unpack key discovery share it, so one request cannot chain discovery queries for minutes (previously 37 s per request). | `TestDiscoveryQueriesShareTheQueryDeadline` |
| Each client runs at most two queries at once and its further queries queue; across clients, a freed connection goes to the waiting client running the fewest queries, then the one served least recently, so a few clients (or one posing as many) cannot starve the rest. Behind a reverse proxy, `STRIEM_CLIENT_IP_HEADER` identifies clients. | `TestClientKeys`, `TestClientLimiterQueuesEachClient`, `TestClientLimiterSharesConnectionsFairly`, `TestRunawayQueriesStopAtTheirDeadline` |
| Failures a query causes itself (limits, `assert`) are logged at debug level, and unexpected query errors at most 30 times a minute, so clients cannot flood the logs. | `TestQueryCausedFailuresAreNotLoggedAsErrors`, `TestLogLimiterBoundsErrorsPerMinute` |
| A dataset cannot ingest the manifest, which holds the flag and answers. | `TestLoadRejectsManifestAsDataset` |
| A SQLite authorizer on user query connections allows only SELECT, reads of event tables, functions other than `load_extension`, and recursive CTEs; everything else is denied. Isolation holds even if the compiler emitted unintended SQL. A data path that would bypass the read-only pool is refused. | `TestQueryConnectionsDenySensitiveAccess`; every SQLite action the KQL suite performs was logged and falls inside the allowlist |
| A challenge started without `STRIEM_ACCESS_KEY` logs a warning that the deployment and its flag are open to anyone who can reach it. | Startup log |
| Result tables, JSON dialogs, mobile cards and render titles show hostile column names, values and JSON keys as text. | `hostile column names, values and JSON keys render as text in every result view` (Playwright) |
| The image builds with Go 1.27.4 on Alpine 3.24; the shipped binary has no known vulnerabilities, and npm dependencies have no advisories. | `govulncheck -mode=binary` on the image's binary, `npm audit` (2026-12-01) |
| After ten wrong answers to a question, its cooldown doubles with each further wrong answer, up to `maxSubmissionCooldown` (2 minutes by default), so short answer lists cannot be guessed. | `TestCooldownEscalatesAfterRepeatedWrongAnswers`, `TestValidateChallengeMaxSubmissionCooldown` |
| With `STRIEM_ACCESS_KEY` set, every route except health and readiness needs the key, from an access link that sets an HttpOnly cookie or a bearer token. Keys are compared in constant time over SHA-256 hashes. | `TestAccessKeyGuardsEveryRouteButHealthChecks`, `TestAccessLinkSetsCookieAndDropsTheKey` |
| Queries cannot reach progress tables, SQLite internals, files or the network: hostile table names, `externaldata`, `load_extension`, `readfile`, plugins, cross-database references, and identifiers or pivot/bag_unpack keys built from quotes and SQL are rejected or quoted. | Probe battery against a running server (2026-10-30) |
| The compiler does not panic or hang on hostile input. UDF panics are recovered. Regexes are RE2. | `FuzzCompileNeverPanics` (5-minute runs seeded with every operator added since), `FuzzForensicUDFs` (including `parse_user_agent`), `TestCompileTerminatesSafely` |
| `reduce`, `parse_user_agent`, `range`, `strrep` and sketches have input caps. | `TestReduceTermCap`, `TestParseUserAgent` |
| `has` with a per-row term escapes it with `regex_quote`, so data cannot inject regex syntax. | `TestStringOperatorSemantics` |
| The UI builds icons and results with DOM APIs, not HTML strings. | Code review: `web/src` has no `innerHTML` sinks |

## Correctness

| Item | Verified by |
|--|--|
| Microsoft's documented KQL examples, within the CTF scope (see `KQL_IMPLEMENTATION.md`). | Doc harness: 328 pass. Every failure and mismatch was reviewed and classified. |
| Integers beyond 2^53 reach the browser exactly, both top-level and inside dynamic values. | `TestUnsafeIntegersAreExact`, `web/tests/api.test.mjs`, browser walkthrough |
| Real division by zero gives ±∞, displayed as `Infinity`. | `TestArraySortColumnsAndDivision`, `TestScanRowsNormalizesNonFiniteNumbers` |
| A solved task reports later wrong answers as wrong. | `TestInvestigationQuestionWorkflow`, container smoke test |
| Screens render with no console errors: the workspace, results, JSON dialog, save-hunt dialog, hunts, all tasks, the completed challenge with its flag, mobile Query/Results/Investigate, and the native console. | Browser screenshot review |
| A completed challenge reports all tasks solved. The Kusto service link appears only when a service is configured. | `features.spec.ts`, `native-console.spec.ts` |
| The workspace, results, event viewer and its Fields view, time range and shortcuts dialogs, field top values, query tabs, charts, tasks, hunts, mobile layout and native console have no WCAG 2.1 AA violations. Every keyboard-focusable control shows a focus indicator, and Tab moves through the workspace without traps. | `tests/e2e/accessibility.spec.ts` (axe-core) |
| UI flows work at desktop and mobile widths with no console errors or CSP violations. Covered flows: queries (including several per editor and query tabs), results, truncation, sorting, pivots, the event viewer and its Fields view, matching events, field top values, time ranges, UTC/local times, charts, formatting, the timeline, saved hunts with export/import, history, autocomplete, tasks, cooldowns and flag, error recovery, expired access, and the native console. | 67 Playwright tests and 69 unit tests |
| The stylesheet is one dark theme; consolidating three stacked themes changed no element's computed style. | Computed-style snapshots of 42 states before and after |

## Known limitations

- **NaN (accepted for production):** SQLite turns a NaN result into NULL, so `0.0/0.0` and `avg()` over an empty input are null rather than Kusto's NaN.
- **Old browsers:** browsers without `JSON.rawJSON` (before Chrome 114, Firefox 135 and Safari 18.4) show integers beyond 2^53 inside dynamic values as exact digit strings rather than numbers.
- **Charts:** `ladderchart`, `pivotchart`, `timepivot` and `treemap` render as tables; `ysplit` is ignored; pie charts draw as bars.
- **Shared identities:** clients are keyed by address (IPv6 by /64), so a dual-stack host counts twice; fair scheduling limits what that buys. Set `STRIEM_ACCESS_KEY` for real isolation.
- **Publishing:** CI checks out KSQL at the commit pinned in the Docker workflows. Push KSQL before Striem whenever the pin moves.
- **Out of scope by decision:** KQL features outside the CTF scope report unsupported errors. These include geo, series, graph, external plugins, activity metrics, fork/facet and pattern mining. See `KQL_IMPLEMENTATION.md`.

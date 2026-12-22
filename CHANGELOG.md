# Changelog

Releases follow [Semantic Versioning](https://semver.org/). Notes that need
action when upgrading come first.

## 2.0.0 - 2026-12-22

v2 replaces the SQLite engine with one that evaluates KQL directly and
rebuilds the interface. See `docs/V2_PLAN.md`.

### Before upgrading

- Datasets are imported again on the first start.
- v1's progress is not read. Finish running events on v1.
- A malformed JSON field, a damaged EVTX part or a broken CSV record now
  fails the import and says where. Earlier builds dropped the value or the
  events without a word. Set `invalidRecords: skip` on the dataset to import
  the rest; the log and `/metrics` say how much was left out.
- The image has no shell or `wget`. Remove health checks that call them; the
  image brings its own.
- `latest` moves only with releases, not with every push to `main`.
  The last v1 image stays available as `sha-67eabae`.
- Two servers cannot share a data directory. The second waits 30 seconds for
  the first to stop, then exits.
- Give players `/#key=<key>` links. `/?key=<key>` still works, but proxies
  log it.

### Added

- Queries run in worker processes. One that exhausts its memory or ignores
  its deadline fails alone; the server and teammates' queries carry on.
- **Copy link** shares a query and its time range with the team.
- An icon for the browser tab.
- A sign-in page, `/metrics` for Prometheus, JSON logs, logs of queries and
  of access attempts, and `striem version`.
- Memory limits follow the container's when `GOMEMLIMIT` is unset.
- Checksums on imported segments; damaged ones are rebuilt.

### Fixed

- `%` is never negative, as in Kusto: `-14 % 12` is 10.
- Two nulls compare to null, so `where a == b` drops the row.
- `make_list`, `make_set` and `dcount` count absent strings as empty ones.
- `toint()` of a number outside 32 bits is null instead of wrapping.
- `arg_max(x, *)` and `take_any(*)` no longer copy every column of a table.

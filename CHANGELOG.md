# Changelog

Releases follow [Semantic Versioning](https://semver.org/). Notes that need
action when upgrading come first.

## 2.2.0 - 2026-12-25

### Added

- Striem Desktop: drop log files on a window and query them, with no
  manifest, server or network. It has named workspaces, each with its own
  files and saved queries, and exports whole results to CSV or JSON. The
  release has an AppImage for Linux and an installer for Windows, both
  unsigned. The Windows build is a preview: its tests pass on Windows, but
  its window has not been tried there.
- Saved queries have names, and can be renamed, replaced and deleted.
- A licence: MIT.

### Changed

- Clicking a table or a query goes to it if the editor has it, or takes the
  place of an opened one that was not edited. Before, it was always added
  below.
- Buttons, highlights, menus and dialogs are consistent, and symbols no
  longer depend on the system's fonts.

### Fixed

- Text selected on the current line looks selected.

## 2.1.0 - 2026-12-24

### Added

- Datasets from plain text logs, with an optional `pattern` that fills
  columns; Zeek and W3C (IIS, CloudFront) logs; TSV and other delimiters;
  and arrays inside a JSON object, such as CloudTrail's, by `recordsPath`.
- `timezone` and `timestampYear` for timestamps that lack them, as syslog's.
- Wildcards in a dataset's `path`, for several files of a kind.
- UTF-16 files that start with a byte order mark.

### Changed

- With `format: auto`, a file whose extension is not a known one is told by
  its content. Before, it was always read as JSON.

### Fixed

- Enter after a timespan such as `1d` no longer completes it to `1desc`.
- The results stay in view when the window gets shorter than the editor
  height chosen earlier.
- A new time range runs the query as edited, not as it last ran.
- After Stop, filters go to the query whose results are on screen.
- The answer field keeps its focus when the tab returns, and the keyboard
  its place after a filter from the details or a choice in the task list.
- Text in the results and the details can be selected, and the right button
  no longer opens a row.
- Escape stops a running query from the editor too.
- A long time range no longer pushes Save and Copy link out of view.
- Errors mark the right word when the text was edited while the query ran.
- Including an object matches it whatever numbers and keys it holds.
- The completion popup follows the editor as it scrolls.
- Row counts just under a million show as `1.0M`, not `1000k`.

## 2.0.0 - 2026-12-22

v2 replaces the SQLite engine with one that evaluates KQL directly and
rebuilds the interface.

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

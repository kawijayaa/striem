# Design

One screen, dense, quiet. The data is the interface; chrome stays out of
its way.

## Layout

- **Top line, 24 px:** challenge name; `n/m ▸ task`, which opens the task
  drawer; the time range; the palette hint.
- **Rail (Ctrl+B):** tables with row counts, then the current table's
  fields with one-letter types: `s` string, `l` long/int, `r` real,
  `d` datetime, `t` timespan, `b` bool, `{` dynamic, `g` guid. The current
  table follows the query under the cursor.
- **Editor over results,** with a draggable split (also arrow keys). Blank
  lines separate queries; Ctrl+Enter or Shift+Enter runs the one under the
  cursor, or the selection.
- **Histogram, 32 px:** only when the result has a datetime column.
  Complete results are binned in the browser; cut ones by two extra
  queries (extent, then bins). Dragging across it sets the time range.
- **Results:** virtualized 22 px rows, tabular numbers, datetimes as
  `2026-08-04 08:00:00.000` with trailing zeros dimmed, dynamic values as
  truncated highlighted JSON. Click a header to sort; `s` sorts the active
  column; arrows or `hjkl` move; Enter opens the row; `c` copies a cell.
- **Inspector:** the open row as a field tree. `=` include, `-` exclude,
  `c` copy, `p` add column (nested values by `extend`, columns moved
  first). Clauses are appended to the query under the cursor and run.
- **Status line:** rows, server time, truncation, time range, the current
  diagnostic, cursor position.
- **Palette (Ctrl+K):** tables, fields, hunts (saved and recent), tasks,
  time ranges and actions: copy as CSV or JSON, save hunt, theme, vim.
- Focus: Alt+1 editor, Alt+2 results, Alt+3 inspector, `/` editor,
  `t` tasks.

## Visual system

- Square corners, 1 px rules. No cards, shadows, gradients or badges.
- One neutral ramp (`--bg`, `--bg2`, `--bg3`, `--line`, `--fg`, `--fg2`,
  `--fg3`) and one accent, used only for focus and selection. Red and
  green only for errors and solves. Four syntax colors: keyword, string,
  number, comment.
- Dark and light from the same variables, following
  `prefers-color-scheme` unless set in the palette. Text, including muted
  text, meets 4.5:1 on every surface it sits on.
- Iosevka Term for the query, data and status line; Iosevka Aile for the
  rest. Both are self-hosted subsets (Latin-1 plus punctuation).

## Editor

CodeMirror 6 core packages only. KQL highlighting is a stream parser; the
completion popup is our own, fed by the schema's tables, columns,
functions, aggregates and operators, plus names the query assigns.
Validation runs on the server 450 ms after typing stops and underlines the
reported position. Vim mode is imported only when turned on.

## Budgets

Initial JavaScript 120 KiB gzipped, CSS 12 KiB minified, fonts 80 KiB,
checked by `npm run budget` in CI. Scripts and styles are embedded in the
binary only gzipped.

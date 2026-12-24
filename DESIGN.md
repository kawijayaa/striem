# Design

One screen that looks like a plain enterprise SIEM: quiet, readable, with
room around the data. Features earn their place by how much they speed up a
CTF investigation.

## Layout

- **Header, 56 px:** the icon and the challenge name; a search field in the middle, which opens the palette over itself;
  a green `⚑ Flag` pill once every task is solved; Tasks with `n/m`, which
  opens the task drawer; Settings. The product name shows only in the tab
  title, on the sign-in page and, with the version, in Settings.
- **Task drawer:** when the challenge is complete it opens with a flag
  panel above the tasks: the flag large and selectable, and a focused
  Copy flag button. The pill reopens it.
- **Query toolbar:** Run, the time range, Save (under a name) and Copy link.
- **Rail (Ctrl+B):** tables with row counts (a click writes
  `Table | take 100` without running it), then the current table's
  fields with one-letter types: `s` string, `l` long/int, `r` real,
  `d` datetime, `t` timespan, `b` bool, `{` dynamic, `g` guid. The current
  table follows the query under the cursor. Hovering a field shows `top`,
  which opens a query counting its values over the whole table. Dynamic
  fields expand (the arrow, or →) into their keys, sampled from the first
  50,000 rows with the type of each value; objects expand again. Clicking
  a key inserts its path, as in `Event.EventData.Image`.
- **Editor over results,** with a draggable split (also arrow keys). Blank
  lines separate queries; Ctrl+Enter or Shift+Enter runs the one under the
  cursor, or the selection.
- **Histogram, 44 px:** only when the result has a datetime column.
  Complete results are binned in the browser; cut ones by two extra
  queries (extent, then bins). Dragging across it sets the time range.
- **Results:** virtualized 36 px rows, tabular numbers, datetimes as
  `2026-08-04 08:00:00.000` with trailing zeros dimmed, dynamic values as
  truncated highlighted JSON. Click a header to sort; `s` sorts the active
  column; arrows or `hjkl` move; Enter opens the row; `c` copies a cell.
- **Inspector:** the open row as a field tree. `=` include, `-` exclude,
  `c` copy, `p` add column (nested values by `extend`, columns moved
  first), `v` top values (a new query counting the field's values over
  the last query, without its final `take`). Clauses are appended to the
  query under the cursor and run. Empty fields are hidden unless shown
  (`e`), since merged tables leave most fields null.
- **Status line:** rows, server time, truncation, time range, the current
  diagnostic, cursor position.
- **Palette (Ctrl+K):** tables, fields, queries (saved and recent), tasks,
  time ranges and actions: save query, copy link, theme, vim.
- Focus: Alt+1 editor, Alt+2 results, Alt+3 inspector, `/` editor,
  `t` tasks.

## Visual system

- Room over density: 20 px at the sides of every panel, 34 px controls,
  32 px rows in the rail and the inspector, 36 px in results and menus.
- 1 px rules, 4 px corners on controls, a soft shadow only on floating
  popups (palette, completion). No cards or gradients.
- One neutral ramp (`--bg`, `--bg2`, `--bg3`, `--line`, `--fg`, `--fg2`,
  `--fg3`) and one accent, used only for focus and selection. Red and
  green only for errors and solves. Four syntax colors: keyword, string,
  number, comment.
- Dark and light from the same variables, following
  `prefers-color-scheme` unless set in the palette. Text, including muted
  text, meets 4.5:1 on every surface it sits on.
- The icon, in the header, the tab and on the sign-in page: log lines staggered into
  an S, on whole pixels at 16 px (`web/public/icon.svg`).
- Inter for the interface and the data, with tabular numbers; Iosevka Term
  only in the query editor. Both are self-hosted subsets (Inter's licence
  is in `web/licenses/`).

## Editor

CodeMirror 6 core packages only. KQL highlighting is a stream parser; the
completion popup is our own, fed by the schema's tables, columns,
functions, aggregates and operators, plus names the query assigns. After
a dynamic column, `.` completes the keys at that path (`Event.EventData.`
offers `Image`, `CommandLine`, …), most common first. They come from a
background query over the table's first 50,000 rows, cached for the
session; keys that are not plain names are inserted as `['#attributes']`.
Validation runs on the server 450 ms after typing stops and underlines the
reported position. Vim mode is imported only when turned on.

## Budgets

Initial JavaScript 120 KiB gzipped and fonts 80 KiB,
checked by `npm run budget` in CI. Scripts and styles are embedded in the
binary only gzipped.

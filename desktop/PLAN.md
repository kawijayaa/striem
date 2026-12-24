# Striem Desktop

**Goal:** drop a log file onto a window and query it with KQL. No manifest, server setup or network.
**Location:** this plan lives at `desktop/PLAN.md` in the Striem repo, next to the code it describes.

## Decisions to confirm
- **Code goes in the Striem repo** (`/home/oka/Projects/striem`), as a nested Go module `github.com/kawijayaa/striem/desktop`. The engine is under `internal/`, so an unrelated module can't import it, and nesting keeps GUI dependencies out of the server.
- **Shell: Wails**, which is Go plus the system webview. Use v3 if its official releases page shows a stable tag, otherwise v2; pin the version. Sources disagreed on v3's status.
- **Linux first, then Windows, then macOS.** The server already cross-compiles for all three, but has only been compiled, not run, on the last two.
- **No tasks or flags in v1.** Opening a challenge manifest can come later.

## What the code needs
- `deploy.Load` needs a manifest and rejects files outside its folder. Add a loader for explicit file paths that shares its import and cache code. Keep the manifest rule intact.
- Loading takes a lock on the data directory, so adding a file to an open workspace would block on our own lock. Let a workspace keep its lock across reloads.
- Swap deployments with `SetDeployment`, and close the old worker pool only after its queries finish.
- `worker.Command` restarts the current executable with `worker`. The desktop binary must handle that argument before any GUI code runs.
- Windows reads whole segments into memory (`mmap_other.go`) and has no directory lock. Add both. Memory limits are also Linux-only.
- Turn off the per-client result budget. Embed time zone data.
- Saved hunts use `localStorage`, which is tied to the page's origin. Keep the origin fixed, or store hunts in the workspace.

## Phases (stop for review after each)
1. **Prove the shell:** a Wails window shows the existing interface and runs a query on a sample file through `api.Server`. Check POST bodies, the same-origin check, CSP and worker start-up. If the webview's custom scheme fails, use a random loopback port with an access key, and move hunts out of `localStorage`.
2. **Open files:** drag and drop, a file picker and `striem-desktop file.evtx`. Detect the format, suggest a table name and timestamp field, and show a preview to correct them. Use native file paths; never upload through the page.
3. **Workspaces:** add or remove files, show import progress, cancel, and reopen recent work from the cache. Name damaged records and let the user skip them.
4. **Desktop polish:** export results to CSV and JSON, file associations, one running instance, and an empty first screen that says "Drop a log file".
5. **Release:** AppImage and Windows installer from CI, then macOS. Code signing needs the owner's accounts, so ask first.

## Done when
- A fresh Linux machine opens EVTX, Zeek, CSV and JSON files and queries each without a config file.
- Bad files give a clear error and leave the open workspace working. Original logs are never changed.
- Closing the app leaves no worker processes. It makes no outside network requests.
- Existing Go and Playwright tests still pass, with new tests for the loader, reloads and format guesses.

## Rules for the agent
- Read `README.md`, `DESIGN.md` and `SECURITY.md` first. Reuse the current interface; don't redesign it.
- Work on a branch. Leave the untracked `docker-compose.yml` alone. Don't push, publish or install system packages without asking.
- The repo has no top-level licence file. Ask the owner to choose one before any public release.

Wails references: [releases](https://github.com/wailsapp/wails/releases), [v2 file drop](https://wails.io/docs/reference/runtime/draganddrop), [v3 file drop](https://v3.wails.io/features/drag-and-drop/files/)

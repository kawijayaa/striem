# Product

## Users

CTF players hunting through prepared telemetry to answer a challenge's
tasks, usually under time pressure and often as a team sharing one
deployment. Operators prepare the datasets and questions ahead of time;
they never manage data through the player interface.

## Purpose

Striem is a keyboard-first workspace for KQL over prepared security
evidence. A player should get from a task to a defensible answer without
leaving one screen: query, look at the rows, pivot on a value, narrow the
time range, submit.

## What it does

- Runs a large KQL subset directly over memory-mapped column segments:
  Tier 1 and Tier 2 of `docs/V2_PLAN.md`.
- Loads NDJSON, JSON arrays, CSV, Windows EVTX and gzip variants named in
  a deployment manifest, cached by content hash.
- Tracks task progress for the whole deployment, with an escalating
  cooldown after wrong answers, and reveals the flag when every task is
  solved.

## Limits players see

- Queries stop after 5 seconds, at 32 KiB of source, and at a memory
  budget; the message says which limit was hit and how to stay under it.
- Results show the first 1,000 rows (or 32 MiB) and say when they are cut.
- Desktop only. No accounts; an optional access key admits a team.
- The browser keeps the editor text, recent and saved hunts, the time
  range and settings in local storage. Never answers or the flag.

## Not in v2

The native Kusto proxy and console, `declare query_parameters`,
hll/tdigest sketches, `reduce`, `sliding_window_counts`, management
commands other than `.show tables`, and the mobile layout.

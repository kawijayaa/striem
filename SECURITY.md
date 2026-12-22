# Security

## Reporting

Report a vulnerability privately through GitHub: the repository's Security
tab, then "Report a vulnerability". Please do not open a public issue for it.
Fixes go into the latest release only.

## What Striem defends

A deployment serves one team. Everyone with its access key is trusted to see
the whole workspace, but not to:

- read the flag or the accepted answers before solving the questions;
- take the server down, or keep teammates from querying;
- reach files, the network or other deployments through a query;
- run script in a teammate's browser through a record or a link.

Queries run in separate worker processes with a memory limit and a deadline.
A worker is told only where the imported segments are: the flag, the answers
and the access key stay in the server process.

## What it leaves to the operator

- **HTTPS.** Striem serves plain HTTP; put a reverse proxy in front.
- **Separate deployments per team.** One shared key means no record of who in
  the team did what, and no isolation between teams sharing a deployment.
- **Datasets.** They are the operator's own files. Parsers check them, but
  take evidence from strangers only with the container limits in the README.
- **Revoking access.** Change `STRIEM_ACCESS_KEY` and restart; every session
  ends.

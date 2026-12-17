# Security policy

Wastegate signs in to Azure, holds credentials in memory, and can change and delete data, so security reports matter and get priority.

## Supported versions

Security fixes go into the latest release. The installer always takes the latest one: run it again to update.

## Reporting a vulnerability

Please report it privately, not in a public issue: use **[Report a vulnerability](https://github.com/DaanvS151/wastegate/security/advisories/new)** on this repository's Security tab. Include what you found, how to reproduce it, and what an attacker could do with it.

You'll get a reply as soon as possible. Once the issue is confirmed, a fix is released as soon as it's ready, and the advisory credits you unless you'd rather it didn't.

## What's in scope

- **The local server.** It listens on 127.0.0.1 only, and every request needs the per-launch token (an HttpOnly, SameSite=Strict cookie). Requests with a foreign `Host` or `Origin` are refused, against DNS rebinding and cross-site requests. A way around any of this is a vulnerability.
- **Credentials.** Keys, SAS tokens, connection strings, client secrets and Entra ID tokens must stay in memory and never reach disk, logs, saved scans, reports or the action log.
- **Changes to Azure.** Anything that changes or deletes data without the confirmation the interface shows, acts beyond what it listed, goes unrecorded in the action log, or gets past read-only mode (`--read-only`).
- **Downloads and reports.** Writing outside the chosen folder, whatever the blob names contain; script injection through blob names, metadata or file contents in the app or an HTML report.
- **The installer.** `install.ps1` must change nothing unless every download matches the release's `SHA256SUMS`.

Out of scope: what Azure itself allows a signed-in identity to do, and findings that need an attacker already running code as you on your machine.

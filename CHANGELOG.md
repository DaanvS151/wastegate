# Changelog

Notable changes to Wastegate, newest first. Versions follow [semantic versioning](https://semver.org); the format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## 0.7.0 - 2026-12-18

Safer changes and whole answers: every change is recorded before it's made, deletes keep to what was reviewed, a read-only mode, and a partial answer from Azure is never taken for a whole one.

### Added
- **Read-only mode:** `--read-only`, or `WASTEGATE_READ_ONLY=1`, starts the app able to look but not touch, whatever the sign-in's role allows. The server refuses every change, the header says **Read-only**, and no change is offered.
- [Privacy](docs/privacy.md): what stays on your PC, what goes to Microsoft, what a report holds, and how to remove it all.
- A [sample report](docs/sample-report.html) of the made-up company, and a **download** link in the README.
- Releases carry a signed build provenance for each file: `gh attestation verify Wastegate.exe --repo DaanvS151/wastegate`. The install docs show how to install one fixed version.
- Fuzz tests for the parsers of what comes from outside: List Blobs responses, Parquet footers and pages, and Delta logs.

### Changed
- A change starts only if the action log can record it, each change is written as it's made, a job stops if the log can no longer be written, and a job shows as ended only once its record is complete.
- An undo that failed or stopped part-way can be run again: what it already put back counts as done.
- Deletes remove only what was reviewed: a blob added or changed since the scan stays, and the job names it. A Data Lake folder holding one is deleted blob by blob instead of whole, and a container holding one isn't deleted.
- Only the page's own scripts run: each page gets a fresh nonce, and saved reports carry the same policy, with no network access.
- Savings say what they assume ("at the last 30 days' reads") instead of "at least".
- The benchmarks in [How it works](docs/how-it-works.md) say which were simulated and which were measured on real data.
- GitHub Actions are pinned to commits.
- History keeps older actions for up to a year while they can still be undone, beyond the newest 2,000; before, anything past 2,000 lost its undo. The guide says how safe the record is: on disk every 2 seconds and when an action ends.

### Fixed
- Billed costs read only the first page of a Cost Management answer. Every page is now read, and if any fails no total is shown. Next-page links are followed only on the service that gave them.
- A List Blobs response that ended early, before its closing tag, was read as a shorter list. It now fails and is asked again.
- A download resumed after a broken connection could join two versions of a blob that changed in between. It now resumes only the same blob and fails otherwise.
- A power cut while the action log was being compacted could leave it empty: the new file is now on disk before it replaces the old one.
- An edit was saved before its action-log record was begun, so with the log unwritable it was made unrecorded. The record now comes first, as for every other change.
- An upload under 8 MiB whose connection broke part-way was stored as a shorter file. It now fails.
- A zip download left out folders that couldn't be listed, put a short error text in place of a blob that couldn't be read, and ended a zip that failed part-way as if it were complete. A zip now holds everything asked for, or the download fails and the browser says so.
- Downloading to a folder wrote blobs whose names differ only by case (or two selected files of the same name) to the same file. Each now gets a file of its own.
- Reading a Delta log or previewing a file failed when the connection broke mid-read; it's now tried again.
- Malformed Parquet files could crash the app or keep it busy for minutes: footers with impossible sizes or schemas, negative page sizes and dictionary indexes, and oversized delta blocks are now refused as malformed.
- A malformed Content-MD5 in a listing could crash a scan.
- Uninstalling removed the whole install folder, including a portable `wastegate.json` and its data kept there; it now removes only Wastegate's own files, and the folder only when nothing else is in it.

## 0.6.0 - 2026-12-17

The first release as a public open-source project.

### Added
- Every release's Windows build is run as it ships before it's published: its version, its reports, and the app with its page in a real browser.

### Changed
- Releases are for Windows only, for now. Earlier releases also had Linux and macOS builds that hadn't been tested on those systems; Linux and macOS support is planned.
- The repository is restructured: a thin `wastegate` command, the application in `internal/app`, the interface in `web/`, and the listing parser, Parquet reader and rate limiter as packages of their own. `go install github.com/DaanvS151/wastegate@latest` now works.
- The documentation moved from one long README into `docs/`, with new screenshots of a made-up company.
- CI checks every pull request on Windows and Linux: formatting, vet, staticcheck, govulncheck, every test with the interface tests required, and the race detector.
- Releases check that the tag matches the app's version, and carry their changelog section as release notes.

### Fixed
- Opening an account's or folder's properties could, rarely, crash the app: requests answering at the same time wrote to one map.
- While accounts are listed in several directories, a slower report could briefly replace a newer list.
- Closing a file's preview while its save was still on its way asked whether to discard the changes being saved.

### Security
- Built with Go 1.27.5, which fixes six standard-library vulnerabilities in `net/http`, `mime/multipart` and `encoding/json`.

## 0.5.13 - 2026-12-15

### Added
- Savings net of reads: Hot data is aged by last read where last access tracking is on, and the account's reads are charged at worst where it isn't. Accounts where reads could cost more than moving saves say **unclear**.
- Lifecycle rules by last access, moving data read again back to Hot; the rule preview charges reads too.
- The Overview shows what each account could save, with **Fix…** to open the rule, ready to preview.
- History shows what a change did: the account's list price before and after, from Azure Monitor.

## 0.5.12 - 2026-12-15

### Added
- **Overview:** every storage account at a glance, without scanning: what's stored, its list price, 30-day growth, and where to look first.

## 0.5.11 - 2026-12-15

### Added
- What changed counts tier moves (Hot → Cool and so on) apart from modified blobs.
- Interface tests for the editor and the lifecycle builder; releases require the browser tests to run.

### Fixed
- History could stop working after opening Insights.

## 0.5.10 - 2026-12-15

### Added
- Public containers (anonymous, read-only), SAS URLs scoped to a folder, and scans that go on past containers that refuse access.

## 0.5.9 - 2026-12-15

### Fixed
- A sign-in with no Storage Blob Data role, but a role that can read the account keys, now reads and changes data with the account key, as the Azure portal does.
- What changed points at each change once, never at a folder and its sub-folders both.

## 0.5.8 - 2026-12-15

### Added
- History and undo for every change: tier changes, deletes, uploads, edits and lifecycle rules, recorded blob by blob.
- The About panel, the MIT licence and third-party notices.
- Interface tests in a real browser.

### Fixed
- OneLake: Fabric's virtual Iceberg metadata is no longer counted as table data.

## 0.5.7 - 2026-12-15

### Fixed
- A cool-down tier change moved every blob in the folder instead of only its old Hot blobs.
- Insights figures checked against real accounts, and corrected where they differed.

## 0.5.6 - 2026-12-14

### Changed
- Tier colours that say which tier without a legend.

## 0.5.5 - 2026-12-14

### Added
- Storage accounts and Fabric workspaces in every directory you belong to, each reached with its own directory's token.

## 0.5.4 - 2026-12-14

### Changed
- Azure Monitor answers are kept for an hour, and Cost Management is asked sparingly.

## 0.5.3 - 2026-12-14

### Fixed
- Fixes from a full test pass.

## 0.5.2 - 2026-12-14

### Fixed
- The build finds the MSVC tools under Program Files too.

## 0.5.1 - 2026-12-14

### Fixed
- Signing in through the Azure CLI never opens a console window.

## 0.5.0 - 2026-12-12

The first public release: scanning, exploring and managing Azure Storage, Microsoft Fabric OneLake, Insights, the one-line installer, and releases from version tags.

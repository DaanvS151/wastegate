# Changelog

Notable changes to Wastegate, newest first. Versions follow [semantic versioning](https://semver.org); the format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## Unreleased

## 0.6.0 - 2026-12-17

The first release as a public open-source project.

### Added
- A one-line installer for macOS and Linux, `install.sh`, which checks the download against `SHA256SUMS` like the Windows one.
- Every release file is run on its own operating system before it's published (Linux, macOS on Apple silicon and on Intel through Rosetta, Windows): version, reports, and the app with its page in a real browser.
- Installation and file locations for macOS and Linux in the docs.

### Changed
- The repository is restructured: a thin `wastegate` command, the application in `internal/app`, the interface in `web/`, and the listing parser, Parquet reader and rate limiter as packages of their own. `go install github.com/DaanvS151/wastegate@latest` now works.
- The documentation moved from one long README into `docs/`, with new screenshots of a made-up company.
- CI checks every pull request on Windows, Linux and macOS: formatting, vet, staticcheck, govulncheck, every test with the interface tests required, and the race detector.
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

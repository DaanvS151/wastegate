# Changelog

Notable changes to Wastegate, newest first. Versions follow [semantic versioning](https://semver.org); the format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## 0.7.1 - 2026-12-18

One fix, for deleting a file right after uploading it.

### Fixed
- Deleting a file right after uploading it could leave it in place as "changed since the scan". The time a folder was listed again is now taken from Azure's own clock, not converted from this PC's, which could be a second off.

## 0.7.0 - 2026-12-18

Changes to Azure are safer, and Wastegate no longer treats a partial answer from Azure as a complete one. This release also adds a read-only mode.

### Added
- **Read-only mode.** Start with `--read-only` (or set `WASTEGATE_READ_ONLY=1`) to browse without being able to change anything, whatever your Azure role allows. The header shows **Read-only**, and the server refuses every change.
- A [privacy page](docs/privacy.md): what Wastegate keeps on your PC, what it sends to Microsoft, what a saved report contains, and how to remove all of it.
- A [sample report](docs/sample-report.html) built from made-up data. Download it and open it in a browser to see what a report looks like.
- A download link in the README.
- Signed build provenance for every release file. Check a download with `gh attestation verify Wastegate.exe --repo DaanvS151/wastegate`. The install guide also shows how to install a specific version.

### Changed
- Every change is recorded in the action log before it's made. If the log can't be written, the change doesn't start, and a job that loses its log part-way stops.
- An undo that failed or stopped part-way can be run again. It skips what the first attempt already restored.
- Deletes remove only what you reviewed. Blobs added or changed after the scan are left alone, and the job names them. A Data Lake folder holding such a blob is deleted blob by blob, and a container holding one isn't deleted.
- History keeps actions beyond the newest 2,000 for up to a year, as long as they can still be undone. Before, anything past 2,000 lost its undo. The guide now says how safe the log is: it's written to disk every 2 seconds and when an action ends.
- Savings estimates say what they assume ("at the last 30 days' reads") instead of "at least".
- The app's page runs only its own scripts, enforced by a Content-Security-Policy with a new nonce for every page. Saved reports carry the same policy and can't make network requests.
- The benchmarks in [How it works](docs/how-it-works.md) say which were simulated and which were measured on real data.

### Fixed
- Billed costs used only the first page of a Cost Management response. All pages are now read, and if any page fails, no total is shown.
- A blob listing cut off before its end was accepted as a shorter list. It's now rejected and requested again.
- A resumed download could combine two versions of a blob that changed in between. It now resumes only if the blob is unchanged, and fails otherwise.
- An edit was saved before its action-log entry was created, so it could happen without a record. The entry now comes first.
- An upload under 8 MiB whose connection dropped part-way was saved as a shorter file. It now fails.
- A zip download could leave out folders that couldn't be listed, hold an error message in place of a blob that couldn't be read, or stop early and still look complete. A zip now holds everything requested, or the download fails.
- Blobs whose names differ only in case, such as `Report.csv` and `report.csv`, or two selected files with the same name, were downloaded to the same file. Each now gets its own, for example `report (2).csv`.
- Reading a Delta log or previewing a file failed when the connection dropped mid-read. It now retries.
- A power cut while the action log was being compacted could leave it empty. The new file is now on disk before it replaces the old one.
- Malformed Parquet files could crash the app or keep it busy for minutes. They're now rejected as malformed.
- A malformed Content-MD5 value in a blob listing could crash a scan.
- Uninstalling deleted the whole install folder, including a portable `wastegate.json` and its data. It now removes only Wastegate's own files, and the folder only if nothing else is in it.

### For contributors
- Fuzz tests for the parsers that read data from outside: List Blobs responses, Parquet footers and pages, and Delta logs.
- `WASTEGATE_FAKE_HOSTILE=1` runs the tests against a stand-in Blob service that sends tiny pages, refused or cut-off responses, and broken downloads. CI runs it on Linux.
- GitHub Actions are pinned to commit SHAs.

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

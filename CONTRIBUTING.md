# Contributing to Wastegate

Thanks for helping. Bug reports, ideas and pull requests are all welcome. For anything bigger than a small fix, open an issue first so we can agree on the approach before you spend time on it. Report security issues privately, as [SECURITY.md](SECURITY.md) describes, not in a public issue.

## Getting started

You need [Go](https://go.dev/dl/) (the version in `go.mod`, or later) and, for the interface tests, Chrome or Edge. No Azure account is needed: the tests run against fake Azure services.

```sh
git clone https://github.com/DaanvS151/wastegate
cd wastegate
go run .            # the app, from source
go test ./...       # every test
```

## How the code is laid out

Wastegate is one Go module with no build step for its interface. The app has two direct dependencies, the Azure SDK's `azcore` and `azidentity`; everything else (the Blob REST client, the listing and Parquet readers, the interface) is in this repository. The tests also use the Azure Blob SDK, to cross-check request signatures, and chromedp, to drive a browser; neither is in the binary.

| Path | What it holds |
|---|---|
| `main.go` | the `wastegate` command: embeds the licence texts and calls `app.Main` |
| `internal/app/` | the application (below) |
| `internal/listing/` | the streaming parser for List Blobs responses |
| `internal/parquet/` | Parquet footer summaries and column decoding, standard library only |
| `internal/limiter/` | adaptive request concurrency, as an Azure SDK pipeline policy |
| `web/` | the interface: `index.html`, `app.css` and `app.js`, embedded into the binary |
| `docs/` | user documentation and screenshots |
| `winres/`, `rsrc_windows_amd64.syso` | the Windows icon, version info and manifest |
| `build.ps1` | the release build: every platform, and `SHA256SUMS` |
| `install.ps1` | the one-line Windows installer |

Inside `internal/app`:

| Files | What they hold |
|---|---|
| `cli.go`, `console_*.go` | the command line, the app window, report mode |
| `server.go`, `connect.go`, `settings.go` | the local web server and its security guard, connecting and scanning, settings |
| `credentials.go`, `accounts.go`, `directories.go`, `keyfallback.go` | sign-in, the account list, every directory of a sign-in, the account-key fallback |
| `arm.go`, `prices.go`, `costs.go`, `traffic.go`, `monitorcache.go` | Resource Manager and Azure Monitor, list prices, billed costs, traffic |
| `storage.go`, `fabric.go` | the Blob and Data Lake REST client; Microsoft Fabric and OneLake |
| `scan.go`, `index.go`, `persist.go` | the scanner, the on-disk blob index, saved scans |
| `ops.go`, `edit.go`, `upload.go`, `preview.go`, `preview_parquet.go` | downloads, tier changes and deletes; editing; uploads; previews |
| `actions.go` | the action log, History and undo |
| `estate.go`, `compare.go`, `diagnostics.go`, `lifecycle.go` | the Overview and savings, what changed, data health, lifecycle rules |
| `delta.go`, `deltalog.go`, `drift.go`, `compress.go` | Delta tables and their logs, schema drift, compression savings |
| `report.go`, `about.go` | the page and the HTML report, the About panel |

## Building

```powershell
.\build.ps1            # dist\Wastegate.exe, dist\wastegate-cli.exe and a zip
.\build.ps1 -All       # also macOS (Apple silicon, Intel) and Linux, not released yet
.\build.ps1 -Version 1.2.3
```

`build.ps1` embeds the icon, version info and a manifest (with long paths, for deep blob downloads) using `rc.exe` from the Windows SDK and `cvtres.exe` from the MSVC build tools. Without those it still builds, with the committed `rsrc_windows_amd64.syso`. Plain `go build .` works on every platform.

## Testing

```sh
go test ./...
```

The tests run against a fake Blob service, a fake Data Lake listing, a fake Resource Manager and Azure Monitor, and a fake Fabric API. They cover scanning (paging, odd names, failed folders, dropped connections, stalled pages, throttling, permission errors), every sign-in path, the app end to end, hidden data, saved scans and what changed, previews, editing and uploads, lifecycle rules, Delta logs and Parquet decoding, OneLake, savings net of reads, and History and undo for every kind of change.

**The interface itself** is tested in a headless Chrome or Edge that drives the real page against the fakes, and checks what reached the fake Azure, not just what the page shows. These tests skip when no browser is found (`WASTEGATE_BROWSER` points at one), unless `WASTEGATE_REQUIRE_BROWSER` is set, as in CI, where a missing browser fails them.

Write actions are also checked against real Azure on throwaway accounts before releases that change them.

```powershell
$env:WASTEGATE_PERF = 1; go test -run Speed -v ./internal/app   # million-blob speed test
go test -run XXX -bench . -benchmem ./internal/listing          # parser benchmark
```

**A misbehaving Blob service:** `WASTEGATE_FAKE_HOSTILE=1 go test ./internal/app` runs the same tests against a stand-in service with tiny list pages, list answers refused or cut short, and reads that break off halfway. Every test must pass the same: a partial answer never passes for a whole one. CI runs it on Linux.

**Fuzz tests** feed the parsers of what comes from outside (List Blobs responses, Parquet footers and pages, Delta logs) arbitrary bytes. `go test` runs their seeds and every input that once failed (`testdata/fuzz`); to search for more, run one target at a time:

```sh
go test -run '^$' -fuzz '^FuzzParse$' -fuzztime 2m ./internal/listing
go test -run '^$' -fuzz '^FuzzFooter$' -fuzztime 2m ./internal/parquet     # also FuzzDecode
go test -run '^$' -fuzz '^FuzzDeltaLog$' -fuzztime 2m ./internal/app
```

## Before you open a pull request

CI runs these on every pull request, on Windows and Linux:

```sh
gofmt -l .                                                 # prints nothing
go vet ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
node --check web/app.js
go test ./...
```

Please also:
- add or update tests for what you change, the interface tests included when the page changes;
- keep interface text plain and specific: say what happens and what it costs, and mark every figure as measured, billed or an estimate;
- keep changes to Azure confirmed, recorded in the action log, and undoable where Azure allows;
- update the docs when behaviour changes, and add a line to `CHANGELOG.md` under Unreleased.

### Screenshots

The images in `docs/images` are rendered from a made-up company by a test:

```powershell
$env:WASTEGATE_SCREENSHOTS = 1; go test -run TestScreenshots ./internal/app       # dark
$env:WASTEGATE_SCREENSHOTS = "light"; go test -run TestScreenshots ./internal/app # light
$env:WASTEGATE_SAMPLE_REPORT = 1; go test -run TestSampleReport ./internal/app    # docs/sample-report.html
```

### Third-party notices

`THIRD_PARTY_NOTICES.txt` holds the licence of every module linked into Wastegate, and `TestThirdPartyNotices` keeps it complete. After changing dependencies, rewrite it:

```powershell
$env:WASTEGATE_UPDATE_NOTICES = 1; go test -run TestThirdPartyNotices ./internal/app
```

## Releasing

Update the version in `main.go` and `build.ps1`, move the Unreleased notes in `CHANGELOG.md` under the new version, and push a tag:

```sh
git tag v1.2.3
git push origin v1.2.3
```

The release workflow checks that `main.go` has the tag's version and `CHANGELOG.md` has notes for it, runs every test with the browser required, builds the Windows files with `build.ps1`, runs `wastegate-cli.exe` as it ships (`TestShippedBinary`), and publishes the release with that version's changelog section as its notes, and `SHA256SUMS`, which `install.ps1` checks every download against.

## Ideas

- **Linux and macOS releases.** The code is portable: the tests pass on Linux, and `TestShippedBinary` has passed with the Linux build and both macOS builds (Apple silicon, and Intel through Rosetta) on GitHub's runners. What's missing is a release pipeline for them, an installer (a `curl | sh` one, checked against `SHA256SUMS`, is in the history at commit `fb9d11b`), and testing on real machines.

- **VACUUM runner.** From each Delta table's log, Wastegate already knows which files no version within the retention period uses. A runner could write the exact `VACUUM` command for each table (for Spark, Databricks or Fabric), or remove those files itself after a listed preview and a typed confirmation. It needs the same safeguards as other deletes, since removed table files can't come back once soft delete has expired.

## Licence

By contributing, you agree that your contributions are licensed under the [MIT licence](LICENSE).

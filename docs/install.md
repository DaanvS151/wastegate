# Installing and running

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md) · [Privacy](privacy.md)

## Install

Wastegate runs on Windows 10 and 11 (x64). Paste this into PowerShell:

```powershell
irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex
```

Or press Win+R and run `powershell -c "irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex"`.

What the command does:
- downloads `Wastegate.exe` and `wastegate-cli.exe` from the latest release into `%LOCALAPPDATA%\Programs\Wastegate`, with no admin rights needed;
- checks both against the release's published SHA-256, and changes nothing if either doesn't match;
- adds Start menu and desktop shortcuts, and puts `wastegate-cli` on your PATH;
- starts Wastegate.

To **update**, run the same command again, even while Wastegate is open. To **remove** it:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1))) -Uninstall
```

**Why a command and not a download:** Windows marks files a browser downloads, and SmartScreen warns about marked programs that aren't code-signed. PowerShell doesn't mark the files it downloads, so nothing warns. If you downloaded `Wastegate.exe` with a browser anyway, run `Unblock-File .\Wastegate.exe` (or Properties → Unblock) before the first start.

For scripted installs, these environment variables set options. With the `[scriptblock]` form above, the parameters `-Source`, `-InstallDir`, `-NoShortcuts`, `-NoPath` and `-NoLaunch` do the same.

| Variable | Effect |
|---|---|
| `WASTEGATE_SOURCE` | download from another location holding `Wastegate.exe`, `wastegate-cli.exe` and `SHA256SUMS` |
| `WASTEGATE_INSTALL_DIR` | install somewhere else |
| `WASTEGATE_NO_SHORTCUTS`, `WASTEGATE_NO_PATH`, `WASTEGATE_NO_LAUNCH` | skip the shortcuts, the PATH entry, or starting Wastegate |

The command needs this repository's `install.ps1` and its latest release to be public.

**A fixed version:** to install exactly one release, take the installer from that release's tag and the files from that release:

```powershell
$env:WASTEGATE_SOURCE = 'https://github.com/DaanvS151/wastegate/releases/download/v0.7.1'
irm https://raw.githubusercontent.com/DaanvS151/wastegate/v0.7.1/install.ps1 | iex
```

**Checking a download:** every release lists the SHA-256 of its files in `SHA256SUMS`. Releases after 0.6.0 also carry a signed build provenance, which shows the files were built from this repository by its release workflow:

```powershell
gh attestation verify .\Wastegate.exe --repo DaanvS151/wastegate
```

### Linux and macOS

Planned, not released yet. Wastegate is written to be portable and its tests already run on Linux, but Linux and macOS need their own release builds, an installer, and testing on real machines first. Developers can build it from source in the meantime (see [CONTRIBUTING.md](../CONTRIBUTING.md)).

## Run it

`Wastegate.exe` is portable: one ~11 MB file, nothing else to install and no runtime. Put it anywhere, for example on the desktop or a USB stick, and double-click it, or start it from the Start menu. It runs a small local server on `127.0.0.1` and opens in a chromeless Edge window (every Windows 10/11 PC has Edge), so it looks and behaves like a desktop app. Close the window and Wastegate quits about 20 seconds later. It never opens a console window, not even when it signs in through the Azure CLI, Azure Developer CLI or Azure PowerShell, which run console commands to get tokens.

If you're signed in with `az login`, the account picker opens straight away with every storage account in every subscription you can see. Otherwise pick a sign-in method on the start screen.

From a terminal:

```powershell
Wastegate.exe mystorageacct                    # open and scan right away
Wastegate.exe mystorageacct/backups/sql        # one container or folder
wastegate-cli.exe report mystorageacct -o x.html   # no window: write a self-contained report
wastegate-cli.exe report --sas "https://acct.blob.core.windows.net/?sv=..." -o x.html   # a SAS URL names the account
```

`Wastegate.exe` is a windowed app, so a terminal doesn't wait for it. For scripts, use `wastegate-cli.exe`: the same program as a console app.

### Where it keeps things

- Settings and recent connections: `%APPDATA%\Wastegate\config.json`. Never secrets.
- The action log, every change made to Azure (Activity › History): `%APPDATA%\Wastegate\actions`.
- Saved scans: `%LOCALAPPDATA%\Wastegate\scans`.
- Each open scan's blob index: `%TEMP%\Wastegate`. Left-over index files are removed after 3 days.
- **Fully portable:** to keep settings and scans next to the exe instead, create an empty `wastegate.json` beside it. Scans then go to `wastegate-scans` and the action log to `wastegate-actions` in the same folder.

## Options

| Option | Default | |
|---|---|---|
| `-j` | 128 | folders listed in parallel (at most; fewer when Azure throttles) |
| `--include` | | also count `versions`, `snapshots`, `deleted` (or `all`) |
| `--top-files` | 1000 | biggest blobs kept by name per folder in the tree |
| `--max-nodes` | 250000 | most items sent to the treemap |
| `--port` | any free | app: port on 127.0.0.1 |
| `--browser` | | app: open a normal browser tab instead of an app window |
| `--no-open` | | don't open a window |
| `--read-only` | | app: change nothing in Azure, whatever the sign-in allows; also `WASTEGATE_READ_ONLY=1` |
| `-o` | | report: `.html` or `.json` file |
| `--version` | | print the version |

Sign-in options are in [Sign-in and permissions](sign-in.md).

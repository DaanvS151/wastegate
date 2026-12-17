# Installing and running

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md)

## Install

Wastegate is one portable file per platform: Windows x64, macOS (Apple silicon and Intel) and Linux x64. The installers below fetch the latest release, check it against the release's `SHA256SUMS`, and change nothing if it doesn't match.

### Windows

Paste this into PowerShell:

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

### macOS and Linux

Paste this into a terminal:

```sh
curl -fsSL https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.sh | sh
```

It downloads the build for your machine (`wastegate-macos-arm64`, `wastegate-macos-x64` or `wastegate-linux-x64`), checks it against `SHA256SUMS`, and installs it as `~/.local/bin/wastegate`, with no admin rights needed. Then run `wastegate`. To **update**, run the same command again. To **remove** it:

```sh
curl -fsSL https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.sh | WASTEGATE_UNINSTALL=1 sh
```

| Variable | Effect |
|---|---|
| `WASTEGATE_SOURCE` | download from another location (a URL or a folder) holding the builds and `SHA256SUMS` |
| `WASTEGATE_INSTALL_DIR` | install somewhere else than `~/.local/bin` |
| `WASTEGATE_UNINSTALL=1` | remove it |

**Downloading by hand** works too: get your build and `SHA256SUMS` from the [latest release](https://github.com/DaanvS151/wastegate/releases/latest), check it with `grep wastegate-macos-arm64 SHA256SUMS | shasum -a 256 -c` (macOS; the same with your file's name) or `grep wastegate-linux-x64 SHA256SUMS | sha256sum -c` (Linux), then `chmod +x` it and run it. On macOS, a file downloaded with a browser is quarantined, and macOS refuses it the first time because it can't verify the developer: open **System Settings → Privacy & Security**, choose **Open Anyway** for it, and run it again. Or clear the quarantine first with `xattr -d com.apple.quarantine wastegate-macos-arm64`. Files fetched with curl, as the installer does, aren't quarantined.

### With Go

```sh
go install github.com/DaanvS151/wastegate@latest
```

This builds `wastegate` from source (Go 1.27 or later) into your Go bin folder.

The installers and `go install` need this repository and its latest release to be public.

## Run it

Wastegate is portable: one ~11 MB file, nothing else to install and no runtime. It runs a small local server on `127.0.0.1` and opens its interface in a window:
- **Windows:** double-click `Wastegate.exe`, or start it from the Start menu. It opens in a chromeless Edge window (every Windows 10/11 PC has Edge), so it looks and behaves like a desktop app. It never opens a console window, not even when it signs in through the Azure CLI, Azure Developer CLI or Azure PowerShell, which run console commands to get tokens.
- **macOS and Linux:** run `wastegate` in a terminal. It opens in an app window of Microsoft Edge or Google Chrome when one is installed, otherwise in your default browser. The terminal also shows the address, to open by hand on a machine without a browser.

Close the window and Wastegate quits about 20 seconds later; in a terminal, Ctrl+C quits it at once. If you're signed in with `az login`, the account picker opens straight away with every storage account in every subscription you can see. Otherwise pick a sign-in method on the start screen.

From a terminal (on Windows, `Wastegate.exe` or `wastegate-cli.exe` instead of `wastegate`):

```sh
wastegate mystorageacct                        # open and scan right away
wastegate mystorageacct/backups/sql            # one container or folder
wastegate report mystorageacct -o x.html       # no window: write a self-contained report
wastegate report --sas "https://acct.blob.core.windows.net/?sv=..." -o x.html   # a SAS URL names the account
```

On Windows, `Wastegate.exe` is a windowed app, so a terminal doesn't wait for it. For scripts, use `wastegate-cli.exe`: the same program as a console app.

### Where it keeps things

| | Windows | macOS | Linux |
|---|---|---|---|
| Settings and recent connections (never secrets) | `%APPDATA%\Wastegate\config.json` | `~/Library/Application Support/Wastegate/config.json` | `~/.config/Wastegate/config.json` |
| The action log: every change made to Azure (Activity › History) | `%APPDATA%\Wastegate\actions` | `~/Library/Application Support/Wastegate/actions` | `~/.config/Wastegate/actions` |
| Saved scans | `%LOCALAPPDATA%\Wastegate\scans` | `~/Library/Caches/Wastegate/scans` | `~/.cache/Wastegate/scans` |
| Each open scan's blob index (left-over files go after 3 days) | `%TEMP%\Wastegate` | `$TMPDIR/Wastegate` | `/tmp/Wastegate` |

On Linux, `XDG_CONFIG_HOME` and `XDG_CACHE_HOME` move the first three when set.

**Fully portable:** to keep settings and scans next to the program instead, create an empty `wastegate.json` beside it. Scans then go to `wastegate-scans` and the action log to `wastegate-actions` in the same folder.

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
| `-o` | | report: `.html` or `.json` file |
| `--version` | | print the version |

Sign-in options are in [Sign-in and permissions](sign-in.md).

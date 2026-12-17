# Wastegate

[![CI](https://github.com/DaanvS151/wastegate/actions/workflows/ci.yml/badge.svg)](https://github.com/DaanvS151/wastegate/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/DaanvS151/wastegate)](https://github.com/DaanvS151/wastegate/releases/latest)
[![Go](https://img.shields.io/github/go-mod/go-version/DaanvS151/wastegate)](go.mod)
[![Licence: MIT](https://img.shields.io/badge/licence-MIT-blue)](LICENSE)

**Vent the excess.** Explore, manage and clean up Azure Storage, and look inside Microsoft Fabric OneLake. See every storage account you can reach at a glance, scan one in seconds, and find where the space and the money go. Then fix it in place: re-tier, delete and restore, upload and edit, and set lifecycle rules, with every change recorded and most of them undoable.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/explorer-light.png">
  <img alt="The explorer: every folder of a storage account by size, its tiers and ages, with a zoomable treemap" src="docs/images/explorer.png">
</picture>

## What it does

- **Every account at a glance.** Size, monthly list price, 30-day growth and what could be saved, for every storage account in every directory you belong to, without scanning any.
- **Fast scans.** Folders listed 128 at a time, a streaming parser 15 times faster than Go's standard one, and concurrency that backs off when Azure throttles: a scan runs as fast as Azure can send its listings. Saved scans reopen in under a second.
- **Savings you can trust.** Moving data to a cooler tier is priced net of what reads would cost there: from last access times where Azure tracks them, and from the account's actual reads where it doesn't.
- **Insights, measured.** What changed since the last scan, billed cost by meter, hidden data (versions, snapshots, soft-deleted) reconciled with Azure Monitor, duplicates, data health, Delta tables and what VACUUM would remove.
- **Act safely.** Tier changes, deletes, uploads, edits and lifecycle rules are previewed and confirmed first and recorded blob by blob, and most can be undone from History. Start it with `--read-only` to look without touching.
- **Microsoft Fabric.** Browse and analyse OneLake Lakehouses and Warehouses, read-only.
- **One small file.** A portable 11 MB Windows app with no runtime to install. It runs locally and keeps no secrets.

<table>
  <tr>
    <td width="50%"><picture><source media="(prefers-color-scheme: light)" srcset="docs/images/overview-light.png"><img alt="The Overview: every storage account at a glance, with what it costs, what could be saved, and where to look first" src="docs/images/overview.png"></picture><p align="center"><b>Overview</b>: every account at a glance, and where to look first</p></td>
    <td width="50%"><picture><source media="(prefers-color-scheme: light)" srcset="docs/images/insights-light.png"><img alt="Insights: findings ranked by cost, billed cost and what changed" src="docs/images/insights.png"></picture><p align="center"><b>Insights</b>: findings ranked by what they cost</p></td>
  </tr>
  <tr>
    <td width="50%"><picture><source media="(prefers-color-scheme: light)" srcset="docs/images/lifecycle-rule-light.png"><img alt="A lifecycle rule previewed on every blob, with what reads could cost" src="docs/images/lifecycle-rule.png"></picture><p align="center"><b>Lifecycle rules</b>: simulated on every blob before they apply</p></td>
    <td width="50%"><picture><source media="(prefers-color-scheme: light)" srcset="docs/images/history-light.png"><img alt="History: every change made to Azure, with undo" src="docs/images/history.png"></picture><p align="center"><b>History</b>: every change, with undo</p></td>
  </tr>
</table>

The screenshots show a made-up company: every name and figure in them is invented. So does a [sample report](docs/sample-report.html) of one of its accounts: download it and open it in a browser.

## Install

Wastegate runs on Windows 10 and 11. Paste this into PowerShell:

```powershell
irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex
```

It installs `Wastegate.exe` and `wastegate-cli.exe` for the current user (no admin rights), checks both against the release's SHA-256 sums, adds shortcuts, and starts Wastegate. Run it again to update. [Installing and running](docs/install.md) covers uninstalling, installing a fixed version, scripted installs and portable mode.

Or **[download it for Windows](https://github.com/DaanvS151/wastegate/releases/latest)**: the zip holds both programs, ready to run from any folder.

**Linux and macOS** are planned. Wastegate is written to be portable and its tests already run on Linux, but there are no release builds for either yet.

## Quick start

1. **Sign in.** If you've run `az login`, Wastegate is signed in already. Otherwise pick a method on the start screen: browser, device code, service principal, managed identity, account key, SAS or connection string.
2. **Look.** Open **Overview** to see every account, or pick one under **Storage accounts** and scan it.
3. **Act.** Explore the tree and treemap, read **Insights**, and act on what you find.

From a terminal:

```powershell
Wastegate.exe mystorageacct                             # open and scan right away
Wastegate.exe mystorageacct/backups/sql                 # one container or folder
wastegate-cli.exe report mystorageacct -o report.html   # no window: a self-contained HTML report
```

## Permissions

| To | Needs |
|---|---|
| Scan, preview and download | **Storage Blob Data Reader** on the account or container |
| Change tiers, delete, upload and edit | **Storage Blob Data Contributor** |
| List accounts and read Azure Monitor | **Reader** on the subscription or resource group |
| Read billed costs | **Cost Management Reader** |
| Apply lifecycle rules | a role that can write the account's management policy, such as **Storage Account Contributor** |

A sign-in without a data role, but with a role that can read the account keys (Owner or Contributor, for example), works through the account key, as the Azure portal does, and Wastegate says so. [Sign-in and permissions](docs/sign-in.md) lists every method and role.

## Safety

- **Local only.** The app's server listens on 127.0.0.1 behind a per-launch token, and refuses requests from other hosts and origins.
- **No stored secrets.** Credentials stay in memory for the session. Settings, saved scans and the action log hold names, sizes and dates only.
- **Nothing changes unasked.** Every change shows exactly what it touches and asks first; the biggest ones need the account's name typed in. Everything is recorded on your PC, and History undoes what Azure allows.
- **Honest numbers.** Every figure says whether it was measured, billed or estimated.

## Documentation

- [Installing and running](docs/install.md): install, update and uninstall, portable mode, the command line and its options.
- [Using Wastegate](docs/guide.md): every view and action, the Overview, History and undo, Insights.
- [Sign-in and permissions](docs/sign-in.md): every sign-in method, the roles each feature needs, and other Azure clouds.
- [How it works](docs/how-it-works.md): safety, how figures are measured and checked, speed and footprint.
- [Privacy](docs/privacy.md): what stays on your PC, what goes to Microsoft, what a report holds, and how to remove it all.
- [Changelog](CHANGELOG.md)

## Contributing

Bug reports, ideas and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) explains how the code is laid out, how to build and test it, and how releases are made. Please report security issues privately, as [SECURITY.md](SECURITY.md) describes.

## AI disclosure

Anthropic's Claude models were used in the development of Wastegate: writing and reviewing much of its code, tests and documentation, under the maintainer's direction.

## Licence

Wastegate is open source under the [MIT licence](LICENSE): use, copy, change and share it freely, commercially too, as long as the licence notice stays with it. It comes with no warranty. It is built with Go and a few libraries, each under its own licence; their full texts are in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt) and in the app under **About Wastegate**.

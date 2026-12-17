# Privacy

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md) · [Privacy](privacy.md)

Wastegate runs on your PC and talks only to Microsoft. It has no telemetry, no update check and no account of its own.

## What leaves your PC

Only requests to Microsoft, made with your sign-in, for what you open:

| Where | What for |
|---|---|
| `*.blob.core.windows.net`, `*.dfs.core.windows.net` | listing, previewing, downloading and changing your data |
| `management.azure.com` | the accounts the sign-in can see, their settings, lifecycle rules, Azure Monitor metrics, Cost Management figures |
| `login.microsoftonline.com` | Entra ID sign-in (or the Azure CLI, PowerShell or azd, when you sign in through them) |
| `api.fabric.microsoft.com`, `onelake.*.fabric.microsoft.com` | Fabric workspaces and OneLake data |
| `prices.azure.com` | Azure's public retail price list: only a currency and a meter filter, nothing about you or your accounts |

The window is a page served by Wastegate itself on `127.0.0.1`; nothing else can reach it.

## What stays on your PC

Never a secret: keys, SAS tokens, connection strings, client secrets and tokens live in memory for the session only.

| What | Where | Holds |
|---|---|---|
| Settings | `%APPDATA%\Wastegate\config.json` | currency, region, options, and the names of recent connections |
| Action log | `%APPDATA%\Wastegate\actions` | every change made to Azure: when, by whom (the signed-in name), the account, and each blob changed with its size, tier, ETag and MD5; lifecycle policies before and after |
| Saved scans | `%LOCALAPPDATA%\Wastegate\scans` | the tree of each scan (names, sizes, dates, tiers) and its blob index, plus cached Azure Monitor and Cost Management figures; the last 10 scans of each scope |
| Blob index | `%TEMP%\Wastegate` | every blob of the open scan, for search; removed when no longer needed, and left-overs after 3 days |

In portable mode (a `wastegate.json` beside the exe), settings, scans and the action log are kept beside the exe instead.

File contents you preview or edit are read into memory and not kept. Downloads go only where you choose.

## What a report holds

An HTML or JSON report holds what the scan saw: account, container, folder and blob names, sizes, dates, tiers, and the account's details (subscription and resource group names and IDs, region, settings such as public access and minimum TLS). Reports never hold credentials. They run no code from anywhere else and reach nothing outside themselves. Share one as you would that list of names.

## Removing it all

- In the app: **Forget saved scans** in Insights removes the open scope's saved scans. To keep none at all, add `"keepScans": false` to `config.json`.
- Uninstalling removes the programs only. To remove everything else, delete `%APPDATA%\Wastegate`, `%LOCALAPPDATA%\Wastegate` and `%TEMP%\Wastegate` (or, in portable mode, `wastegate.json`, `wastegate-scans` and `wastegate-actions` beside the exe). Deleting the action log loses the record of past changes and the ability to undo them.

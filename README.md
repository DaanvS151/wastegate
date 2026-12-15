# Wastegate

**Vent the excess.** Explore, manage and clean up Azure Storage, and look inside Microsoft Fabric OneLake. Pick any storage account or Fabric workspace you can access, scan it in seconds, and see where the space and the money go. Then manage it in place: upload, edit, download, re-tier, delete and restore, set lifecycle rules, and fix the tables and folders that waste space, with a history of every change and undo for most of them.

![Wastegate exploring a storage account](screenshots/dark/05-explorer-blob-selected.png)

More in [screenshots/dark/](screenshots/dark/):
- the account picker, a scan in progress, the explorer and the treemap by tier and by age;
- blob properties and the delete, tier and download dialogs;
- search, file types, insights and activity;
- Fabric workspaces, a OneLake Lakehouse, Delta tables and a table's details;
- the lifecycle rule builder.

## Install

Paste this into PowerShell:

```
irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex
```

Or press Win+R and run `powershell -c "irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1 | iex"`.

What the command does:
- downloads `Wastegate.exe` and `wastegate-cli.exe` from the latest release into `%LOCALAPPDATA%\Programs\Wastegate`, with no admin rights needed;
- checks both against the release's published SHA-256, and changes nothing if either doesn't match;
- adds Start menu and desktop shortcuts, and puts `wastegate-cli` on your PATH;
- starts Wastegate.

To **update**, run the same command again, even while Wastegate is open. To **remove** it:

```
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/DaanvS151/wastegate/main/install.ps1))) -Uninstall
```

Your settings and saved scans stay in `%APPDATA%\Wastegate` and `%LOCALAPPDATA%\Wastegate`.

**Why a command and not a download:** Windows marks files a browser downloads, and SmartScreen warns about marked programs that aren't code-signed. PowerShell doesn't mark the files it downloads, so nothing warns. If you downloaded `Wastegate.exe` with a browser anyway, run `Unblock-File .\Wastegate.exe` (or Properties → Unblock) before the first start.

For scripted installs, these environment variables set options. With the `[scriptblock]` form above, the parameters `-Source`, `-InstallDir`, `-NoShortcuts`, `-NoPath` and `-NoLaunch` do the same.

| Variable | Effect |
|---|---|
| `WASTEGATE_SOURCE` | download from another location holding `Wastegate.exe`, `wastegate-cli.exe` and `SHA256SUMS` |
| `WASTEGATE_INSTALL_DIR` | install somewhere else |
| `WASTEGATE_NO_SHORTCUTS`, `WASTEGATE_NO_PATH`, `WASTEGATE_NO_LAUNCH` | skip the shortcuts, the PATH entry, or starting Wastegate |

The command needs this repository's `install.ps1` and its latest release to be public.

## Run it

`Wastegate.exe` is portable: one ~11 MB file, nothing to install and no runtime. Put it anywhere, for example on the desktop or a USB stick, and double-click it. It runs a small local server on `127.0.0.1` and opens in a chromeless Edge window (every Windows 10/11 PC has Edge), so it looks and behaves like a desktop app. Close the window and Wastegate quits. It never opens a console window, not even when it signs in through the Azure CLI, Azure Developer CLI or Azure PowerShell, which run console commands to get tokens.

If you're signed in with `az login`, the account picker opens straight away with every storage account in every subscription you can see. Otherwise pick a sign-in method on the start screen.

From a terminal:

```
Wastegate.exe mystorageacct                    # open and scan right away
Wastegate.exe mystorageacct/backups/sql        # one container or folder
wastegate-cli.exe report mystorageacct -o x.html   # no window: write a self-contained report
wastegate-cli.exe report --sas "https://acct.blob.core.windows.net/?sv=..." -o x.html   # a SAS URL names the account
```

`Wastegate.exe` is a windowed app, so a terminal doesn't wait for it. For scripts, use `wastegate-cli.exe`: the same program as a console app.

**Where it keeps things:**
- Settings and recent connections: `%APPDATA%\Wastegate\config.json`. Never secrets.
- Saved scans: `%LOCALAPPDATA%\Wastegate\scans`.
- The action log, every change made to Azure (History in Activity): `%APPDATA%\Wastegate\actions`.
- Each scan's blob index while it's open: `%TEMP%\Wastegate`. Left-over index files are removed after 3 days.
- **Fully portable:** to keep settings and scans next to the exe instead, create an empty `wastegate.json` beside it. Scans then go to `wastegate-scans` and the action log to `wastegate-actions` in the same folder.

A copy downloaded with a browser makes SmartScreen warn about an unknown publisher, because the exe isn't code-signed. Install with the command above to avoid that, or unblock the file first (see Install).

## Build it

```
.\build.ps1            # dist\Wastegate.exe, dist\wastegate-cli.exe and a zip
.\build.ps1 -All       # also macOS (Apple silicon, Intel) and Linux
.\build.ps1 -Version 0.5.0
```

The script needs Go (see `go.mod`). It embeds the turbo icon, version info and a manifest (with long paths, for deep blob downloads) using `rc.exe` from the Windows SDK and `cvtres.exe` from the MSVC build tools. Without those it still builds, just without the icon. Plain `go build .` also works, using `rsrc_windows_amd64.syso` already in the folder.

**Publishing a release:** push a version tag (`git tag v0.5.1`, then `git push origin v0.5.1`). GitHub Actions (`.github/workflows/release.yml`) runs the tests, builds every platform, and publishes the release with `SHA256SUMS`. The install command always takes the latest release. By hand: `.\build.ps1 -All` also writes `dist\SHA256SUMS`. Attach it with `Wastegate.exe` and `wastegate-cli.exe` from that same build, because every build gives the exe a different hash.

The only dependencies are the Azure SDK's `azcore` and `azidentity`. Everything else, such as the Blob REST client, the XML and Parquet readers and the UI, is in this repository.

## What it does

### Pick what to scan

- **Storage accounts.** One Resource Graph query per directory finds every storage account across your subscriptions. Search by name, resource group, subscription, region, directory or tag, and filter by Data Lake vs Blob. Each row shows its size and blob count from Azure Monitor.
- **Every directory you belong to.** A Microsoft Entra ID token is for one directory (tenant) at a time, and many people are in several: their own, and their clients' as guests. After you sign in, Wastegate asks Azure which directories you belong to and lists storage accounts and Fabric workspaces in all of them, each with a token from its own directory. Every later call about an account or a workspace uses its directory's token too.
  - Your own directory's accounts show at once; the others' appear as they're listed.
  - Listing never opens a sign-in window. A directory that wants you to sign in (its own multifactor rule, say) shows a **Sign in** button with a browser or device-code sign-in, or the command to run with the Azure CLI or PowerShell.
  - Entering a tenant ID under **Advanced** signs in to that directory alone.
- **All accounts at a glance:** above the list, the total size and blob count of every account, Data Lake vs Blob, and the biggest accounts with their share.
- **Microsoft Fabric.** The **Fabric** tab lists your workspaces on a Fabric capacity, with its region, and their Lakehouses, Warehouses, KQL databases, mirrored databases and Data Agents. Scan one item or a whole workspace from OneLake, read-only. Browsing, preview, Delta analysis and downloads work as for any storage account, priced at OneLake list prices.
  - Scans use the workspace's regional OneLake endpoint. They list folders through the Data Lake API, because OneLake's Blob API can't list by folder.
  - **Shortcuts** show as folders but aren't scanned: their data lives elsewhere and would be counted twice.
  - Items without OneLake data (reports, semantic models, notebooks, eventstreams) count as empty.
  - Fabric keeps Iceberg metadata beside each Delta table (`metadata/`). Wastegate counts it separately, never as table data.
- **Saved scans.** Every complete scan is saved on this PC: the tree, an index record for every blob, and the details, compressed (about 10 MB for 400,000 blobs). Reopening shows the last scan in under a second, with no Azure calls and no transaction costs. **Scan again** lists it fresh. The last 10 scans of each scope are kept, and **Forget saved scans** in Insights removes them.

### Explore

- **Folder tree:** size, share of parent, blob count, last change and a tier mix for every folder. Delta tables and OneLake shortcuts are marked.
- **Treemap:** zoomable, colored by file type, access tier or age.
- **Linked views:** selecting something in one view selects it in the other.
- **Files** view: the largest or oldest blobs anywhere, with filters. **Types** view: space and count by file type.
- **Keyboard:**
  - arrow keys in the tree;
  - Enter to zoom and Esc to zoom out;
  - `/` or Ctrl+F to search;
  - Space to preview;
  - Delete to delete.

### Inspect anything

The details panel reads everything Azure knows about a blob:
- **How it was written:** created, modified, "written once" or how long after creation it changed, uploaded in N blocks of X MiB, the copy source and status, last access.
- **Content:** type, encoding, MD5 (base64 and hex), CRC64, ETag.
- **Storage:** tier and whether it's inferred, tier change time, archive and rehydration status, encryption scope, lease, version, legal hold and immutability.
- **Metadata, index tags, versions and snapshots.**
- **Access control:** for Data Lake paths, the owner, group, permissions and ACL.
- **Every raw response header.**

Folders and containers show tiers, an age histogram, file types and their largest items. The account itself shows redundancy, region, data-protection and security settings. The panel can be hidden or resized.

### Preview and edit

Double-click a file, or press Space.
- **What it previews:**
  - **CSV and TSV** as a grid; **JSON**, text and config files;
  - **Excel** (first sheet), **PDF** and images;
  - **Parquet:** schema, exact row count, row groups, compression, and nulls and min/max per column, read from the footer only (53 KB read for a 771 MB file).
- **How it reads:** only the start of big text files is read, and `.gz` files are decompressed on the fly. Archive-tier blobs say they're offline.
- **Edit** small text files (up to 25 MiB): CSV cell by cell in a grid, other text in an editor. A save writes only your changes:
  - every other byte, line ending, quote and the byte-order mark stay as they were;
  - content type, metadata, index tags, tier and MD5 are kept;
  - on Data Lake accounts, the owner, group and ACL are checked after saving and put back if Azure reset them.

  You review every change first, and JSON must stay valid. A table's own metadata (Delta logs, Iceberg metadata) is never editable: changing it by hand can corrupt the table. The save goes through only if nobody changed the file since you opened it (ETag check). An optional snapshot keeps the previous content.

### Act

- **Download:**
  - a blob, or a folder or selection as a streamed `.zip`;
  - or copy to a folder on this PC, 16 blobs at a time, keeping the structure, skipping files you already have and resuming broken transfers.
- **Change access tier** of blobs, folders or containers (Hot, Cool, Cold, Archive).
  - In a folder, blobs already in a cooler tier stay where they are unless you choose otherwise, and archived blobs are only rehydrated (hours, and charged) when you tick that, with the priority you pick. Choosing Hot moves everything up.
  - Tiers the account's redundancy doesn't have (Archive on ZRS, GZRS and RA-GZRS) aren't offered.
  - With versioning on, the dialog warns that re-tiering can raise the bill: Azure then bills each version in full in its own tier.
- **Delete** blobs, folders or whole containers. The confirmation shows exactly what goes and whether soft delete can bring it back. Bigger deletes make you type the name, and Data Lake folders go in one recursive call.
- **Upload** files or whole folders: drop them on a folder, or use **Upload**.
  - Big files go up in 8 MiB blocks, four at a time, each with its MD5, and the whole file's MD5 is set on the blob.
  - Names that already exist are found first: skip or replace them, so nothing is overwritten by accident.
- **Edit** text files in place (see Preview). On a Data Lake account a save keeps no copy of what it overwrites, soft delete or not, and Data Lake takes no snapshots: the dialog says so before you save.
- Every action runs as a job with progress and cancel (the **Activity** tab), and the tree updates itself afterwards.
- **OneLake is read-only:** Fabric items own their data, so changes are neither offered nor accepted there.

### Overview

**Overview**, beside Storage accounts and Fabric, sums up every account the sign-in can see, in every directory, without scanning any:
- four figures: what's stored, its monthly list price, what could be saved, and the change over 30 days;
- where to look first: savings found, accounts with no lifecycle rule, accounts that keep every old version (versioning on, no rule deletes them), accounts that grew more than 10% in a month, and empty accounts. Each one narrows the table to its accounts;
- every account by monthly list price, with its size, what it could save and its 30-day change. A click opens it.

**Savings** come from each account's newest complete scan saved on this PC: Hot data not used for 90 days or more, priced at Hot minus Cool, **net of reads**. Cool stores for less but charges more for each read and per GB read, so moving data that's in use can cost more:
- Where last access tracking is on, a scan ages each blob by its last read or change, so data read lately isn't counted, and what is counted wasn't read. **Fix…** then makes a rule by last access, and anything read again moves back to Hot.
- Where it's off, which data is read isn't known. Azure Monitor's count of the account's reads over the last 30 days (Get Blob calls and the GB they returned) is charged as if every read came from the moved data: the worst case. A saving shown is one at least; where reads could cost more, the account shows **unclear** instead, and the tooltip has the figures.

The one-off cost of the tier changes is shown too. An account never scanned shows **Scan**. **Fix…** opens the account with the rule, previewed on every blob (reads included) before you apply it, and undoable from History. Once a rule or tier change is applied, the account shows it instead of the saving. The Insights page's cool-down card works the same way, for the open scan.

It reads Azure Monitor's size by tier and 30-day history (blob storage, hidden data included), each account's protection settings and lifecycle policy, and list prices, priced as the Insights page prices them. Answers are kept for an hour, so a second look costs nothing; **Refresh** asks again.

### History and undo

Every change Wastegate makes to Azure is written down on this PC, blob by blob: what changed, when, by whom, and the account's protection at the time. **Activity › History** lists them all, across restarts and accounts, with each change's details and a CSV of every blob it touched. The log lives beside your settings (`%APPDATA%\Wastegate\actions`), or in `wastegate-actions` next to the exe in portable mode.

Undo works from that record, where Azure allows it:
- **Tier changes:** each blob goes back to the tier it had, if it's still where Wastegate put it. Blobs that left Archive start rehydrating (hours, charged), and leaving Cool, Cold or Archive early is charged as if they had stayed.
- **Deletes:** blobs, folders and containers come back from soft delete while it keeps them, or with versioning on, from their newest previous version. Data Lake files and folders come back by the deletion ID Azure gave each delete. A deleted container can be restored about half a minute after the delete.
- **Uploads:** the files an upload created are removed, along with the Data Lake folders made for them, while they still hold what was uploaded. Files it replaced keep their new content.
- **Edits:** the earlier text is written back from the version, snapshot or soft-deleted snapshot that kept it, if nobody changed the file since. On a Data Lake account nothing keeps it, so there is no undo.
- **Lifecycle rules:** the account's policy is put back as it was before (or removed, if it had none), if nobody changed it since.

Anything changed since is left as it is, and the undo says which. An undo is recorded too.

**What it did:** tier changes, deletes and lifecycle rules also record the account's size by tier and list price just before (from Azure Monitor, with a Microsoft Entra sign-in). Their details in History compare that with Azure Monitor's latest figures, e.g. "$12.40 / month less". Azure Monitor publishes about daily and lifecycle rules act within a day or two, so the difference shows up over the following days. It covers the whole account: anything else added or removed meanwhile counts too.

### Find

Search every blob by name, by pattern (`*.bak`, `report*`) or by regular expression (`/\d{8}\.csv$/`, case-insensitive, over the full path). Filter by type, tier, size and age (for example "older than a year"), across the account or inside one folder. Select results to download, re-tier or delete them together. After measuring hidden data, search previous versions, snapshots and soft-deleted blobs too.

### Traffic

From Azure Monitor, for the last 24 hours, 7 days or 30 days:
- requests, data in and out, latency and availability over time;
- requests and data by operation, by result (including failures and throttling) and by sign-in type;
- what the traffic cost on the bill.

It points out patterns worth a look: many failed requests, heavy listing, anonymous access, throttling. Who made the requests needs the account's resource logs in Log Analytics; Wastegate says whether they're set up.

### Insights

Findings come first, ranked by what they cost each month, and every card says whether its number is measured or an estimate.

- **What changed** since the previous saved scan: blobs added, deleted and modified, and the folders that grew or shrank most. Each change is pointed at once: a folder whose growth is spread over its sub-folders is listed instead of them, and a gone folder is named at its top. Plus 30 days of billed capacity from Azure Monitor.
  - Blobs that only changed tier are counted apart, by move (Hot → Cool and so on): Azure leaves a blob's modified date alone when its tier changes, so they aren't "modified". A renamed folder shows as deleted and added.
- **Data health**, from the listing alone:
  - folders of small files (stricter for Parquet, ORC and Avro);
  - partitioned datasets with missing days, stale feeds or skew;
  - dated file series that stopped or have gaps;
  - backups piling up without a lifecycle rule;
  - empty or invalid data files;
  - big blocks of uncompressed text.
- **Compression savings, measured:** on a folder of uncompressed text, **Measure** gzips a sample of its files (up to 8, the first 4 MiB of each) and applies the ratio to the folder. On a real 99 GiB CSV folder, gzip came to 21% of the size, about 78 GiB saved.
- **Delta tables:** every folder with a `_delta_log` is a table.
  - **From the listing alone:** data and log size, data files and how many are small, partition columns, version, last commit and checkpoints. Plus what needs maintenance: OPTIMIZE, a missing checkpoint, a long log, or leftover folders with an empty log.
  - **Read all logs** then reads each table's checkpoint (only the Parquet columns needed) and the commits after it, and sets the table's files against the listing. That gives:
    - the files the current version uses, and row counts with deletion vectors subtracted;
    - **what VACUUM can remove now**, and what it can remove once the retention period passes. This is a full VACUUM, Spark's and Fabric's default: every file no version within the retention period uses, logged or not. Checked against delta-rs's own VACUUM dry run (full mode) on four real tables: the same files, to the byte. VACUUM LITE, and delta-rs by default, remove only files the log still lists, which can be much less;
    - files the table needs that are missing from storage.
  - **Per table:** schema, properties, protocol and features, and recent commits with their operations.
  - **Cost:** a few small reads per table (420 tables: 1,412 reads in 6 seconds).
- **Schema drift**, on request for any folder (**Check schema drift…**). Wastegate reads the footers of up to 32 Parquet files, spread from the oldest to the newest, and compares them column by column. It reports when columns were added, removed or changed type, and whether files with different schemas were written over the same period (more than one writer).
- **Lifecycle rules:** the account's rules in words, and a builder that starts from a finding (old versions, cool-down, backups piling up).
  - As you edit, it simulates the rules on every blob in the scan, with no requests. It shows what gets deleted or moves to a cooler tier, by folder, the storage cost saved, the one-off cost of the tier changes, and what soft delete keeps billed.
  - Page and append blobs aren't counted: the rules Wastegate writes are for block blobs, as Azure applies them.
  - On a container or folder scan, a new rule applies to that container or folder: the simulation can't see the rest of the account. A rule reaching further gets a warning, and the account's name typed in.
  - **Apply** adds the rules to the account's policy after confirmation, keeping its other rules. Rules that delete current blobs need the account's name typed in. When the scan didn't list versions and snapshots, the confirmation says that how many get deleted isn't known.
  - **Make it a rule…** on the Cool-down card starts from the card's age and tier.
- **Storage cost** per tier, account and folder, at Azure list prices for the account's region and redundancy (or OneLake's), in your currency.
- **Billed cost** from Azure Cost Management: last month and this month so far, by meter (storage, operations, data transfer, Microsoft Defender…). Big non-storage lines become findings.
- **Cool-down opportunities:** Hot data not changed in 30, 90, 180 or 365 days, what moving it would save each month, and the folders where it sits. **Change tier** on one of those folders moves exactly that: its Hot blobs unchanged for the chosen time, to the chosen tier.
- **Hidden data:** what Azure Monitor bills beyond the current blobs. **Measure hidden data** also lists previous versions, snapshots and soft-deleted blobs, and reconciles everything with Azure Monitor, tier by tier (see Accuracy). A scan that stopped early, couldn't list some folders, or is older than Monitor's figure isn't compared: what it missed would look hidden. The same goes for **What changed**, which also compares hidden data only between scans that both measured it.
- **Duplicates:** identical blobs (same size and Content-MD5, 1 MiB and up) and the space their extra copies waste.
- **Data age** by last modified.
- **Account health:** soft delete, versioning, lifecycle rules, last-access tracking, anonymous access, shared-key access, TLS and network rules.

**Sizes** are binary (KiB, MiB, GiB, TiB), as Azure measures and bills storage: a "GB" on an Azure bill is 2³⁰ bytes.

### Export

- **CSV:**
  - folders;
  - every blob, from the index, with its state: current, previous version, snapshot or soft-deleted;
  - file types.
- **HTML report:** self-contained, opens anywhere, read-only, with the same interface, including data health and the Delta table inventory. What needs the live app (reading Delta logs, measuring compression, lifecycle rules) isn't in it.

## Accuracy

Every number says where it comes from: **measured** (listed or billed), **estimate** (list prices, samples), or **inferred**.

- **Search and export cover every blob.** The tree keeps each folder's largest 1,000 blobs by name. Every blob also goes to a compact index on disk (31–48 bytes per blob), which search reads in a fraction of a second.
- **Hidden data, measured.** Each item lands in exactly one category: current blob, previous version of a blob that still exists, version of a deleted blob, snapshot, or soft-deleted. Data Lake accounts can't list versions, and those rows say so.
- **Reconciled with Azure Monitor.**
  - Listed bytes, plus about 200 bytes per item that Azure Monitor counts beyond the content (measured on regular accounts), are compared with Monitor's capacity, overall and per tier. Blobs without a tier (page and append blobs) are compared with Monitor's untiered figure: on a real account with 143 GiB of page blobs, the two agree to the byte.
  - Azure Monitor publishes capacity about once a day, so the card dates its figure by when it came out (it was measured some time before), and counts the blobs created and written since. Deletions don't show in a listing.
  - In a Data Lake account, a deleted folder's contents stay soft-deleted, billed, but no listing can show them: the card counts those folders and says so. Listed with deleted items, a folder deleted and made again under the same name comes back twice from Azure; Wastegate lists it once.
  - Checked on a real Data Lake account against an independent listing (and the Data Lake API): every current blob, soft-deleted blob, tier, age bucket and duplicate group agreed exactly.
  - Checked on real accounts:
    - a regular account matched to the byte;
    - a static Data Lake account matched every blob, with 0.0007% of bytes not explained yet;
    - a busy account with 6 million versions matched to 0.017%.
- **Delta logs, checked.** On 5 tables in a Data Lake account and all 26 tables of a Fabric Lakehouse, the version, file count and bytes matched delta-rs exactly. Row counts matched too. Where deletion vectors remove rows, they matched an independent replay with pyarrow (delta-rs counts rows before deletion vectors).
- **OneLake, checked.** A workspace scan matched a full listing of every item to the byte, once Fabric's Iceberg metadata, which its recursive listing leaves out, is counted.
- **What changed during the scan is counted:** on a busy account a listing isn't a snapshot, and the scan says how many blobs changed while it ran.
- **No half-listed folders.** Dropped connections, throttling and server errors are retried from the same page, and a page that stalls is retried after 90 seconds.

## Sign-in

| Method | Reaches | Notes |
|---|---|---|
| Azure CLI | every account and workspace you can see, in every directory | uses `az login` |
| Browser sign-in | every account, in every directory | opens your browser; work or school accounts |
| Device code | every account, in every directory | for another device or a remote session |
| Azure PowerShell / Developer CLI | every account, in every directory | `Connect-AzAccount` / `azd auth login` |
| Service principal (secret or certificate) | every account it can see | tenant, client ID and secret or certificate |
| Managed identity | every account it can see | on Azure VMs and services |
| Environment variables | every account it can see | `--method env`, command line only |
| Automatic | every account, in every directory | DefaultAzureCredential: environment, then the above |
| Account key | one account | full access |
| SAS token or SAS URL | one account, container or folder | scoped and time-limited; a folder's SAS URL opens at its folder |
| Connection string | one account | key or SAS; `UseDevelopmentStorage=true` for Azurite; `EndpointSuffix` for other Azure clouds |
| Public container | one container | anonymous and read-only, for containers that allow anonymous listing |

Microsoft Fabric, the account list, Azure Monitor, costs, lifecycle rules and Traffic need a Microsoft Entra ID sign-in (the first eight methods).

A tenant ID makes any sign-in reach that directory alone. A personal Microsoft account needs one: the ID of the directory it was added to. Service principals and managed identities live in one directory.

**Roles:**
- Scanning, preview and download need **Storage Blob Data Reader** on the account or container.
- Changing tiers, deleting, editing and uploading need **Storage Blob Data Contributor**.
- The account list, account settings, Azure Monitor sizes and traffic need **Reader** on the subscription or resource group.
- Billed costs need **Cost Management Reader** (or Reader).
- Applying lifecycle rules needs a role that can write the account's management policy, such as **Storage Account Contributor**.
- Fabric needs a workspace role that lets you read the items' data.
- **Without a data role**, a sign-in whose role can read the account keys (Owner, Contributor, Storage Account Contributor, Reader and Data Access) reads and changes data with the account key instead: a role that can read the keys can read the data anyway. Wastegate says so on screen, records changes under your name "with the account key", and keeps the key in memory only. Accounts that turn key access off need a data role. Plain Reader can list containers but read no blobs.
- **Access given per container** (or per folder, in Data Lake): a scan reads what it can and names the containers and folders that refused access, rather than stopping. When nothing can be read, the containers are still listed, marked, with why in a note. When the account won't list its containers at all, Wastegate offers to open one by name (**Enter a name** takes an account, a container and a folder).
- **Other Azure clouds** (Azure China, US Government) work through SAS URLs, connection strings with their `EndpointSuffix`, and public containers; Microsoft Entra sign-in reaches the global Azure cloud only.

On the command line, choose a method with `--method cli|browser|device|sp|cert|mi|powershell|azd|env|default`, plus `--tenant`, `--client-id`, `--cert`, `--key`, `--sas` and `--conn`. For keys, prefer the environment variables `AZURE_STORAGE_KEY`, `AZURE_STORAGE_SAS_TOKEN`, `AZURE_STORAGE_CONNECTION_STRING` and `AZURE_CLIENT_SECRET`, so secrets stay out of your shell history.

## Safety

- **Local only.** The server listens on `127.0.0.1` only. Each launch makes a random token that the window gets as an HttpOnly, SameSite=Strict cookie, and every request without it is refused. Requests with a foreign `Host` or `Origin` are refused too, which blocks DNS rebinding and cross-site requests.
- **No stored secrets.** Secrets live in memory for the session only. Wastegate saves just your settings (currency, region, whether to keep scans) and the names of recent connections. Saved scans hold names, sizes and dates, never credentials.
- **Confirmed and recorded changes.**
  - Deletes and tier changes always ask first, list every item, and say whether soft delete can undo them.
  - Every change is written to the action log on this PC, and History can undo most of them.
  - Edits show every change before saving and never overwrite a file someone else changed.
  - Lifecycle rules are simulated before they're applied.
- **Guarded files and data.** Downloads can't write outside the folder you chose, whatever the blob names contain. OneLake data is read-only: the server refuses every change there.

## Speed and footprint

Wastegate lists folders in parallel (128 at a time by default) instead of walking one long flat listing. It backs off on its own when Azure throttles (fewer parallel requests, then more again as answers come back), and parses Azure's XML with a streaming parser written for this one response format, 16 times faster than Go's standard decoder. Deeper analysis (hidden data, Delta logs, compression, schema drift) is on request, so scans stay fast.

| Measured | Result |
|---|---|
| 1 million blobs in 10,200 folders, 40 ms per request | 3.8 s |
| One folder of 200,000 blobs (pages must be sequential) | 2.6 s |
| Reopening a saved scan of 409,000 blobs | 0.6 s, no Azure calls |
| Searching 1 million blobs (index on disk: 31 MiB) | 0.13–0.18 s |
| Comparing two scans of 409,000 blobs | 0.55 s |
| Simulating lifecycle rules on 409,000 blobs | 0.25 s |
| Reading 420 Delta logs | 6.3 s, 1,412 small reads |
| Schema drift over a 9,776-file table | 2 MiB read, 0.35 s |

Folders keep their largest 1,000 blobs by name (`--top-files`), and smaller ones are summed into the folder (every blob stays in the on-disk index). So memory follows the number of folders rather than blobs. Signing in through the Azure CLI takes a few seconds once per session.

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

## Good to know

- **Costs:**
  - Storage estimates are list prices for stored data. They exclude transactions, data transfer, reservations and discounts. Page blobs are priced on their own meter (about three times the Hot rate), as many as Azure Monitor counts for the account; other blobs without a tier at the Hot rate.
  - Billed costs come from Cost Management and need a sign-in that can read them. Cost Management data arrives a few hours late; Azure Monitor capacity about once a day.
- **Gentle on Azure's limits:**
  - Cost Management throttles hard. Wastegate asks it at most once per account every 6 hours, with one query for last month and this month together, and keeps the figures on disk with saved scans. Callers asking at the same time share that query.
  - Wastegate never retries a failed Cost Management query at once. When Cost Management says to wait, nothing is sent to that directory until then, and the last figures are shown with their time. Its limits are per directory, so one directory's wait doesn't hold up another's. An account that's still open asks once more when the wait is over; being told to wait again doubles the wait, up to an hour.
  - Azure Monitor capacity, which the account list shows for every account, is kept on disk for an hour, so a restart doesn't ask again.
- **Data Lake accounts:**
  - A deleted folder keeps its contents soft-deleted, but listings show only the folder. The reconciliation shows that as an unexplained difference.
  - The per-item overhead of 200 bytes is measured, not documented by Microsoft.
- **Duplicates** rely on Content-MD5, which large blobs uploaded in blocks often lack. OneLake files carry none, so there the card says it can't measure them; the Cool-down card isn't shown for OneLake either, since Wastegate only reads it.
- **Delta:**
  - Checkpoints compressed with ZSTD can't be read yet (Snappy, gzip, LZ4 and uncompressed can), and those tables say so.
  - A table's log is read as of the scan: if the table changed since, its numbers describe the scan.
- **Directories:**
  - With the Azure CLI, each directory's token takes the CLI a few seconds, one at a time, so other directories appear a few seconds apart. A browser or device-code sign-in gets them in a moment.
  - A guest without Fabric access in a directory sees "Fabric doesn't let you in here" for it.
- **Fabric:**
  - Capacities the Fabric API doesn't list (trial capacities) get their region from the workspace.
  - OneLake shortcuts are listed by Fabric only for the item types that have them.

## Possible extensions

- **VACUUM runner.** From each Delta table's log, Wastegate already knows which files no version within the retention period uses. A runner could write the exact `VACUUM` command for each table (for Spark, Databricks or Fabric), or remove those files itself after a listed preview and a typed confirmation, as VACUUM would. Not built yet: removing table files can't be undone once soft delete has expired. It needs the same safeguards as other deletes, and testing on a sandbox account first.

## Code layout

| File | What it holds |
|---|---|
| `main.go` | command line, app window, report mode |
| `server.go` | the local web server, sign-in, connections, scans, settings |
| `auth.go` | Entra ID sign-in, Resource Manager, account list, Azure Monitor, list prices |
| `directories.go` | every directory of a sign-in: discovery, tokens per directory, listing, signing in to one more |
| `storage.go`, `xmlfast.go`, `limiter.go` | the Blob REST client, its listing parser, adaptive concurrency |
| `scan.go`, `index.go`, `persist.go` | the scanner, the on-disk blob index, saved scans |
| `ops.go`, `edit.go`, `upload.go`, `preview.go` | downloads, tier changes and deletes; editing; uploads; previews |
| `actions.go` | the action log on this PC, History, and undo |
| `estate.go` | the Overview: every account measured without a scan |
| `diagnostics.go`, `compare.go`, `costs.go`, `traffic.go` | data health, what changed, billed costs, traffic |
| `delta.go`, `deltalog.go`, `pqread.go`, `parquet.go` | Delta tables, their logs, and the Parquet readers |
| `lifecycle.go`, `compress.go`, `drift.go` | lifecycle rules, compression savings, schema drift |
| `fabric.go` | Microsoft Fabric and OneLake |
| `report.go`, `ui/` | the HTML report and the interface |
| `about.go`, `LICENSE`, `THIRD_PARTY_NOTICES.txt` | the About panel, the licence and the licences of what Wastegate is built with |
| `build.ps1`, `winres/` | the build, icon, version info and manifest |
| `install.ps1` | the one-line installer: install, update and uninstall |

## Tests

```
go test .
```

The tests run against a fake Blob service, a fake Data Lake (DFS) listing, a fake Resource Manager and a fake Fabric API, so no Azure account is needed. They cover:
- **Scanning:** totals, paging, odd names, pruning, failed folders, dropped connections, stalled pages, throttling with adaptive concurrency, and permission errors.
- **Sign-in and security:** every sign-in path, including account-key signatures cross-checked against the official SDK, and the app's security guard.
- **The app end to end:** scan, search (including regular expressions), properties, download, zip, download to a folder, tier change, deletes and exports, including the full blob CSV.
- **Data features:**
  - hidden data and its categories; saved scans and comparing them; data health;
  - preview, editing with ETag checks, and uploads in blocks;
  - lifecycle simulation and merging rules into the account's policy;
  - compression savings and schema drift.
- **Delta and Parquet:**
  - the Delta inventory, and the log reader on a real table written by delta-rs (appends, a partition overwrite, a checkpoint, OPTIMIZE and an orphan file), including Iceberg metadata;
  - the Parquet decoder, on files pyarrow wrote with each encoding, codec and page version.
- **OneLake:** workspaces and capacities, items, shortcuts left unscanned, read-only mode, and the Iceberg metadata folder OneLake makes up for each Delta table, which isn't counted.
- **What changed:** new and deleted containers and folders, renames, rewrites at the same size, the lists of largest changes and their limits, where each change is pointed at (never twice), hidden data compared only when both scans measured it, and scans that stopped or missed folders not compared.
- **History and undo:** every kind of change is logged blob by blob and undone against the fake service, with soft delete, Data Lake deletion IDs and container restore; changes made since are left alone; the log survives a restart.
- **The page itself:** a headless Chrome or Edge drives the real interface against the fake service, and the tests check what reached the fake Azure, not just what the page shows:
  - the Cool-down card's tier change, the general tier dialog's defaults, and undo from History;
  - deleting a folder (with its typed confirmation) and restoring it;
  - the What changed card after the account changed: its counts, tier moves, both folder lists, the largest blobs, and a folder opening in the explorer;
  - the editor: a text file saved with a snapshot kept first and undone from History, JSON that doesn't parse refused, and a CSV cell edit that changes nothing else in the file;
  - the lifecycle builder against a stand-in Resource Manager: the rule written exactly as built, the account's name required for rules that delete, and History putting the policy back step by step;
  - the About panel.
  These are skipped when neither browser is installed (`WASTEGATE_BROWSER` picks one), except where `WASTEGATE_REQUIRE_BROWSER` is set, as on GitHub: there a missing browser fails the tests, so no release goes out with the page untested. Every push to main runs them (`.github/workflows/test.yml`), and every release before it builds.

Write actions were also run against real Azure on throwaway accounts (a flat one with and without versioning, and a Data Lake one), each result checked with direct Azure calls: uploads, tier changes, Archive and rehydration, edits, file, folder and container deletes, lifecycle rules, and the undo of each.

```
$env:WASTEGATE_PERF = 1; go test -run Speed -v .      # million-blob speed test
go test -run XXX -bench Parse -benchmem .              # parser benchmark
```

Test fixtures are in `testdata/`.

## Licence

Wastegate is open source under the [MIT licence](LICENSE): use, copy, change and share it freely, commercially too, as long as the licence notice stays with it. It comes with no warranty.

It is built with Go and a few libraries, each under its own licence (MIT, BSD or Apache 2.0). Their full texts are in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt), and in the app under **About Wastegate** in the top-right menu. `TestThirdPartyNotices` keeps that file complete; after changing dependencies, rewrite it with:

```
$env:WASTEGATE_UPDATE_NOTICES = 1; go test -run TestThirdPartyNotices .
```

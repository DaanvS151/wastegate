# Using Wastegate

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md) · [Privacy](privacy.md)

## Pick what to scan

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

## Explore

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

## Inspect anything

The details panel reads everything Azure knows about a blob:
- **How it was written:** created, modified, "written once" or how long after creation it changed, uploaded in N blocks of X MiB, the copy source and status, last access.
- **Content:** type, encoding, MD5 (base64 and hex), CRC64, ETag.
- **Storage:** tier and whether it's inferred, tier change time, archive and rehydration status, encryption scope, lease, version, legal hold and immutability.
- **Metadata, index tags, versions and snapshots.**
- **Access control:** for Data Lake paths, the owner, group, permissions and ACL.
- **Every raw response header.**

Folders and containers show tiers, an age histogram, file types and their largest items. The account itself shows redundancy, region, data-protection and security settings. The panel can be hidden or resized.

## Preview and edit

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

## Act

- **Download:**
  - a blob, or a folder or selection as a streamed `.zip`. A zip holds everything asked for or fails: a folder that can't be listed or a blob that can't be read stops it, and the browser shows the download as failed;
  - or copy to a folder on this PC, 16 blobs at a time, keeping the structure, skipping files you already have and resuming broken transfers. A transfer resumes only from the same blob: if it changed in between, that file fails rather than mix two versions. Blobs that would land on one file on this PC, such as `Report.csv` and `report.csv` (Windows doesn't tell them apart), are saved as `report (2).csv` rather than overwrite each other.
- **Change access tier** of blobs, folders or containers (Hot, Cool, Cold, Archive).
  - In a folder, blobs already in a cooler tier stay where they are unless you choose otherwise, and archived blobs are only rehydrated (hours, and charged) when you tick that, with the priority you pick. Choosing Hot moves everything up.
  - Tiers the account's redundancy doesn't have (Archive on ZRS, GZRS and RA-GZRS) aren't offered.
  - With versioning on, the dialog warns that re-tiering can raise the bill: Azure then bills each version in full in its own tier.
- **Delete** blobs, folders or whole containers. The confirmation shows exactly what goes and whether soft delete can bring it back. Bigger deletes make you type the name, and Data Lake folders go in one recursive call.
  - A delete removes what you reviewed: a blob added or changed since the scan stays, and the job names it. A container holding one isn't deleted; scan again to review it.
- **Upload** files or whole folders: drop them on a folder, or use **Upload**.
  - Big files go up in 8 MiB blocks, four at a time, each with its MD5, and the whole file's MD5 is set on the blob.
  - Names that already exist are found first: skip or replace them, so nothing is overwritten by accident.
- **Edit** text files in place (see [Preview and edit](#preview-and-edit)). On a Data Lake account a save keeps no copy of what it overwrites, soft delete or not, and Data Lake takes no snapshots: the dialog says so before you save.
- Every action runs as a job with progress and cancel (the **Activity** tab), and the tree updates itself afterwards.
- **OneLake is read-only:** Fabric items own their data, so changes are neither offered nor accepted there.
- **Read-only mode:** start with `--read-only` (or set `WASTEGATE_READ_ONLY=1`) to look without touching, whatever the sign-in's role allows. The header says **Read-only**, and the server refuses every change.
- No change starts unless the action log can record it: a change that couldn't be reviewed or undone isn't made.

## Overview

**Overview**, beside Storage accounts and Fabric, sums up every account the sign-in can see, in every directory, without scanning any:
- four figures: what's stored, its monthly list price, what could be saved, and the change over 30 days;
- where to look first: savings found, accounts with no lifecycle rule, accounts that keep every old version (versioning on, no rule deletes them), accounts that grew more than 10% in a month, and empty accounts. Each one narrows the table to its accounts;
- every account by monthly list price, with its size, what it could save and its 30-day change. A click opens it.

**Savings** come from each account's newest complete scan saved on this PC: Hot data not used for 90 days or more, priced at Hot minus Cool, **net of reads**. Cool stores for less but charges more for each read and per GB read, so moving data that's in use can cost more:
- Where last access tracking is on, a scan ages each blob by its last read or change, so data read lately isn't counted, and what is counted wasn't read. **Fix…** then makes a rule by last access, and anything read again moves back to Hot.
- Where it's off, which data is read isn't known. Azure Monitor's count of the account's reads over the last 30 days (Get Blob calls and the GB they returned) is charged as if every read came from the moved data: the worst case. A saving shown assumes reads go on as in the last 30 days, all of them from the moved data; where reads could cost more than the move saves, the account shows **unclear** instead, and the tooltip has the figures.

The one-off cost of the tier changes is shown too. An account never scanned shows **Scan**. **Fix…** opens the account with the rule, previewed on every blob (reads included) before you apply it, and undoable from History. Once a rule or tier change is applied, the account shows it instead of the saving. The Insights page's cool-down card works the same way, for the open scan.

It reads Azure Monitor's size by tier and 30-day history (blob storage, hidden data included), each account's protection settings and lifecycle policy, and list prices, priced as the Insights page prices them. Answers are kept for an hour, so a second look costs nothing; **Refresh** asks again.

## History and undo

Every change Wastegate makes to Azure is written down on this PC, blob by blob: what changed, when, by whom, and the account's protection at the time. **Activity › History** lists them all, across restarts and accounts, with each change's details and a CSV of every blob it touched. The log lives beside your settings (`%APPDATA%\Wastegate\actions`), or in `wastegate-actions` next to the exe in portable mode.

Undo works from that record, where Azure allows it:
- **Tier changes:** each blob goes back to the tier it had, if it's still where Wastegate put it. Blobs that left Archive start rehydrating (hours, charged), and leaving Cool, Cold or Archive early is charged as if they had stayed.
- **Deletes:** blobs, folders and containers come back from soft delete while it keeps them, or with versioning on, from their newest previous version. Data Lake files and folders come back by the deletion ID Azure gave each delete. A deleted container can be restored about half a minute after the delete.
- **Uploads:** the files an upload created are removed, along with the Data Lake folders made for them, while they still hold what was uploaded. Files it replaced keep their new content.
- **Edits:** the earlier text is written back from the version, snapshot or soft-deleted snapshot that kept it, if nobody changed the file since. On a Data Lake account nothing keeps it, so there is no undo.
- **Lifecycle rules:** the account's policy is put back as it was before (or removed, if it had none), if nobody changed it since.

Anything changed since is left as it is, and the undo says which. An undo is recorded too.

**How safe the record is:** each change goes into the log file as soon as Azure confirms it, so the record stays if Wastegate is closed or crashes. The file is forced to disk every 2 seconds and when the action ends, so a power cut or Windows crash in the middle of a change can lose up to its last 2 seconds of records. Blobs deleted in that moment are still in soft delete, if it was on, and the Azure portal can restore them.

**How long it's kept:** History keeps the newest 2,000 actions, and older ones for up to a year while they can still be undone. An action's blob-by-blob record, and so its undo, goes only when the action does.

**What it did:** tier changes, deletes and lifecycle rules also record the account's size by tier and list price just before (from Azure Monitor, with a Microsoft Entra sign-in). Their details in History compare that with Azure Monitor's latest figures, e.g. "$12.40 / month less". Azure Monitor publishes about daily and lifecycle rules act within a day or two, so the difference shows up over the following days. It covers the whole account: anything else added or removed meanwhile counts too.

## Find

Search every blob by name, by pattern (`*.bak`, `report*`) or by regular expression (`/\d{8}\.csv$/`, case-insensitive, over the full path). Filter by type, tier, size and age (for example "older than a year"), across the account or inside one folder. Select results to download, re-tier or delete them together. After measuring hidden data, search previous versions, snapshots and soft-deleted blobs too.

## Traffic

From Azure Monitor, for the last 24 hours, 7 days or 30 days:
- requests, data in and out, latency and availability over time;
- requests and data by operation, by result (including failures and throttling) and by sign-in type;
- what the traffic cost on the bill.

It points out patterns worth a look: many failed requests, heavy listing, anonymous access, throttling. Who made the requests needs the account's resource logs in Log Analytics; Wastegate says whether they're set up.

## Insights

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
- **Hidden data:** what Azure Monitor bills beyond the current blobs. **Measure hidden data** also lists previous versions, snapshots and soft-deleted blobs, and reconciles everything with Azure Monitor, tier by tier (see [Accuracy](how-it-works.md#accuracy)). A scan that stopped early, couldn't list some folders, or is older than Monitor's figure isn't compared: what it missed would look hidden. The same goes for **What changed**, which also compares hidden data only between scans that both measured it.
- **Duplicates:** identical blobs (same size and Content-MD5, 1 MiB and up) and the space their extra copies waste.
- **Data age** by last modified.
- **Account health:** soft delete, versioning, lifecycle rules, last-access tracking, anonymous access, shared-key access, TLS and network rules.

**Sizes** are binary (KiB, MiB, GiB, TiB), as Azure measures and bills storage: a "GB" on an Azure bill is 2³⁰ bytes.

## Export

- **CSV:**
  - folders;
  - every blob, from the index, with its state: current, previous version, snapshot or soft-deleted;
  - file types.
- **HTML report:** self-contained, opens anywhere, read-only, with the same interface, including data health and the Delta table inventory. What needs the live app (reading Delta logs, measuring compression, lifecycle rules) isn't in it.

## Good to know

- **Costs:**
  - Storage estimates are list prices for stored data. They exclude transactions, data transfer, reservations and discounts. Page blobs are priced on their own meter (about three times the Hot rate), as many as Azure Monitor counts for the account; other blobs without a tier at the Hot rate.
  - Billed costs come from Cost Management and need a sign-in that can read them. Cost Management data arrives a few hours late; Azure Monitor capacity about once a day.
- **Gentle on Azure's limits:**
  - Cost Management throttles hard. Wastegate asks it at most once per account every 6 hours, with one query for last month and this month together, and keeps the figures on disk with saved scans. Callers asking at the same time share that query.
  - An answer that runs to several pages is read to its last page. If any page fails, no total is shown, rather than a total from part of the meters.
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

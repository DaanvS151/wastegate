# How it works

[README](../README.md) · [Installing and running](install.md) · [Using Wastegate](guide.md) · [Sign-in and permissions](sign-in.md) · [How it works](how-it-works.md) · [Privacy](privacy.md)

## Safety

- **Local only.** The server listens on `127.0.0.1` only. Each launch makes a random token that the window gets as an HttpOnly, SameSite=Strict cookie, and every request without it is refused. Requests with a foreign `Host` or `Origin` are refused too, which blocks DNS rebinding and cross-site requests.
- **Only its own scripts.** The page's scripts carry a nonce that's new for every page, and its Content-Security-Policy runs nothing else, so a blob name or file content shown on the page can't run script. Saved HTML reports carry the same policy, and they can't reach the network.
- **No stored secrets.** Secrets live in memory for the session only. Wastegate saves just your settings (currency, region, whether to keep scans) and the names of recent connections. Saved scans hold names, sizes and dates, never credentials.
- **Confirmed and recorded changes.**
  - Deletes and tier changes always ask first, list every item, and say whether soft delete can undo them.
  - Every change is written to the action log on this PC as it's made, and History can undo most of them. A change the log can't record isn't made, and an undo that stopped part-way can be run again.
  - The log file is forced to disk every 2 seconds and when an action ends, so closing Wastegate or a crash of it loses no records, and a power cut or Windows crash at most the last 2 seconds of them. History keeps the newest 2,000 actions, and older ones for up to a year while they can still be undone.
  - A delete removes what you reviewed: blobs added or changed since the scan stay.
  - Edits show every change before saving and never overwrite a file someone else changed.
  - Lifecycle rules are simulated before they're applied.
- **Guarded files and data.** Downloads can't write outside the folder you chose, whatever the blob names contain. OneLake data is read-only: the server refuses every change there.
- **Read-only mode.** `--read-only` (or `WASTEGATE_READ_ONLY=1`) makes the server refuse every change, whatever the sign-in allows.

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
- **No half-listed folders.** Dropped connections, throttling and server errors are retried from the same page, and a page that stalls is retried after 90 seconds. A page that ends before its closing tag is retried too, never read as a shorter list.
- **No partial totals.** A Cost Management answer on several pages is read to its last page, or not shown at all. A download that resumes after a broken connection continues only the same blob: if it changed, the download fails rather than mix two versions.

## Speed and footprint

Wastegate lists folders in parallel (128 at a time by default) instead of walking one long flat listing. It backs off on its own when Azure throttles (fewer parallel requests, then more again as answers come back), and parses Azure's XML with a streaming parser written for this one response format, about 15 times faster than Go's standard decoder. Deeper analysis (hidden data, Delta logs, compression, schema drift) is on request, so scans stay fast.

Two kinds of figure, kept apart: **simulated** runs use the test suite's stand-in Blob service with a fixed delay per request (`WASTEGATE_PERF=1 go test -run TestSpeed ./internal/app` repeats them); **real** ones were measured on real Azure data from one PC, so yours will differ with network, region and layout.

| Measured | Where | Result |
|---|---|---|
| Scanning 1 million blobs in 10,200 folders | simulated, 40 ms per request | 3.8 s |
| Scanning one folder of 200,000 blobs (pages must be sequential) | simulated, 40 ms per request | 2.6 s |
| Searching 1 million blobs (index on disk: 31 MiB) | simulated | 0.13–0.18 s |
| Reopening a saved scan of 409,000 blobs | real data | 0.6 s, no Azure calls |
| Comparing two scans of 409,000 blobs | real data | 0.55 s |
| Simulating lifecycle rules on 409,000 blobs | real data | 0.25 s |
| Reading 420 Delta logs | real data | 6.3 s, 1,412 small reads |
| Schema drift over a 9,776-file table | real data | 2 MiB read, 0.35 s |

Folders keep their largest 1,000 blobs by name (`--top-files`), and smaller ones are summed into the folder (every blob stays in the on-disk index). So memory follows the number of folders rather than blobs. Signing in through the Azure CLI takes a few seconds once per session.

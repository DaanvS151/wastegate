"use strict";
{
// ============================================================ basics
const LIVE = !!(BOOT && BOOT.live);
// openName names a connection as people know it: the Fabric item or workspace, or the account.
const openName = c => (c.fabric ? c.fabric.item || c.fabric.workspace : c.account);
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const app = $("#app"), layer = $("#layer");
const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const fmtInt = n => Number(n || 0).toLocaleString("en-US");
const blobs = n => fmtInt(n) + (Number(n) === 1 ? " blob" : " blobs");
function fmtBytes(n) {
  n = Number(n || 0);
  if (n < 1024) return Math.round(n) + " B";
  let f = n;
  for (const u of ["KiB", "MiB", "GiB", "TiB", "PiB"]) { // binary units, as Azure measures and bills
    f /= 1024;
    if (f < 1024 || u === "PB") return (f < 10 ? f.toFixed(2) : f < 100 ? f.toFixed(1) : f.toFixed(0)) + " " + u;
  }
}
const pct = (a, b) => (b > 0 ? (a / b) * 100 : 0);
const fmtPct = p => (p >= 10 ? p.toFixed(0) : p >= 0.1 ? p.toFixed(1) : p > 0 ? "<0.1" : "0") + "%";
const fmtDate = t => (t ? new Date(t * 1000).toLocaleString(undefined, { year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) : "—");
const fmtDay = t => (t ? new Date(t * 1000).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" }) : "—");
function ago(t) {
  if (!t) return "—";
  const s = Date.now() / 1000 - t;
  if (s < 90) return "just now";
  if (s < 5400) return Math.round(s / 60) + " min ago";
  if (s < 129600) return Math.round(s / 3600) + " h ago";
  if (s < 86400 * 45) return Math.round(s / 86400) + " d ago";
  if (s < 86400 * 548) return Math.round(s / (86400 * 30.4)) + " mo ago";
  return (s / (86400 * 365.25)).toFixed(1) + " yr ago";
}
function dur(s) {
  if (s < 1) return Math.round(s * 1000) + " ms";
  if (s < 60) return s.toFixed(s < 10 ? 1 : 0) + " s";
  const m = Math.floor(s / 60);
  return m < 60 ? `${m} min ${Math.round(s % 60)} s` : `${Math.floor(m / 60)} h ${m % 60} min`;
}
function money(v, cur) {
  const f = d => new Intl.NumberFormat(undefined, { style: "currency", currency: cur || "USD", maximumFractionDigits: d });
  try {
    if (v > 0 && v < 0.01) return "< " + f(2).format(0.01); // never show a real cost as free
    return f(v < 100 ? 2 : 0).format(v);
  } catch { return (cur || "") + " " + v.toFixed(2); }
}
// unitPrice keeps the digits small per-GiB prices need: Archive is about $0.002, not $0.00.
function unitPrice(v, cur) {
  try { return new Intl.NumberFormat(undefined, { style: "currency", currency: cur || "USD", maximumSignificantDigits: v < 1 ? 2 : 3 }).format(v); }
  catch { return (cur || "") + " " + v; }
}
const TIERS = ["No tier", "Hot", "Cool", "Cold", "Archive", "Other tier"];
const BTYPES = ["Block blob", "Page blob", "Append blob"];
const AGE_SHORT = ["< 30 d", "1–3 mo", "3–6 mo", "6–12 mo", "1–2 yr", "> 2 yr"];
const Z6 = [0, 0, 0, 0, 0, 0], Z4 = [0, 0, 0, 0];
const sum = a => (a || []).reduce((x, y) => x + y, 0);
// signed bytes: "−1.20 GiB", "+340 MiB"
const fmtDelta = n => (n < 0 ? "−" : n > 0 ? "+" : "") + fmtBytes(Math.abs(n));
const exact = n => fmtInt(n) + " bytes";
const signedInt = n => (n < 0 ? "−" : n > 0 ? "+" : "") + fmtInt(Math.abs(n));
const HIDDEN_ALL = "versions,snapshots,deleted";
// Azure Monitor counts 200 bytes per item (blob, version, snapshot) beyond its
// content. Measured: on a flat-namespace account the listing plus 200 bytes per
// blob equals Monitor to the byte; not documented by Microsoft.
const ITEM_OVERHEAD = 200;
// monTime is when Azure Monitor last measured: its value changes about once a
// day and repeats hourly in between, so the change, not the latest point, dates it.
const monTime = mon => Date.parse(mon.changed || mon.at || "") / 1000 || 0;
const debounce = (fn, ms) => { let t; return (...a) => { clearTimeout(t); t = setTimeout(() => fn(...a), ms); }; };

// ============================================================ icons (24px stroke)
const ICONS = {
  undo: "M9 14 4 9l5-5|M4 9h10.5a5.5 5.5 0 0 1 0 11H11",
  pen: "M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z",
  folder: "M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.2h7.5A2.5 2.5 0 0 1 21 9.7v7.8a2.5 2.5 0 0 1-2.5 2.5h-13A2.5 2.5 0 0 1 3 17.5z",
  file: "M14 3H7.5A2.5 2.5 0 0 0 5 5.5v13A2.5 2.5 0 0 0 7.5 21h9a2.5 2.5 0 0 0 2.5-2.5V8z|M14 3v5h5",
  box: "M3.5 7.5 12 3.5l8.5 4v9L12 20.5l-8.5-4z|M3.5 7.5 12 11.5l8.5-4|M12 11.5v9",
  db: "M4 6.5C4 4.8 7.6 3.5 12 3.5s8 1.3 8 3-3.6 3-8 3-8-1.3-8-3z|M4 6.5v11c0 1.7 3.6 3 8 3s8-1.3 8-3v-11|M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3",
  search: "M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13z|m20 20-4.8-4.8",
  refresh: "M20 12a8 8 0 1 1-2.6-5.9|M20 4v5h-5",
  download: "M12 4v11|m7 10.5 5 5 5-5|M5 20h14",
  trash: "M4 7h16|M9.5 7V4.5h5V7|M6.5 7l1 13h9l1-13|M10 11v5.5|M14 11v5.5",
  layers: "m12 3.5 8.5 4.5-8.5 4.5L3.5 8z|m3.5 12.5 8.5 4.5 8.5-4.5|m3.5 16.5 8.5 4.5 8.5-4.5",
  info: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z|M12 11v5.5|M12 7.6v.4",
  copy: "M9 9h10.5v10.5H9z|M15 9V4.5H4.5V15H9",
  link: "M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1|M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1",
  ext: "M14 4h6v6|M20 4l-9 9|M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5",
  right: "m9 6 6 6-6 6",
  down: "m6 9 6 6 6-6",
  left: "m15 6-6 6 6 6",
  x: "M6 6l12 12|M18 6 6 18",
  panel: "M4 5h16a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1z|M15 5v14",
  upload: "M12 16V4|m7 9 5-5 5 5|M4 16v2.5A1.5 1.5 0 0 0 5.5 20h13a1.5 1.5 0 0 0 1.5-1.5V16",
  bars: "M5 20V11|M12 20V5|M19 20v-6",
  check: "m5 12.5 4.5 4.5L19 7",
  alert: "M12 3.5 21.5 20h-19z|M12 10v4.5|M12 17.2v.3",
  clock: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z|M12 7.5V12l3 2",
  filter: "M4 5h16l-6.2 7.5V19l-3.6-1.8v-4.7z",
  more: "M5 12h.01|M12 12h.01|M19 12h.01",
  key: "M14.5 4a5.5 5.5 0 1 1-4.8 8.2L3.5 18.5V21H7v-2.5h2.5V16H12l1-1|M16.5 7.5h.01",
  user: "M12 3.5a4 4 0 1 0 0 8 4 4 0 0 0 0-8z|M4.5 20.5c1.2-3.4 4.2-5.5 7.5-5.5s6.3 2.1 7.5 5.5",
  shield: "M12 3 19.5 6v5.5c0 4.7-3.2 8.1-7.5 9.5-4.3-1.4-7.5-4.8-7.5-9.5V6z",
  globe: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18z|M3 12h18|M12 3c2.5 2.7 3.8 5.7 3.8 9s-1.3 6.3-3.8 9c-2.5-2.7-3.8-5.7-3.8-9S9.5 5.7 12 3z",
  term: "M4 5h16v14H4z|m7.5 9.5 3 2.5-3 2.5|M12.5 15h4",
  play: "M7 4.5v15l12-7.5z",
  stop: "M6.5 6.5h11v11h-11z",
  pie: "M12 3v9h9|M20.5 15.5A9 9 0 1 1 8.5 3.7",
  list: "M9 6h11|M9 12h11|M9 18h11|M4.5 6h.01|M4.5 12h.01|M4.5 18h.01",
  pulse: "M3 12h4l3-7 4 14 3-7h4",
  tag: "M3.5 12.5V4.5a1 1 0 0 1 1-1h8L21 12l-8.5 8.5z|M8 8h.01",
  grid: "M4 4h7v7H4z|M13 4h7v4h-7z|M13 10h7v10h-7z|M4 13h7v7H4z",
  zoom: "M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13z|m20 20-4.8-4.8|M10.5 8v5|M8 10.5h5",
  cloud: "M7 18.5a4.5 4.5 0 0 1-.6-9 6 6 0 0 1 11.4 1.6A3.8 3.8 0 0 1 17.5 18.5z",
  lock: "M6 10.5h12V20H6z|M8.5 10.5V7.5a3.5 3.5 0 0 1 7 0v3",
  cert: "M5 4h14v11H5z|M8 8h8|M8 11h5|M14 15l-1 5 2.5-1.5L18 20l-1-5",
  sparkle: "M12 3v4|M12 17v4|M3 12h4|M17 12h4|m5.6 5.6 2.8 2.8|m15.6 15.6 2.8 2.8|m5.6 18.4 2.8-2.8|m15.6 8.4 2.8-2.8",
  coins: "M9 7.5c0-1.4 2.2-2.5 5-2.5s5 1.1 5 2.5-2.2 2.5-5 2.5-5-1.1-5-2.5z|M9 7.5v4c0 1.4 2.2 2.5 5 2.5s5-1.1 5-2.5v-4|M5 12.5c0-1.4 2.2-2.5 5-2.5|M5 12.5v4c0 1.4 2.2 2.5 5 2.5s5-1.1 5-2.5v-1",
  dup: "M8 8h11v11H8z|M5 16V5h11",
  folderOpen: "M3 7.5A2.5 2.5 0 0 1 5.5 5H9l2 2.2h7.5A2.5 2.5 0 0 1 21 9.7V11|M3 17.5 5.6 11h16l-2.8 7.5a2.5 2.5 0 0 1-2.3 1.5H5.5A2.5 2.5 0 0 1 3 17.5z",
};
const ic = (n, c = "") => `<svg class="ic ${c}" viewBox="0 0 24 24" aria-hidden="true">${(ICONS[n] || "").split("|").map(d => `<path d="${d}"/>`).join("")}</svg>`;
const logo = `<span class="wordmark" role="img" aria-label="Wastegate"></span>`;
// The turbo from the logo: its wheel spools while a scan runs.
function turboSVG(size) {
  const blade = "M3 -7 C 11 -11 21 -10 28 -3 C 21 -3 14 0 9 7 C 8 2 6 -3 3 -7 Z";
  const blades = [0, 1, 2, 3, 4, 5].map(i => `<path d="${blade}" transform="rotate(${i * 60})"/>`).join("");
  return `<svg class="turbo" width="${size}" height="${size}" viewBox="-64 -64 128 128" aria-hidden="true">
    <circle r="60" fill="#16181b"/><circle r="52" fill="#f8f8f8"/><circle r="39" fill="#16181b"/>
    <g class="wheel" fill="#f8f8f8">${blades}<circle r="8" fill="#16181b" stroke="#f8f8f8" stroke-width="3"/></g></svg>`;
}
// A tachometer for requests per second, with a redline near the top of the scale.
const G = { cx: 110, cy: 100, r: 84, from: 150, sweep: 240 };
const gp = (deg, r = G.r) => { const a = (deg * Math.PI) / 180; return [(G.cx + r * Math.cos(a)).toFixed(1), (G.cy + r * Math.sin(a)).toFixed(1)]; };
const garc = (f0, f1) => { const a = gp(G.from + G.sweep * f0), b = gp(G.from + G.sweep * f1); return `M${a} A${G.r} ${G.r} 0 ${(f1 - f0) * G.sweep > 180 ? 1 : 0} 1 ${b}`; };
const GLEN = (G.r * G.sweep * Math.PI) / 180;
function gaugeSVG() {
  const ticks = Array.from({ length: 9 }, (_, i) => { const d = G.from + i * 30, [x1, y1] = gp(d, G.r - 16), [x2, y2] = gp(d, G.r - 9); return `<line class="tick" x1="${x1}" y1="${y1}" x2="${x2}" y2="${y2}" stroke-width="${i % 4 ? 1 : 2}"/>`; }).join("");
  const lbl = i => { const [x, y] = gp(G.from + i * 120, G.r + 15); return `<text id="gl${i}" x="${x}" y="${y}" text-anchor="middle" dominant-baseline="middle"></text>`; };
  return `<svg class="gauge" viewBox="0 -12 220 172" role="img" aria-label="Requests per second">
    <path class="track" d="${garc(0, 1)}" fill="none" stroke-width="10" stroke-linecap="round"/>
    <path class="red" d="${garc(0.85, 1)}" fill="none" stroke-width="10"/>
    <path class="val" id="gval" d="${garc(0, 1)}" fill="none" stroke-width="10" stroke-linecap="round" stroke-dasharray="0 ${GLEN}"/>
    ${ticks}${lbl(0)}${lbl(1)}${lbl(2)}
    <line class="needle" id="gneedle" x1="${G.cx}" y1="${G.cy}" x2="${G.cx + G.r - 20}" y2="${G.cy}" stroke-width="3" stroke-linecap="round" style="transform-origin:${G.cx}px ${G.cy}px;transform:rotate(${G.from}deg)"/>
    <circle cx="${G.cx}" cy="${G.cy}" r="6" fill="var(--ink)"/>
    <text class="read" id="gread" x="${G.cx}" y="${G.cy + 42}" text-anchor="middle">0</text>
    <text x="${G.cx}" y="${G.cy + 57}" text-anchor="middle">requests / s</text></svg>`;
}
const niceMax = v => [200, 500, 1000, 2000, 5000, 10000, 20000, 50000].find(n => n >= v) || v;
function setGauge(rate) {
  const g = S.gauge || (S.gauge = { max: 200, low: 0 });
  if (rate > g.max * 0.8) { g.max = niceMax(rate * 1.3); g.low = 0; }
  else if (g.max > 200 && rate < g.max * 0.2) { if (++g.low >= 4) { g.max = Math.max(200, niceMax(rate * 1.6)); g.low = 0; } }
  else g.low = 0;
  const f = Math.min(1, rate / g.max);
  const val = $("#gval"), needle = $("#gneedle");
  if (!val) return;
  val.setAttribute("stroke-dasharray", `${(GLEN * f).toFixed(1)} ${GLEN}`);
  needle.style.transform = `rotate(${G.from + G.sweep * f}deg)`;
  $("#gread").textContent = fmtInt(Math.round(rate));
  [0, g.max / 2, g.max].forEach((v, i) => ($("#gl" + i).textContent = v >= 1000 ? v / 1000 + "k" : v));
}

// ============================================================ state
const S = {
  st: null, screen: null, data: null, meta: null, conn: null, root: null, focus: null, sel: null,
  tab: "explorer", mode: "type", selExt: null, rev: -1, topExts: [],
  accounts: null, accountsErr: "", accQuery: "", accSub: "", accKind: "", accSort: "name",
  method: null, prices: null, props: new Map(), caps: new Map(),
  ff: { q: "", exts: "", tier: "", size: "", mod: "", scope: "all", sort: "size", state: "" }, fr: null, fsel: new Map(),
  scanProg: null, hiddenNotes: new Set(), det: loadDet(), detStale: false,
};
let C = {};
function readColors() {
  const cs = getComputedStyle(document.documentElement);
  for (const k of ["panel", "ink", "ink2", "ink3", "line", "s1", "s2", "s3", "t1", "t2", "t3", "t4", "nt", "ntl", "a1", "a2", "a3", "a4", "a5", "file", "rest", "dir", "dirsmall", "frame", "accent"])
    C[k] = cs.getPropertyValue("--" + k).trim();
  hatchPattern = null;
}
let hatchPattern = null;
readColors();

// ============================================================ server
async function api(path, body) {
  const res = await fetch(path, body === undefined ? { cache: "no-store" } : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  let data = null;
  try { data = await res.json(); } catch {}
  if (!res.ok) throw new Error((data && data.error) || `HTTP ${res.status}`);
  return data;
}
async function refreshState() {
  S.st = await api("/api/state");
  route();
}
function connectEvents() {
  const es = new EventSource("/api/events");
  es.onmessage = e => { try { onEvent(JSON.parse(e.data)); } catch (err) { console.error(err); } };
  es.onerror = () => {};
}
const reloadTree = debounce(() => loadTree(), 250);
function onEvent(m) {
  switch (m.type) {
    case "auth": refreshState(); break;
    case "conn": refreshState().then(() => {
      const c = S.st && S.st.conn;
      if (c && S.conn && c.account === S.conn.account) {
        S.conn = { ...S.conn, ...c };
        if (S.screen === "main" && S.root) { renderStrip(); renderNotes(); if (S.tab === "insights") renderInsights(); }
      }
    }); break;
    case "accounts": if (S.screen === "picker") loadAccounts(); break;
    case "fabric": if (S.screen === "picker" && S.fab) loadFabric(); break;
    case "scan":
      if (m.phase === "progress") { S.scanProg = m; updateScanProgress(); }
      else if (m.phase === "start") { S.scanProg = { blobs: 0, bytes: 0, folders: 0, requests: 0, seconds: 0 }; refreshState(); }
      else {
        S.scanProg = null; refreshState();
        // The account won't list its containers: a container given to this sign-in can still be opened by name.
        if (m.error && m.kind === "list-refused") { const c = S.st && S.st.conn; toast(m.error, "alert", "Open a container…", () => scanDialog(c ? { name: c.account, id: c.info ? c.info.id : "" } : null)); }
        else if (m.error) toast(m.error, "alert");
      }
      break;
    case "tree": reloadTree(); break;
    case "saved": if (S.meta) { S.meta.saved = true; if (S.tab === "insights") renderInsights(); } break;
    case "job": onJob(m); break;
    case "actions": if (S.tab === "activity") loadHistory(); break;
  }
}

// ============================================================ routing
// route picks the screen: where the user navigated to (S.nav), otherwise what
// the session's state calls for.
function route() {
  const st = S.st;
  if (!st) return;
  if (LIVE && st.conn) S.conn = st.conn;
  const wasOK = S.authOK;
  S.authOK = !!st.auth.entra;
  if (S.nav === "signin" && S.authOK && !wasOK) S.nav = "picker"; // just signed in
  let want = S.nav;
  if (!want) want = st.scan.running && !st.hasTree ? "scanning" : st.hasTree ? "main" : S.authOK ? "picker" : "signin";
  if (want === "main" && !st.hasTree) want = st.scan.running ? "scanning" : S.authOK ? "picker" : "signin";
  show(want);
  if (want === "main" && st.rev !== S.rev) loadTree();
}
function go(screen) { S.nav = screen === "main" ? null : screen; route(); }
function show(screen) {
  const changed = S.screen !== screen;
  S.screen = screen;
  if (screen === "signin") { if (changed || !$("#mform")) renderSignin(); else renderMethodForm(); }
  else if (screen === "picker") { if (changed) renderPicker(); else renderPickerHead(); if (changed || !S.accounts) loadAccounts(); }
  else if (screen === "scanning") renderScanning();
  else if (screen === "main") { if (changed || !$("#mainShell")) buildMain(); else renderChrome(); }
}

// ============================================================ top bar
function initials(id) {
  const n = (id && (id.name || id.user)) || "?";
  return n.split(/[\s@._-]+/).filter(Boolean).slice(0, 2).map(w => w[0].toUpperCase()).join("");
}
function whoHTML() {
  const id = S.st && S.st.auth.identity;
  return (RO() ? `<span class="ro" title="Started read-only: nothing in Azure is changed, whatever the sign-in allows">${ic("lock")}Read-only</span>` : "") + (id ? `<button class="who" id="whoBtn" title="${esc(id.name)} · ${esc(id.user)}">${esc(initials(id))}</button>`
    : S.st && S.st.auth.method ? `<button class="btn ghost sm" id="whoBtn">${ic("key")}${esc(S.st.auth.methodName)}</button>`
    : `<button class="btn ghost iconbtn" id="aboutBtn" title="About Wastegate">${ic("info")}</button>`);
}
function topBar(extra = "") {
  return `<header class="top"><div class="brand">${logo}</div>${extra}<div class="grow"></div>${whoHTML()}</header>`;
}
function wireWho() {
  if ($("#aboutBtn")) $("#aboutBtn").onclick = aboutDialog;
  const b = $("#whoBtn");
  if (!b) return;
  b.onclick = e => {
    const a = S.st.auth;
    menu(e.currentTarget, [
      { label: a.identity ? `${a.identity.name}` : a.methodName, icon: "user", disabled: true },
      a.identity ? { label: a.identity.user + (a.identity.tenant ? " · tenant " + a.identity.tenant.slice(0, 8) + "…" : ""), disabled: true } : null,
      { label: "Signed in with " + (a.methodName || "—"), disabled: true },
      "-",
      a.entra ? { label: "Storage accounts", icon: "db", action: () => go("picker") } : null,
      { label: "Use a different sign-in", icon: "key", action: () => { S.method = null; go("signin"); } },
      { label: "Sign out", icon: "x", action: async () => { await api("/api/signout", {}); S.method = null; go("signin"); refreshState(); } },
      "-",
      { label: "About Wastegate", icon: "info", action: aboutDialog },
    ]);
  };
}

// ============================================================ sign-in screen
const METHODS = [
  { id: "cli", icon: "term", name: "Azure CLI", desc: "Use your az login session", entra: true },
  { id: "browser", icon: "globe", name: "Browser sign-in", desc: "Sign in with your Microsoft account", entra: true },
  { id: "device", icon: "key", name: "Device code", desc: "Sign in on another device", entra: true },
  { id: "powershell", icon: "term", name: "Azure PowerShell", desc: "Use Connect-AzAccount", entra: true },
  { id: "azd", icon: "term", name: "Azure Developer CLI", desc: "Use azd auth login", entra: true },
  { id: "sp", icon: "shield", name: "Service principal", desc: "App ID and client secret", entra: true },
  { id: "cert", icon: "cert", name: "Certificate", desc: "App ID and certificate file", entra: true },
  { id: "mi", icon: "cloud", name: "Managed identity", desc: "On an Azure VM or service", entra: true },
  { id: "default", icon: "sparkle", name: "Automatic", desc: "Environment, then CLI and others", entra: true },
  { id: "key", icon: "lock", name: "Account key", desc: "One account, full access", entra: false },
  { id: "sas", icon: "link", name: "SAS token or URL", desc: "Scoped, time-limited access", entra: false },
  { id: "conn", icon: "db", name: "Connection string", desc: "Key or SAS in one string", entra: false },
  { id: "anon", icon: "globe", name: "Public container", desc: "Anonymous, read-only", entra: false },
];
function renderSignin() {
  const st = S.st, a = st.auth;
  if (!S.method) S.method = a.method && !a.entra && a.method !== "" ? a.method : (st.tools && st.tools.cli ? "cli" : "browser");
  // The two common sign-ins lead; single-account options follow; the rest fold away.
  const rec = st.tools && st.tools.cli ? "cli" : "browser";
  const card = (m, big) => `<button class="method ${big ? "big" : ""} ${S.method === m.id ? "on" : ""}" data-m="${m.id}">${ic(m.icon)}<span><b>${esc(m.name)}${big && m.id === rec ? `<span class="tag">recommended</span>` : ""}</b><small>${esc(m.desc)}${m.id === "cli" && st.tools && st.tools.cli ? " · installed" : ""}</small></span></button>`;
  const common = ["cli", "browser"].map(id => METHODS.find(m => m.id === id));
  const more = METHODS.filter(m => m.entra && !["cli", "browser"].includes(m.id));
  app.innerHTML = topBar() + `<div class="screen"><div class="screen-in">
    <div class="brandhero"><span class="wordmark lg" role="img" aria-label="Wastegate"></span>
      <p><b>Vent the excess.</b> See what fills your Azure Storage and Microsoft Fabric OneLake and what it costs, then download, re-tier or clear it out.</p></div>
    <div class="hero"><h1>Connect to Azure Storage</h1>
      <p>Sign in to see every storage account and Fabric workspace you can access, or connect to one account with a key, SAS or connection string. Nothing is stored except the names of recent connections.</p></div>
    <div class="signin">
      <div class="methods">
        <div><h4>Sign in with Microsoft Entra ID: every account and Fabric workspace you can access</h4><div class="mgrid">${common.map(m => card(m, true)).join("")}</div></div>
        <div><h4>Connect to one storage account</h4><div class="mgrid">${METHODS.filter(m => !m.entra).map(m => card(m)).join("")}</div></div>
        <details class="more-methods" ${more.some(m => m.id === S.method) ? "open" : ""}><summary>${ic("right", "chev")}More ways to sign in<span class="muted">device code, PowerShell, service principal, managed identity…</span></summary><div class="mgrid">${more.map(m => card(m)).join("")}</div></details>
      </div>
      <form class="mform" id="mform" autocomplete="off"></form>
    </div>
    ${recentHTML()}
  </div></div>`;
  wireWho();
  $$(".method").forEach(b => (b.onclick = () => { S.method = b.dataset.m; renderSignin(); }));
  renderMethodForm();
  wireRecent();
}
function field(id, label, opts = {}) {
  const t = opts.type || "text";
  const input = t === "textarea" ? `<textarea class="input" id="${id}" placeholder="${esc(opts.ph || "")}">${esc(opts.value || "")}</textarea>`
    : `<input class="input" id="${id}" type="${t}" placeholder="${esc(opts.ph || "")}" value="${esc(opts.value || "")}" ${opts.req ? "required" : ""}>`;
  return `<label class="field">${esc(label)}${opts.hint ? ` <span class="hint">${esc(opts.hint)}</span>` : ""}${input}</label>`;
}
function renderMethodForm() {
  const f = $("#mform"), a = S.st.auth, m = METHODS.find(x => x.id === S.method);
  const busy = a.signingIn && a.method === S.method;
  const keep = {};
  $$("input, textarea", f).forEach(i => { if (i.id && i.value) keep[i.id] = i.value; });
  const advOpen = !!($("#mAdv") && $("#mAdv").open);
  let body = "";
  const every = "Wastegate then lists the storage accounts and Fabric workspaces in every directory you belong to.";
  const tenant = field("fTenant", "Tenant ID", { hint: "this directory only", ph: "contoso.onmicrosoft.com or tenant GUID" });
  const adv = (inner, note) => `<details class="sec" id="mAdv"><summary>${ic("right", "chev")}Advanced</summary><div style="display:grid;gap:10px">${inner}<p class="faint" style="margin:0">${note || "A tenant ID signs in to that directory alone."}</p></div></details>`;
  const scope = `<details><summary class="muted" style="cursor:pointer">Limit the scan to a container or folder</summary><div style="display:grid;gap:10px;margin-top:10px">${field("fCont", "Container", { hint: "optional" })}${field("fPrefix", "Folder", { hint: "optional" })}</div></details>`;
  switch (S.method) {
    case "cli": body = `<p class="muted">Uses the account you signed in with <code>az login</code>${S.st.tools && S.st.tools.cli ? "" : ". The Azure CLI wasn't found on this PC"}. ${every}</p>${adv(tenant)}`; break;
    case "browser": body = `<p class="muted">Opens your web browser to sign in with your Microsoft work or school account. ${every}</p>${adv(tenant + field("fClient", "Application (client) ID", { hint: "only if your organization blocks the default sign-in app" }), "A tenant ID signs in to that directory alone. A personal Microsoft account needs the ID of the directory it was added to.")}`; break;
    case "device": body = `<p class="muted">Shows a code to enter at microsoft.com/devicelogin from any device. ${every}</p>${adv(tenant)}`; break;
    case "powershell": body = `<p class="muted">Uses the account from <code>Connect-AzAccount</code>. ${every}</p>${adv(tenant)}`; break;
    case "azd": body = `<p class="muted">Uses the account from <code>azd auth login</code>. ${every}</p>${adv(tenant)}`; break;
    case "sp": body = field("fTenant", "Tenant ID", { req: true }) + field("fClient", "Application (client) ID", { req: true }) + field("fSecret", "Client secret", { type: "password", req: true }); break;
    case "cert": body = field("fTenant", "Tenant ID", { req: true }) + field("fClient", "Application (client) ID", { req: true }) + field("fCert", "Certificate file", { ph: "C:\\certs\\app.pem or .pfx", req: true }); break;
    case "mi": body = `<p class="muted">Only works when Wastegate runs on an Azure VM, App Service, Container App or similar.</p>${field("fClient", "Client ID", { hint: "for a user-assigned identity" })}`; break;
    case "default": body = `<p class="muted">Tries environment variables, workload identity, managed identity, Azure CLI, PowerShell and Developer CLI in turn.</p>${adv(tenant)}`; break;
    case "key": body = field("fAccount", "Storage account name", { req: true, ph: "mystorageaccount" }) + field("fKey", "Account key", { type: "password", req: true }) + scope; break;
    case "sas": body = field("fSas", "SAS URL or token", { type: "textarea", req: true, ph: "https://account.blob.core.windows.net/?sv=…  or  sv=…&sig=…" }) + field("fAccount", "Storage account name", { hint: "only for a bare token" }) + scope; break;
    case "conn": body = field("fConn", "Connection string", { type: "textarea", req: true, ph: "DefaultEndpointsProtocol=https;AccountName=…;AccountKey=…" }) + scope; break;
    case "anon": body = field("fUrl", "Container address", { req: true, ph: "https://account.blob.core.windows.net/container" }) + `<p class="muted" style="margin:0">For a container whose owner allows anonymous access to the container itself, so it can be listed. Read-only: nothing can be changed without signing in.</p>`; break;
  }
  const err = (a.error && a.method === S.method ? `<div class="err">${esc(a.error)}</div>` : "")
    + (S.st.scanErr && !a.signingIn ? `<div class="err">Couldn't scan${S.st.conn ? " " + esc(openName(S.st.conn)) : ""}: ${esc(S.st.scanErr)}</div>` : "");
  const dc = a.deviceCode && S.method === "device" ? `<div class="devcode"><span>Go to <b>${esc(a.deviceCode.url)}</b> and enter</span><code>${esc(a.deviceCode.code)}</code><div style="display:flex;gap:8px"><button type="button" class="btn sm" id="dcCopy">${ic("copy")}Copy code</button><button type="button" class="btn sm" id="dcOpen">${ic("ext")}Open page</button></div></div>` : "";
  const waiting = busy ? `<div class="callout"><span class="spinner"></span><span>${S.method === "browser" ? "Finish signing in in the browser window that opened." : S.method === "device" ? "Waiting for you to enter the code…" : "Signing in…"}</span></div>` : "";
  const ok = a.entra && a.method === S.method && a.identity ? `<div class="callout ok">${ic("check")}<span>Signed in as <b>${esc(a.identity.name)}</b></span><button type="button" class="btn sm primary" style="margin-left:auto" id="toPicker">Choose an account</button></div>` : "";
  f.innerHTML = `<h3>${esc(m.name)}</h3>${body}${err}${dc}${waiting}${ok}
    <div style="display:flex;gap:8px;justify-content:flex-end"><button class="btn primary" id="mGo" ${busy ? "disabled" : ""}>${m.entra ? "Sign in" : "Connect and scan"}</button></div>`;
  for (const [id, v] of Object.entries(keep)) { const el = $("#" + id, f); if (el && !el.value) el.value = v; }
  if ($("#mAdv") && (advOpen || val("fTenant") || val("fClient"))) $("#mAdv").open = true;
  f.onsubmit = e => { e.preventDefault(); doSignin(); };
  if ($("#dcCopy")) $("#dcCopy").onclick = () => copy(a.deviceCode.code);
  if ($("#dcOpen")) $("#dcOpen").onclick = () => window.open(a.deviceCode.url, "_blank");
  if ($("#toPicker")) $("#toPicker").onclick = () => go("picker");
}
const val = id => ($("#" + id) ? $("#" + id).value.trim() : "");
async function doSignin() {
  const m = S.method;
  const spec = { method: m, tenant: val("fTenant"), clientId: val("fClient"), secret: val("fSecret"), certPath: val("fCert"),
    account: val("fAccount").toLowerCase(), key: val("fKey"), sas: val("fSas"), conn: val("fConn"), url: val("fUrl") };
  try {
    await api("/api/signin", spec);
    if (["key", "sas", "conn", "anon"].includes(m)) {
      await startScan({ account: spec.account, container: val("fCont"), prefix: val("fPrefix") });
      return;
    }
    await refreshState();
  } catch (e) { toast(e.message, "alert"); }
}
function recentHTML() {
  const rec = (S.st && S.st.recent) || [];
  if (!rec.length) return "";
  return `<div class="recent"><h4>Recent</h4><div class="rgrid">${rec.slice(0, 6).map((r, i) =>
    `<button class="rcard" data-i="${i}"><b>${r.fabric ? `${esc(r.fabric.workspace)}${r.fabric.item ? `<span class="muted"> / ${esc(r.fabric.item)} · ${esc(r.fabric.type)}</span>` : ""}` : `${esc(r.account)}${r.container ? `<span class="muted"> / ${esc(r.container)}${r.prefix ? "/" + esc(r.prefix) : ""}</span>` : ""}`}</b><span class="faint">${esc((METHODS.find(m => m.id === r.method) || {}).name || r.method)} · ${esc(ago(Date.parse(r.used) / 1000))}</span></button>`).join("")}</div></div>`;
}
function wireRecent() {
  $$(".rcard").forEach(b => (b.onclick = async () => {
    const r = S.st.recent[+b.dataset.i], a = S.st.auth;
    if (r.method === "anon") { // no secret to ask for: open the public container again
      try { await api("/api/signin", { method: "anon", url: `https://${r.account}.blob.core.windows.net/${r.container}` }); } catch (e) { toast(e.message, "alert"); return; }
      startScan({ container: r.container, prefix: r.prefix, saved: true });
      return;
    }
    if (["key", "sas", "conn"].includes(r.method) && a.method !== r.method) {
      S.method = r.method; go("signin");
      if ($("#fAccount")) $("#fAccount").value = r.account;
      if ($("#fCont")) $("#fCont").value = r.container || "";
      return;
    }
    if (!a.entra && !["key", "sas", "conn"].includes(r.method)) { await api("/api/signin", { method: r.method, tenant: r.tenant, clientId: r.clientId }).catch(e => toast(e.message, "alert")); }
    startScan(r.fabric ? { fabric: r.fabric, saved: true } : { account: r.account, id: r.id, container: r.container, prefix: r.prefix, saved: true });
  }));
}


// ---------- Microsoft Fabric: workspaces and their OneLake items ----------
const FAB_ICONS = { Lakehouse: "folder", Warehouse: "db", KQLDatabase: "pulse", MirroredDatabase: "dup", SQLDatabase: "db" };
async function loadFabric(refresh) {
  if (!S.st.auth.entra) { S.fab = { error: "Sign in with Microsoft Entra ID to list Fabric workspaces." }; renderAccList(); return; }
  const was = S.fab || {};
  S.fab = { loading: true, ws: was.ws, dirs: was.dirs, items: was.items || {}, open: was.open || {} };
  try {
    const r = await api("/api/fabric/workspaces" + (refresh ? "?refresh=1" : ""));
    S.fab.dirs = r.directories || []; S.fab.error = r.error || ""; S.fab.listing = !!r.listing;
    S.fab.ws = r.listing && !(r.workspaces || []).length ? null : r.workspaces || [];
  }
  catch (e) { S.fab.error = e.message; }
  S.fab.loading = false;
  if (S.screen === "picker") { renderPickerHead(); renderAccList(); }
}
async function loadFabricItems(ws) {
  S.fab.items[ws.id] = { loading: true };
  renderAccList();
  try { S.fab.items[ws.id] = { list: (await api("/api/fabric/items?ws=" + encodeURIComponent(ws.id))).items || [] }; }
  catch (e) { S.fab.items[ws.id] = { error: e.message }; }
  if (S.screen === "picker") renderAccList();
}
function renderFabList(box) {
  const f = S.fab;
  if (!f || !f.ws && (f.loading || f.listing)) { box.innerHTML = `<div class="acc-list"><div class="empty"><span class="spinner"></span>Finding Fabric workspaces…</div></div>`; if (!f) loadFabric(); return; }
  if (f.error && !(f.ws || []).length) { box.innerHTML = `<div class="err">${esc(f.error)}</div>`; return; }
  const q = S.accQuery.toLowerCase().trim();
  const match = s => !q || q.split(/\s+/).every(w => s.toLowerCase().includes(w));
  const ws = (f.ws || []).filter(w => (S.fabAll || w.capacityId) && (match(w.name + " " + dirName(w.tenant, f.dirs)) || ((f.items[w.id] || {}).list || []).some(it => match(it.name))));
  const hidden = (f.ws || []).filter(w => !w.capacityId).length;
  const cur = S.st.conn && S.st.conn.fabric;
  box.innerHTML = `<p class="faint" style="margin:0 0 8px">OneLake data is read-only here: scans, previews, Delta logs and downloads. ${hidden && !S.fabAll ? `${fmtInt(hidden)} workspaces without a Fabric capacity hold no OneLake data and are hidden. <a class="dlink" id="fabAll">Show them</a>` : ""}</p>
    <div class="acc-list">${ws.length ? ws.map(w => {
    const st = f.items[w.id], open = f.open[w.id];
    const items = open && st && st.list ? st.list.filter(it => match(it.name) || match(w.name)) : [];
    return `<div class="acc fab-ws" data-ws="${esc(w.id)}">
      <span class="badge">${ic("box", "lg")}</span>
      <div><div class="name">${esc(w.name)}${cur && cur.workspaceId === w.id && !cur.itemId ? `<span class="pill good">open</span>` : ""}${w.type === "Personal" ? `<span class="pill">personal</span>` : ""}</div>
        <div class="sub">${w.capacityId ? `${esc(w.capacity || "Fabric capacity")}${w.sku ? " · " + esc(w.sku) : ""}` : "No Fabric capacity"}${(f.dirs || []).length > 1 ? " · " + esc(dirName(w.tenant, f.dirs)) : ""}</div></div>
      <div class="sub2"><div>${esc(w.location || w.region || "")}</div></div>
      <div class="cap"></div>
      <div class="acts">${w.capacityId ? `<button class="btn sm" data-wsopen="${esc(w.id)}">${ic(open ? "down" : "right")}${open ? "Hide items" : "Items"}</button><button class="btn sm" data-wsscan="${esc(w.id)}" title="Scan every item in the workspace">${ic("play")}Scan workspace</button>` : ""}</div>
    </div>
    ${open ? `<div class="fab-items">${!st || st.loading ? `<div class="empty"><span class="spinner"></span>Listing items…</div>` : st.error ? `<div class="err">${esc(st.error)}</div>` : items.length ? items.map(it => `<div class="acc fab-item">
      <span class="badge">${ic(FAB_ICONS[it.type] || "db")}</span>
      <div><div class="name">${esc(it.name)}<span class="pill accent">${esc(it.type)}</span>${cur && cur.itemId === it.id ? `<span class="pill good">open</span>` : ""}</div>${it.description ? `<div class="sub">${esc(it.description)}</div>` : ""}</div>
      <div></div><div></div>
      <div class="acts"><button class="btn sm" data-itscan="${esc(w.id)}|${esc(it.id)}">${ic("play")}Scan</button></div></div>`).join("") : `<div class="empty">No items with OneLake data.</div>`}</div>` : ""}`;
  }).join("") : `<div class="empty">${ic("search")}No Fabric workspaces match.</div>`}</div>`;
  const wsOf = id => f.ws.find(w => w.id === id);
  const target = (w, it) => ({ workspaceId: w.id, workspace: w.name, itemId: it ? it.id : "", item: it ? it.name : "", type: it ? it.type : "", region: w.region || "", tenant: w.tenant || "" });
  $("#fabAll", box) && ($("#fabAll", box).onclick = () => { S.fabAll = true; renderAccList(); });
  $$("[data-wsopen]", box).forEach(b => (b.onclick = () => { const w = wsOf(b.dataset.wsopen); f.open[w.id] = !f.open[w.id]; if (f.open[w.id] && !f.items[w.id]) loadFabricItems(w); else renderAccList(); }));
  $$("[data-wsscan]", box).forEach(b => (b.onclick = () => startScan({ fabric: target(wsOf(b.dataset.wsscan)) })));
  $$("[data-itscan]", box).forEach(b => (b.onclick = () => { const [wid, iid] = b.dataset.itscan.split("|"), w = wsOf(wid); startScan({ fabric: target(w, f.items[wid].list.find(i => i.id === iid)) }); }));
}


// All accounts at a glance: sizes from Azure Monitor, summed as they arrive.
function glanceHTML() {
  const list = S.accounts || [];
  if (list.length < 2) return "";
  let known = 0, bytes = 0, blobs = 0, dl = 0;
  const sized = [];
  for (const a of list) {
    const c = S.caps.get(a.id);
    if (!c || c.error || c.bytes == null) continue;
    known++; bytes += c.bytes; blobs += c.blobs || 0;
    if (a.hns) dl += c.bytes;
    sized.push([a, c.bytes]);
  }
  if (!known) return `<div class="glance"><span class="spinner"></span><span class="muted">Adding up ${fmtInt(list.length)} accounts…</span></div>`;
  sized.sort((x, y) => y[1] - x[1]);
  return `<div class="glance">
    <div class="g-total"><div class="lead">${fmtBytes(bytes)}</div><span class="muted">in ${fmtInt(blobs)} blobs across ${fmtInt(known)}${known < list.length ? ` of ${fmtInt(list.length)}` : ""} accounts</span>
      <span class="faint">Data Lake ${fmtBytes(dl)} · Blob ${fmtBytes(bytes - dl)} ${tagHTML("Azure Monitor")}</span></div>
    <div class="g-top">${sized.slice(0, 6).map(([a, b]) => `<button class="g-row" data-gq="${esc(a.name)}" title="Show ${esc(a.name)}"><span class="tx">${esc(a.name)}</span><span class="track"><i style="width:${pct(b, sized[0][1])}%"></i></span><span class="num">${fmtBytes(b)}</span><span class="faint num">${fmtPct(pct(b, bytes))}</span></button>`).join("")}</div>
  </div>`;
}
let glancePaint = 0;
function paintGlance() {
  if (glancePaint) return;
  glancePaint = requestAnimationFrame(() => {
    glancePaint = 0;
    const g = $("#accGlance");
    if (!g) return;
    g.innerHTML = S.pickSrc === "fabric" ? "" : glanceHTML();
    $$("[data-gq]", g).forEach(b => (b.onclick = () => { S.accQuery = b.dataset.gq; $("#accQ").value = b.dataset.gq; renderAccList(); }));
  });
}
// loadAllCaps asks Azure Monitor for every account's size, a few at a time.
function loadAllCaps() {
  for (const a of S.accounts || []) if (!S.caps.has(a.id) && !capQueue.includes(a.id)) capQueue.push(a.id);
  pumpCaps();
}

// ============================================================ account picker
async function loadAccounts(refresh) {
  if (!S.st.auth.entra) { S.accounts = null; S.accountsErr = S.st.auth.signingIn ? "" : "Sign in with Microsoft Entra ID to list accounts."; renderAccList(); return; }
  try {
    const r = await api("/api/accounts" + (refresh ? "?refresh=1" : ""));
    S.dirs = r.directories || [];
    S.listing = !!r.listing;
    S.accounts = r.listing && !r.accounts ? null : r.accounts || []; // listing: the signed-in directory's come first
    S.accountsErr = r.error || "";
    // A directory signed in to since Fabric was listed: list its workspaces too.
    if (S.fabStale && !S.dirs.some(d => d.state === "signing")) { S.fabStale = false; S.fab = null; if (S.pickSrc === "fabric") loadFabric(true); }
  } catch (e) { S.accountsErr = e.message; }
  if (S.screen === "picker") { renderPickerHead(); renderAccList(); }
}
function renderPicker() {
  if (LIVE && !S.savedAccts) api("/api/saved?accounts=1").then(m => { S.savedAccts = m || {}; renderAccList(); }, () => { S.savedAccts = {}; });
  app.innerHTML = topBar() + `<div class="screen"><div class="screen-in">
    <div class="src-switch" id="pickSrc" role="group" aria-label="What to list"></div>
    <div class="picker-head" id="pickHead"></div>
    <div id="pickDirs"></div>
    <div id="estate" hidden></div>
    <div class="picker-tools">
      <div class="search">${ic("search")}<input class="input" id="accQ" placeholder="${S.pickSrc === "fabric" ? "Search workspaces and items" : "Search by name, resource group, subscription, region or tag"}" value="${esc(S.accQuery)}"></div>
      <span class="stor-only"><select class="input" id="accSub" style="width:auto"></select></span>
      <div class="seg stor-only" id="accKind"><button data-k="">All</button><button data-k="dl">Data Lake</button><button data-k="blob">Blob</button></div>
      <span class="stor-only"><select class="input" id="accSort" style="width:auto"><option value="name">Sort by name</option><option value="size">Sort by size</option><option value="region">Sort by region</option></select></span>
      <div class="grow"></div>
      <button class="btn" id="accRefresh">${ic("refresh")}Refresh</button>
      <button class="btn stor-only" id="accManual">${ic("db")}Enter a name</button>
    </div>
    <div id="accGlance"></div>
    <div id="accList"></div>
    ${recentHTML()}
  </div></div>`;
  wireWho();
  wireRecent();
  renderPickerHead();
  $("#accQ").oninput = debounce(e => { S.accQuery = e.target.value; renderAccList(); }, 120);
  $("#accQ").focus();
  $("#accSub").onchange = e => { S.accSub = e.target.value; renderAccList(); };
  $("#accSort").value = S.accSort;
  $("#accSort").onchange = e => { S.accSort = e.target.value; renderAccList(); };
  $$("#accKind button").forEach(b => { b.classList.toggle("on", b.dataset.k === S.accKind); b.onclick = () => { S.accKind = b.dataset.k; $$("#accKind button").forEach(x => x.classList.toggle("on", x === b)); renderAccList(); }; });
  $("#accRefresh").onclick = () => { if (S.pickSrc === "fabric") { S.fab = null; loadFabric(true); renderAccList(); return; } S.accounts = null; renderAccList(); loadAccounts(true); };
  applySrc();
  $("#accManual").onclick = () => scanDialog(null);
  renderAccList();
}
// The two things the picker lists, as Wastegate draws them: a storage stack
// in Azure blue, and layered bands in Fabric teal. (Microsoft's own icons are
// licensed for diagrams, training and documentation, not for use in apps.)
const SRC_ICONS = {
  estate: `<svg viewBox="0 0 32 32" aria-hidden="true"><rect x="5" y="17" width="5.5" height="10" rx="1.5" fill="#7b8794"/><rect x="13.25" y="11" width="5.5" height="16" rx="1.5" fill="#4f6b8a"/><rect x="21.5" y="5" width="5.5" height="22" rx="1.5" fill="#0f6cbd"/></svg>`,
  storage: `<svg viewBox="0 0 32 32" aria-hidden="true"><path d="M5 8v16c0 2.2 4.9 4 11 4s11-1.8 11-4V8" fill="#0f6cbd"/><path d="M5 13.5c0 2.2 4.9 4 11 4s11-1.8 11-4M5 19c0 2.2 4.9 4 11 4s11-1.8 11-4" fill="none" stroke="#8cc8f6" stroke-width="1.5"/><ellipse cx="16" cy="8" rx="11" ry="4" fill="#59aef0"/></svg>`,
  fabric: `<svg viewBox="0 0 32 32" aria-hidden="true"><g transform="skewX(-12) translate(4 0)"><rect x="6" y="4" width="20" height="7" rx="2" fill="#0b6a5b"/><rect x="6" y="12.5" width="14" height="7" rx="2" fill="#13a387"/><rect x="6" y="21" width="7" height="7" rx="2" fill="#4fd8b8"/></g></svg>`,
};
// ============================================================ overview (the estate)
// Every account at a glance, without a scan: Azure Monitor's size by tier and
// 30-day history, each account's protection settings and lifecycle rules, and
// list prices, through /api/estate/account (cached like Azure Monitor).
const EST_SHOW = 15;
const blobKind = a => a.kind !== "FileStorage";
function loadEstate(fresh) {
  if (!S.accounts) return; // the account list comes first: renderAccList calls back here
  const e = S.est || (S.est = { data: new Map(), queue: [], busy: 0, fresh: false, filter: "", all: false });
  if (!e.acts || fresh) { e.acts = true; api("/api/actions").then(r => { S.acts = r.actions || []; drawEstateSoon(); }, () => {}); }
  if (fresh) { e.data.clear(); e.queue = []; e.fresh = true; }
  for (const a of S.accounts) if (blobKind(a) && !e.data.has(a.id) && !e.queue.includes(a.id)) e.queue.push(a.id);
  pumpEstate();
}
function pumpEstate() {
  const e = S.est;
  while (e.busy < 6 && e.queue.length) {
    const id = e.queue.shift();
    e.busy++;
    api(`/api/estate/account?id=${encodeURIComponent(id)}${e.fresh ? "&fresh=1" : ""}`)
      .then(r => e.data.set(id, r), err => e.data.set(id, { id, failed: err.message }))
      .finally(() => { e.busy--; if (!e.queue.length && !e.busy) e.fresh = false; drawEstateSoon(); pumpEstate(); });
  }
}
const drawEstateSoon = debounce(() => { if (S.pickSrc === "estate") renderEstate(); }, 200);
// estateFindings are the few things worth a look, each with the accounts it holds.
// savingTip spells out an account's saving: storage, reads, once.
function savingTip(s) {
  const c = s.currency;
  return [`Storage: −${money(s.storage, c)} / month for ${fmtBytes(s.hotOld)} of Hot data ${s.byAccess ? "not read or changed" : "unchanged"} for 90+ days (scanned ${fmtDate(Date.parse(s.scanned) / 1000)})`,
    s.byAccess ? "Reads: none, it wasn't read in that time" : s.readErr ? `Reads: not known (${s.readErr})` : !s.read.ops ? "Reads: none in the last 30 days" : `Reads: up to +${money(s.reads, c)} / month, if all ${fmtInt(s.read.ops)} reads of ${fmtBytes(s.read.bytes)} in the last 30 days came from it`,
    s.once >= 0.01 ? `Once: ≈ ${money(s.once, c)} to move ≈ ${fmtInt(s.blobs)} blobs` : ""].filter(Boolean).join("\n");
}
function estateFindings(rows) {
  const big = r => r.m.bytes >= 2 ** 30;
  const out = [
    { key: "savings", rows: rows.filter(r => r.save >= 0.01 && !r.fixed),
      say: (n, one) => `Savings found in ${n}`, why: "Hot data not used for 90 days or more when last scanned, net of what reads could cost in Cool. Fix… opens the rule, ready to preview." },
    { key: "unclear", rows: rows.filter(r => r.unclear && !r.fixed),
      say: (n, one) => `Reads could outweigh the saving in ${n}`, why: "Moving old Hot data to Cool saves on storage, but last month's reads would cost more in Cool if they came from it. Last access tracking shows which data is read." },
    { key: "norules", rows: rows.filter(r => r.m.rules && r.m.rules.count === 0 && big(r)),
      say: (n, one) => `${n} with no lifecycle rule`, why: "Nothing moves to a cooler tier or gets deleted automatically." },
    { key: "versions", rows: rows.filter(r => r.m.svc && r.m.svc.versioning && r.m.rules && !r.m.rules.versionCleanup),
      say: (n, one) => `${n} ${one ? "keeps" : "keep"} every old version`, why: "Versioning is on and no rule deletes previous versions, so they pile up, billed." },
    { key: "growing", rows: rows.filter(r => r.grow >= 10 * 2 ** 30 && r.m.growth.from > 0 && r.grow / r.m.growth.from >= 0.1),
      say: (n, one) => `${n} grew more than 10% in a month`, why: "Worth checking what's being added, and whether it needs to stay Hot." },
    { key: "empty", rows: rows.filter(r => r.m.bytes === 0 && !r.m.errors?.capacity),
      say: (n, one) => `${n} ${one ? "holds" : "hold"} no data`, why: "Empty accounts: candidates to remove." },
  ];
  return out.filter(f => f.rows.length);
}
function renderEstate() {
  const box = $("#estate");
  if (!box) return;
  if (!S.accounts) { box.innerHTML = `<div class="empty"><span class="spinner"></span>Listing your storage accounts…</div>`; return; }
  const e = S.est || { data: new Map(), queue: [], busy: 0 };
  const accts = S.accounts.filter(blobKind), byId = new Map(accts.map(a => [a.id, a]));
  const rows = [], failed = [];
  for (const a of accts) {
    const m = e.data.get(a.id);
    if (!m) continue;
    if (m.failed || (m.errors && m.errors.capacity)) { failed.push(a); continue; }
    const grow = m.growth ? m.growth.to - m.growth.from : 0;
    // A rule or tier change applied since the scan: the saving may be under way.
    const since = m.saving ? Date.parse(m.saving.scanned) : Infinity;
    const fixed = (S.acts || []).find(x => x.accountId && x.accountId.toLowerCase() === a.id.toLowerCase() && ["lifecycle", "tier"].includes(x.kind) && !x.undoneBy && x.status === "done" && Date.parse(x.started) > since);
    const sv = m.saving;
    rows.push({ a, m, grow, cost: m.cost ? m.cost.monthly : -1, save: sv ? sv.monthly : -1, unclear: !!sv && sv.storage >= 0.01 && sv.monthly < 0.01, fixed });
  }
  const done = rows.length + failed.length, total = accts.length, cur = (rows.find(r => r.m.cost) || {}).m?.cost?.currency || "USD";
  const sum = f => rows.reduce((s, r) => s + f(r), 0);
  const bytes = sum(r => r.m.bytes), cost = sum(r => Math.max(0, r.cost));
  const scanned = rows.filter(r => r.m.saving), save = rows.filter(r => !r.fixed).reduce((s, r) => s + Math.max(0, r.save), 0);
  const withGrowth = rows.filter(r => r.m.growth), grow = withGrowth.reduce((s, r) => s + r.grow, 0), from = withGrowth.reduce((s, r) => s + r.m.growth.from, 0);
  const dirs = new Set(accts.map(a => a.tenant).filter(Boolean)).size;
  const tile = (label, val, note) => `<div class="fact"><small>${label}</small><b>${val}</b><small>${note}</small></div>`;
  const findings = estateFindings(rows), f = findings.find(x => x.key === e.filter);
  const list = (f ? f.rows : rows).slice().sort(f && f.key === "savings" ? (x, y) => y.save - x.save : (x, y) => (y.cost - x.cost) || (y.m.bytes - x.m.bytes));
  const saveCell = r => r.fixed ? `<span class="faint" title="${esc(r.fixed.title)}">${r.fixed.kind === "lifecycle" ? "rule" : "tiers"} changed ${esc(ago(Date.parse(r.fixed.started) / 1000))}</span>`
    : r.save >= 0.01 ? `<span title="${esc(savingTip(r.m.saving))}">${money(r.save, r.m.saving.currency)}</span> <button class="btn sm est-act" data-fix="${esc(r.a.id)}" title="Opens ${esc(r.a.name)} with a rule moving Hot data not used for 90 days to Cool, previewed on every blob${RO() ? "" : ", to apply or not"}">${RO() ? "Preview…" : "Fix…"}</button>`
    : r.unclear ? `<span class="faint" title="${esc(savingTip(r.m.saving))}">unclear</span>`
    : r.m.saving ? `<span class="faint">—</span>` : `<button class="btn ghost sm est-act" data-scan="${esc(r.a.id)}" title="Scan ${esc(r.a.name)} to find what can be saved">Scan</button>`;
  const shown = e.all ? list : list.slice(0, EST_SHOW);
  const where = a => [a.subscriptionName || a.subscription, dirs > 1 ? dirName(a.tenant) : ""].filter(Boolean).join(" · ");
  box.innerHTML = `<div class="est">
    <div class="facts est-tiles">
      ${tile("Stored", fmtBytes(bytes), `in ${fmtInt(rows.length)} account${rows.length === 1 ? "" : "s"}${dirs > 1 ? ` · ${fmtInt(dirs)} directories` : ""}`)}
      ${tile("List price", cost ? `${money(cost, cur)} <span class="est-unit">/ month</span>` : "—", "storage only, at list prices")}
      ${tile("Could save", scanned.length ? `${money(save, cur)} <span class="est-unit">/ month</span>` : "—", scanned.length ? `net of reads · ${fmtInt(scanned.length)} of ${fmtInt(rows.length)} accounts scanned` : "scan an account to find savings")}
      ${tile("Last 30 days", withGrowth.length ? fmtDelta(grow) : "—", withGrowth.length && from > 0 ? `${grow >= 0 ? "+" : "−"}${fmtPct(Math.abs(grow) / from * 100)}` : "not known yet")}
    </div>
    <p class="faint est-note">${done < total ? `<span class="spinner"></span> Measured ${fmtInt(done)} of ${fmtInt(total)} accounts · ` : ""}From Azure Monitor (updated about daily) and each account's settings, no scans. Blob storage only, hidden data included.${failed.length ? ` ${fmtInt(failed.length)} account${failed.length === 1 ? "" : "s"} couldn't be measured.` : ""} <button class="btn ghost sm" id="estRefresh">${ic("refresh")}Refresh</button></p>
    ${findings.length ? `<div class="est-look"><h3>Where to look first</h3>${findings.map(x => {
      const b = x.rows.reduce((s, r) => s + r.m.bytes, 0), c = x.rows.reduce((s, r) => s + Math.max(0, r.cost), 0), n = x.rows.length;
      return `<button type="button" class="est-find${e.filter === x.key ? " on" : ""}" data-find="${x.key}"><span><b>${x.say(`${fmtInt(n)} account${n === 1 ? "" : "s"}`, n === 1)}</b><small>${x.why}</small></span><span class="est-fig">${x.key === "savings" ? `${money(x.rows.reduce((s, r) => s + r.save, 0), cur)} / month<small>${fmtBytes(x.rows.reduce((s, r) => s + r.m.saving.hotOld, 0))} to move</small>` : x.key === "unclear" ? `${money(x.rows.reduce((s, r) => s + r.m.saving.storage, 0), cur)} on storage<small>reads up to ${money(x.rows.reduce((s, r) => s + r.m.saving.reads, 0), cur)}</small>` : x.key === "growing" ? fmtDelta(x.rows.reduce((s, r) => s + r.grow, 0)) : x.key === "empty" ? "" : `${fmtBytes(b)}${c ? `<small>${money(c, cur)} / month</small>` : ""}`}</span></button>`;
    }).join("")}</div>` : ""}
    <div class="est-table">
      <div class="est-thead"><h3>${f ? esc(f.say(`${fmtInt(f.rows.length)} account${f.rows.length === 1 ? "" : "s"}`, f.rows.length === 1)) : "Accounts by monthly price"}</h3>${f ? `<button class="btn ghost sm" id="estClear">${ic("x")}Show all accounts</button>` : ""}</div>
      ${shown.length ? `<table class="mini est-rows"><thead><tr><th>Account</th><th class="num">Stored</th><th class="num">List price / month</th><th class="num">Could save</th><th class="num">Last 30 days</th></tr></thead><tbody>
        ${shown.map(r => `<tr data-open="${esc(r.a.id)}" title="Open ${esc(r.a.name)}"><td><b>${esc(r.a.name)}</b><small>${esc(where(r.a))}</small></td>
          <td class="num">${fmtBytes(r.m.bytes)}</td><td class="num">${r.cost >= 0 ? money(r.cost, r.m.cost.currency) : "—"}</td>
          <td class="num">${saveCell(r)}</td><td class="num${r.m.growth && !r.grow ? " faint" : ""}">${r.m.growth ? fmtDelta(r.grow) || "0 B" : "—"}</td></tr>`).join("")}
      </tbody></table>${list.length > shown.length ? `<button class="btn sm" id="estAll">Show all ${fmtInt(list.length)}</button>` : ""}` : `<p class="faint">${done ? "Nothing to show." : "Measuring…"}</p>`}
    </div></div>`;
  $$("[data-find]", box).forEach(b => (b.onclick = () => { S.est.filter = S.est.filter === b.dataset.find ? "" : b.dataset.find; S.est.all = false; renderEstate(); }));
  if ($("#estClear")) $("#estClear").onclick = () => { S.est.filter = ""; renderEstate(); };
  if ($("#estAll")) $("#estAll").onclick = () => { S.est.all = true; renderEstate(); };
  $("#estRefresh").onclick = () => loadEstate(true);
  $$("[data-open]", box).forEach(tr => (tr.onclick = e => {
    const a = byId.get(tr.dataset.open);
    if (!a) return;
    if (e.target.closest("[data-fix]")) S.pendingFix = { id: a.id, days: 90 };
    startScan({ account: a.name, id: a.id, saved: !e.target.closest("[data-scan]") });
  }));
}

// applySrc shows what belongs to the source picked: its toolbar and search hint.
function applySrc() {
  $$(".stor-only").forEach(x => (x.style.display = S.pickSrc === "fabric" ? "none" : ""));
  // The overview replaces the list, its tools and the recent connections.
  const est = S.pickSrc === "estate";
  for (const sel of [".picker-tools", "#accGlance", "#accList", ".recent"]) { const el = $(sel); if (el) el.hidden = est; }
  if ($("#estate")) { $("#estate").hidden = !est; if (est) { renderEstate(); loadEstate(); } }
  if ($("#accQ")) $("#accQ").placeholder = S.pickSrc === "fabric" ? "Search workspaces and items" : "Search by name, resource group, subscription, region, directory or tag";
  renderSrcSwitch();
}
// renderSrcSwitch draws the switch between storage accounts and Fabric, with what each holds.
function renderSrcSwitch() {
  const box = $("#pickSrc");
  if (!box) return;
  const cur = ["fabric", "estate"].includes(S.pickSrc) ? S.pickSrc : "storage", list = S.accounts, ws = S.fab && S.fab.ws;
  const sub = {
    estate: "Every account at a glance",
    storage: list ? `${fmtInt(list.length)} account${list.length === 1 ? "" : "s"}` : "Azure Storage and Data Lake",
    fabric: ws ? `${fmtInt(ws.length)} workspace${ws.length === 1 ? "" : "s"} · OneLake, read-only` : "OneLake, read-only",
  };
  box.innerHTML = [["estate", "Overview"], ["storage", "Storage accounts"], ["fabric", "Microsoft Fabric"]].map(([s, name]) =>
    `<button type="button" class="src${s === cur ? " on" : ""}" data-s="${s}" aria-pressed="${s === cur}"><span class="src-ic">${SRC_ICONS[s]}</span><span><b>${name}</b><small>${esc(sub[s])}</small></span></button>`).join("");
  $$("button", box).forEach(b => (b.onclick = () => {
    if ((["fabric", "estate"].includes(S.pickSrc) ? S.pickSrc : "storage") === b.dataset.s) return;
    S.pickSrc = b.dataset.s;
    applySrc(); renderPickerHead(); renderAccList();
  }));
}
function renderPickerHead() {
  const h = $("#pickHead");
  if (!h) return;
  renderSrcSwitch();
  const a = S.st.auth, list = S.accounts || [];
  const subs = new Set(list.map(x => x.subscription));
  const back = S.root && S.st.conn ? `<button class="btn" id="pickBack">${ic("left")}Back to ${esc(openName(S.st.conn))}</button>` : "";
  const dirs = S.pickSrc === "fabric" ? (S.fab && S.fab.dirs) || [] : S.dirs || [];
  const loading = dirs.filter(d => d.state === "loading").length;
  const across = dirs.length > 1 ? ` across <a class="dlink" id="dirToggle">${fmtInt(dirs.length)} directories</a>` : "";
  const still = loading ? ` <span class="faint" style="white-space:nowrap"><span class="spinner"></span> Still listing ${fmtInt(loading)} ${loading === 1 ? "directory" : "directories"}…</span>` : "";
  if (S.pickSrc === "fabric") {
    const ws = (S.fab && S.fab.ws) || [];
    h.innerHTML = `<div class="hero" style="flex:1"><p>${a.identity ? `Signed in as <b>${esc(a.identity.name)}</b>. ` : ""}${ws.length ? `${fmtInt(ws.length)} workspaces${across}, ${fmtInt(ws.filter(w => w.capacityId).length)} on a Fabric capacity.${still}` : ""}</p></div>${back}`;
  } else {
    h.innerHTML = `<div class="hero" style="flex:1"><p>${a.identity ? `Signed in as <b>${esc(a.identity.name)}</b> with ${esc(a.methodName)}. ` : a.signingIn ? "Signing in… " : ""}${S.accounts ? `${fmtInt(list.length)} accounts in ${fmtInt(subs.size)} subscription${subs.size === 1 ? "" : "s"}${across}.${still}` : ""}</p></div>${back}`;
  }
  if ($("#pickBack")) $("#pickBack").onclick = () => go("main");
  if ($("#dirToggle")) $("#dirToggle").onclick = () => { S.dirOpen = !S.dirOpen; renderPickerHead(); };
  renderDirs(dirs);
  const sel = $("#accSub");
  if (sel && S.pickSrc !== "fabric") {
    const subsOf = new Map();
    for (const x of list) {
      const d = dirs.length > 1 ? x.tenant || "" : "";
      if (!subsOf.has(d)) subsOf.set(d, new Map());
      subsOf.get(d).set(x.subscription, x.subscriptionName || x.subscription);
    }
    const opts = m => [...m].sort((x, y) => x[1].localeCompare(y[1])).map(([id, n]) => `<option value="${esc(id)}">${esc(n)}</option>`).join("");
    sel.innerHTML = `<option value="">All subscriptions</option>` + (dirs.length > 1
      ? dirs.filter(d => subsOf.has(d.id)).map(d => `<optgroup label="${esc(d.name)}">${opts(subsOf.get(d.id))}</optgroup>`).join("")
      : opts(subsOf.get("") || new Map()));
    sel.value = S.accSub;
  }
}
// dirName names a directory by its ID.
function dirName(id, dirs) {
  const d = (dirs || S.dirs || []).find(x => x.id === id);
  return d ? d.name : "";
}
// renderDirs lists the directories of the sign-in: always the ones that need
// something, all of them when asked. A device code shows while one signs in.
function renderDirs(dirs) {
  const box = $("#pickDirs");
  if (!box) return;
  const a = S.st.auth, fabric = S.pickSrc === "fabric";
  const show = dirs.length > 1 ? dirs.filter(d => S.dirOpen || (d.state !== "ok" && d.state !== "loading")) : [];
  const dc = a.deviceCode ? `<div class="devcode" style="margin-bottom:12px"><span>To sign in to the directory, go to <b>${esc(a.deviceCode.url)}</b> and enter</span><code>${esc(a.deviceCode.code)}</code><div style="display:flex;gap:8px"><button type="button" class="btn sm" id="pdcCopy">${ic("copy")}Copy code</button><button type="button" class="btn sm" id="pdcOpen">${ic("ext")}Open page</button></div></div>` : "";
  const can = a.method === "browser" || a.method === "device";
  const state = d => {
    if (d.state === "signing") return `<span class="spinner"></span>Signing in…`;
    if (d.state === "loading") return `<span class="spinner"></span>Listing…`;
    if (d.state === "signin") return `<span>${esc(d.error || "Asks you to sign in.")}</span>${can ? `<button class="btn sm primary" data-dsign="${esc(d.id)}">${ic("user")}Sign in</button>` : d.hint ? `<span class="faint">Run</span><code>${esc(d.hint)}</code><button class="btn sm" data-dcopy="${esc(d.hint)}" title="Copy">${ic("copy")}</button><span class="faint">then Refresh</span>` : ""}`;
    if (d.state === "error") return `<span class="faint" title="${esc(d.error)}">Couldn't be read: ${esc(d.error)}</span>`;
    if (d.error) return `<span class="faint">${esc(d.error)}</span>`;
    return fabric ? `${fmtInt(d.workspaces)} workspace${d.workspaces === 1 ? "" : "s"}` : `${fmtInt(d.accounts)} account${d.accounts === 1 ? "" : "s"}`;
  };
  box.innerHTML = dc + (show.length ? `<div class="dirs">${show.map(d => `<div class="dir">
      <div class="dname"><b>${esc(d.name)}</b>${d.home ? `<span class="pill">home</span>` : ""}${d.domain && d.domain !== d.name ? ` <span class="faint">${esc(d.domain)}</span>` : ""}</div>
      <div class="st">${state(d)}</div></div>`).join("")}</div>` : "");
  if ($("#pdcCopy", box)) $("#pdcCopy", box).onclick = () => copy(a.deviceCode.code);
  if ($("#pdcOpen", box)) $("#pdcOpen", box).onclick = () => window.open(a.deviceCode.url, "_blank");
  $$("[data-dcopy]", box).forEach(b => (b.onclick = () => copy(b.dataset.dcopy)));
  $$("[data-dsign]", box).forEach(b => (b.onclick = async () => {
    b.disabled = true;
    S.fabStale = true;
    try { await api("/api/directories/signin", { tenant: b.dataset.dsign }); } catch (e) { toast(e.message, "alert"); b.disabled = false; }
  }));
}
function accFiltered() {
  const q = S.accQuery.toLowerCase().trim();
  let list = (S.accounts || []).filter(x => {
    if (S.accSub && x.subscription !== S.accSub) return false;
    if (S.accKind === "dl" && !x.hns) return false;
    if (S.accKind === "blob" && x.hns) return false;
    if (!q) return true;
    const hay = [x.name, x.resourceGroup, x.subscriptionName, x.location, x.kind, x.sku, dirName(x.tenant), ...Object.entries(x.tags || {}).flat()].join(" ").toLowerCase();
    return q.split(/\s+/).every(w => hay.includes(w));
  });
  const cap = x => (S.caps.get(x.id) || {}).bytes ?? -1;
  if (S.accSort === "size") list.sort((x, y) => cap(y) - cap(x));
  else if (S.accSort === "region") list.sort((x, y) => x.location.localeCompare(y.location) || x.name.localeCompare(y.name));
  else list.sort((x, y) => x.name.localeCompare(y.name));
  return list;
}
const redund = sku => (sku || "").replace(/^Standard_|^Premium_/, m => (m.startsWith("Premium") ? "Premium " : "")).replace("RAGRS", "RA-GRS").replace("RAGZRS", "RA-GZRS");
function renderAccList() {
  if (S.pickSrc === "estate") { renderEstate(); loadEstate(); } // the overview waits for the account list too
  const box = $("#accList");
  if (!box) return;
  if (S.pickSrc === "fabric") { renderFabList(box); renderPickerHead(); paintGlance(); return; }
  if (S.accounts && S.accounts.length <= 300) loadAllCaps(); // a glance needs every size
  paintGlance();
  if (!S.accounts) {
    box.innerHTML = S.accountsErr ? `<div class="err">${esc(S.accountsErr)}</div>` : `<div class="acc-list"><div class="empty"><span class="spinner"></span>Finding storage accounts across your subscriptions…</div></div>`;
    return;
  }
  const list = accFiltered();
  if (!list.length) { box.innerHTML = `<div class="acc-list"><div class="empty">${ic("search")}No storage accounts match.${S.accountsErr ? `<span class="err">${esc(S.accountsErr)}</span>` : ""}</div></div>`; return; }
  const cur = S.st.conn && S.st.conn.account;
  box.innerHTML = `<div class="acc-list">${list.map(x => {
    const tags = Object.entries(x.tags || {}).slice(0, 3).map(([k, v]) => `<span class="pill">${esc(k)}: ${esc(v)}</span>`).join("");
    return `<div class="acc" data-id="${esc(x.id)}">
      <span class="badge">${ic(x.hns ? "folder" : "db", "lg")}</span>
      <div><div class="name">${esc(x.name)}${x.hns ? `<span class="pill accent">Data Lake</span>` : ""}${x.name === cur ? `<span class="pill good">open</span>` : ""}${tags}</div>
        <div class="sub">${esc(x.resourceGroup)} · ${esc(x.subscriptionName || x.subscription)}${(S.dirs || []).length > 1 ? " · " + esc(dirName(x.tenant)) : ""}</div></div>
      <div class="sub2"><div>${esc(x.location)} · ${esc(redund(x.sku))}</div><div class="sub">${esc(x.kind)}${x.accessTier ? " · default " + esc(x.accessTier) : ""}${x.created ? " · created " + esc(fmtDay(Date.parse(x.created) / 1000)) : ""}</div></div>
      <div class="cap" data-cap="${esc(x.id)}">${capHTML(x.id)}</div>
      <div class="acts">${(S.savedAccts || {})[x.name] ? `<button class="btn sm" data-open="${esc(x.id)}" title="Saved scan from ${esc(fmtDate(Date.parse(S.savedAccts[x.name].started) / 1000))}: opens at once, no Azure calls">${ic("clock")}Open saved · ${esc(ago(Date.parse(S.savedAccts[x.name].started) / 1000))}</button>` : ""}<button class="btn sm" data-opt="${esc(x.id)}" title="Scan options">${ic("filter")}</button><button class="btn sm" data-scan="${esc(x.id)}">${ic("play")}Scan</button></div>
    </div>`;
  }).join("")}</div>`;
  $$("[data-scan]", box).forEach(b => (b.onclick = () => { const x = S.accounts.find(a => a.id === b.dataset.scan); startScan({ account: x.name, id: x.id }); }));
  $$("[data-open]", box).forEach(b => (b.onclick = () => { const x = S.accounts.find(a => a.id === b.dataset.open); startScan({ account: x.name, id: x.id, saved: true }); }));
  $$("[data-opt]", box).forEach(b => (b.onclick = () => scanDialog(S.accounts.find(a => a.id === b.dataset.opt))));
  observeCaps();
}
function capHTML(id) {
  const c = S.caps.get(id);
  if (!c) return `<span class="faint">…</span>`;
  if (c.error) return `<span class="faint" title="${esc(c.error)}">size unknown</span>`;
  return `<b>${fmtBytes(c.bytes)}</b><span class="faint">${blobs(c.blobs)}</span>`;
}
let capObs = null, capQueue = [], capBusy = 0;
function observeCaps() {
  if (capObs) capObs.disconnect();
  capObs = new IntersectionObserver(entries => {
    for (const e of entries) if (e.isIntersecting) { const id = e.target.dataset.cap; capObs.unobserve(e.target); if (!S.caps.has(id)) { capQueue.push(id); pumpCaps(); } }
  });
  $$("[data-cap]").forEach(el => { if (!S.caps.has(el.dataset.cap)) capObs.observe(el); });
}
function pumpCaps() {
  while (capBusy < 6 && capQueue.length) {
    const id = capQueue.shift();
    if (S.caps.has(id)) continue;
    capBusy++;
    api("/api/capacity?id=" + encodeURIComponent(id)).then(r => S.caps.set(id, r), e => S.caps.set(id, { error: e.message })).finally(() => {
      capBusy--;
      const el = $(`[data-cap="${CSS.escape(id)}"]`);
      if (el) el.innerHTML = capHTML(id);
      paintGlance();
      pumpCaps();
    });
  }
}
function scanDialog(acc) {
  const inc = (S.meta && S.meta.include) || "";
  dialog({
    title: acc ? "Scan " + acc.name : "Scan a storage account",
    body: `${acc ? "" : field("dAcc", "Storage account name", { req: true, ph: "mystorageaccount" })}
      ${field("dCont", "Container", { hint: "leave empty for the whole account" })}
      ${field("dPrefix", "Folder", { hint: "optional, inside the container" })}
      <label class="check measure"><input type="checkbox" id="dHid" ${S.meta && S.meta.hiddenMeasured ? "checked" : ""}><span><b>Measure hidden data</b><small>Also list previous versions, snapshots and soft-deleted blobs: billed, but not in normal listings. Takes longer on accounts with many versions.</small></span></label>`,
    actions: [{ label: "Cancel" }, { label: "Scan", kind: "primary", value: true }],
  }).then(ok => {
    if (!ok) return;
    const include = ok.form.dHid ? HIDDEN_ALL : "";
    startScan({ account: acc ? acc.name : ok.form.dAcc.toLowerCase(), id: acc ? acc.id : "", container: ok.form.dCont, prefix: ok.form.dPrefix, include });
  });
}
async function startScan(req) {
  try {
    await api("/api/connect", req);
    S.root = null; S.data = null; S.sel = null; S.focus = null; S.props.clear(); S.rev = -1; S.prices = null; S.monitor = null; S.fr = null; S.fsel.clear();
    S.nav = null;
    await refreshState();
  } catch (e) { toast(e.message, "alert"); }
}

// ============================================================ scanning
function renderScanning() {
  const c = S.st.conn || {};
  app.innerHTML = topBar() + `<div class="screen"><div class="scan-card">
    <div class="scan-top">${turboSVG(58)}<div><h2>Scanning ${esc(c.account || "")}${c.container ? `<span style="color:var(--barMuted)">/${esc(c.container)}${c.prefix ? "/" + esc(c.prefix.replace(/\/$/, "")) : ""}</span>` : ""}</h2><p id="spNote">Spooling up: listing folders in parallel…</p></div></div>
    <div class="scan-main">
      <div class="scan-row">${gaugeSVG()}
        <div class="scan-stats"><div><b id="spBlobs">0</b><small>blobs</small></div><div><b id="spBytes">0 B</b><small>size</small></div><div><b id="spFolders">0</b><small>folders</small></div><div><b id="spTime">0 s</b><small>elapsed</small></div></div></div>
      <div class="prog" id="scanProg"><i style="width:0"></i></div>
      <div style="display:flex;align-items:center;gap:10px"><span class="muted" id="spEta"></span><div class="grow"></div><button class="btn" id="spStop">${ic("stop")}Stop and show results</button></div>
    </div></div></div>`;
  wireWho();
  $("#spStop").onclick = () => api("/api/scan/cancel", {});
  S.scanProg = S.st.scan;
  S.gauge = null; S.rate = null;
  updateScanProgress();
}
function updateScanProgress() {
  const p = S.scanProg;
  if (!p) return;
  const set = (id, v) => { const el = $("#" + id); if (el) el.textContent = v; };
  set("spBlobs", fmtInt(p.blobs)); set("spBytes", fmtBytes(p.bytes)); set("spFolders", fmtInt(p.folders)); set("spTime", dur(p.seconds || 0));
  // requests per second right now, smoothed, for the gauge
  const r = S.rate, now = p.seconds || 0, req = p.requests || 0;
  if (r && now > r.t) { const inst = (req - r.req) / (now - r.t); S.rate = { t: now, req, v: r.v * 0.6 + inst * 0.4 }; }
  else if (!r) S.rate = { t: now, req, v: now > 0 ? req / now : 0 };
  setGauge(S.rate.v);
  for (const bar of $$("#scanProg, #scanbarProg")) {
    if (p.estimate > 0) {
      const i = bar.firstElementChild, w = Math.min(99, pct(p.blobs, p.estimate)).toFixed(1) + "%";
      if (bar.classList.contains("indet")) { bar.classList.remove("indet"); i.style.transition = "none"; i.style.width = w; void i.offsetWidth; i.style.transition = ""; }
      else i.style.width = w;
    }
    else bar.classList.add("indet");
  }
  const par = p.parallel ? (p.parallel < p.maxParallel ? `Azure is busy: slowed to ${fmtInt(p.parallel)} folders at a time` : `${fmtInt(p.parallel)} folders at a time`) : "folders in parallel";
  set("spNote", p.blobs ? `Listing ${par}, ${fmtInt(p.requests)} requests so far` : "Spooling up: listing folders in parallel…");
  const cn = S.conn || (S.st && S.st.conn) || {}, over = cn.svc && (cn.svc.softDelete || cn.svc.versioning);
  const done = pct(p.blobs, p.estimate), shown = done >= 99 ? Math.min(99.9, Math.floor(done * 10) / 10).toFixed(1) + "%" : fmtPct(done); // never "100%" before the end
  set("spEta", p.estimate > 0 ? `${shown} of about ${fmtInt(p.estimate)} blobs (Azure Monitor)${over ? ". That count can include deleted blobs and old versions, so the scan may finish before the bar fills." : ""}` : "");
  set("sbText", `Scanning… ${fmtInt(p.blobs)} blobs · ${fmtBytes(p.bytes)} · ${dur(p.seconds || 0)}`);
}

// ============================================================ tree data
function extOf(name) {
  const cut = name.indexOf(" · ");
  if (cut >= 0) name = name.slice(0, cut);
  const base = name.slice(name.lastIndexOf("/") + 1);
  const i = base.lastIndexOf(".");
  if (i <= 0 || i === base.length - 1 || base.length - i - 1 > 10) return "";
  const e = base.slice(i + 1);
  return /^[A-Za-z0-9]+$/.test(e) ? e.toLowerCase() : "";
}
// folder {n,k,s,c,d,m,o,t,a,h,q,f,x} · file [name,size,tier,mod,btype,created] · leftover [size,count]
function conv(o, p, d) {
  if (Array.isArray(o)) {
    if (typeof o[0] === "number") return { kind: 4, n: "", s: o[0], c: o[1], p, d, agg: true };
    return { kind: 3, n: o[0], s: o[1], c: 1, t: o[2], m: o[3], bt: o[4], cr: o[5], p, d, x: extOf(o[0]) };
  }
  const n = { kind: o.k ?? 2, n: o.n, s: o.s, c: o.c, nd: o.d, m: o.m, o: o.o, tb: o.t || Z6, ab: o.a || Z6, hb: o.h || Z6, qb: o.q || Z6, v: o.v || Z4, vc: o.vc || Z4, vt: o.vt || Z6, tc: o.tc || Z6, vtc: o.vtc || Z6, f: !!o.f, p, d, k: [], open: false };
  for (const ch of o.x) n.k.push(conv(ch, n, d + 1));
  return n;
}
// summarize gives each folder its main type (by bytes of its named files).
function summarize(n) {
  const em = new Map();
  for (const k of n.k) {
    if (k.k) { summarize(k); for (const [e, b] of k.em) em.set(e, (em.get(e) || 0) + b); }
    else if (k.kind === 3) em.set(k.x, (em.get(k.x) || 0) + k.s);
  }
  n.em = [...em].sort((a, b) => b[1] - a[1]).slice(0, 4);
  const known = [...em.values()].reduce((a, b) => a + b, 0);
  n.domExt = n.em.length && n.em[0][1] >= 0.6 * known ? n.em[0][0] : null;
}
function ref(n) {
  if (n.ref) return n.ref;
  if (n.kind === 0) return { kind: "account", cont: "", path: "" };
  const names = [];
  let x = n;
  while (x && x.kind >= 2 && x !== S.root) { names.unshift(x.n); x = x.p; }
  let cont, base = "";
  if (x === S.root && S.root.kind === 2) { cont = S.meta.cont; base = (S.meta.prefix || "").replace(/\/$/, ""); }
  else cont = x.n;
  const rel = names.join("/");
  const path = base ? (rel ? base + "/" + rel : base) : rel;
  return { kind: n.kind === 1 ? "container" : n.kind === 3 ? "file" : "folder", cont, path };
}
const keyOf = n => { const r = ref(n); return r.kind + "\0" + r.cont + "\0" + r.path; };
const full = r => (r.cont ? r.cont + (r.path ? "/" + r.path : "") : (S.meta && S.meta.account) || "");
function nodeName(n) {
  if (n.dust) return `${blobs(n.c)} in smaller items`;
  if (n.agg) return n.c === 1 ? "1 smaller blob" : `${fmtInt(n.c)} smaller blobs`;
  return n.n === "" ? "(unnamed)" : n.n;
}
function walkRefs(root, fn) {
  const rec = (n, cont, path) => {
    fn(n, cont, path);
    if (!n.k) return;
    for (const c of n.k) {
      if (c.agg) continue;
      if (n.kind === 0) rec(c, c.n, "");
      else rec(c, cont, path ? path + "/" + c.n : c.n);
    }
  };
  if (root.kind === 0) rec(root, "", "");
  else if (root.kind === 1) rec(root, root.n, "");
  else rec(root, S.meta.cont, (S.meta.prefix || "").replace(/\/$/, ""));
}
function findNode(cont, path, kind) {
  let hit = null;
  const want = (kind || "") + "\0" + cont + "\0" + path;
  walkRefs(S.root, (n, c, p) => {
    if (hit) return;
    const k = (n.kind === 0 ? "account" : n.kind === 1 ? "container" : n.kind === 3 ? "file" : "folder") + "\0" + c + "\0" + p;
    if (kind ? k === want : c === cont && p === path) hit = n;
  });
  return hit;
}
async function loadTree() {
  if (!LIVE) return;
  try {
    const d = await fetch("/api/tree", { cache: "no-store" }).then(r => { if (!r.ok) throw new Error("no tree"); return r.json(); });
    setData(d);
    runPendingFix();
  } catch (e) { console.warn(e); }
}
// accessRules says whether rules can go by last access: tracking is on.
function accessRules() {
  const svc = S.conn && S.conn.svc;
  return svc ? !!svc.lastAccessTracking : !!(S.meta && S.meta.access);
}
// runPendingFix finishes the Overview's Fix…: once the account is open, the
// cool-down rule waits in the builder, previewed on every blob, to apply or not.
function runPendingFix() {
  const f = S.pendingFix, id = S.conn && S.conn.info && S.conn.info.id;
  if (!f || !id || id.toLowerCase() !== f.id.toLowerCase()) return;
  S.pendingFix = null;
  setTab("insights");
  lifecycleBuilder("cool", [], { cool: f.days, by: accessRules() ? "access" : "modified" });
}
function setData(d) {
  const keep = S.root ? { open: new Set(), focus: S.focus && keyOf(S.focus), sel: S.sel && !S.sel.ref ? keyOf(S.sel) : null } : null;
  if (keep) walkRefs(S.root, (n, c, p) => { if (n.open) keep.open.add(c + "\0" + p); });
  S.data = d; S.meta = d.meta; S.conn = d.conn || (S.st && S.st.conn) || null;
  S.root = conv(d.tree, null, 0);
  S.root.open = true;
  summarize(S.root);
  S.topExts = (d.exts || []).filter(r => r[0] !== "*").slice(0, 3).map(r => r[0]);
  S.focus = S.root; S.sel = null;
  if (keep) {
    walkRefs(S.root, (n, c, p) => {
      if (n.k && keep.open.has(c + "\0" + p)) n.open = true;
      const k = keyOf(n);
      if (k === keep.focus && n.k) S.focus = n;
      if (k === keep.sel) S.sel = n;
    });
  } else if (S.root.k.length === 1 && S.root.k[0].k) S.root.k[0].open = true;
  S.rev = d.meta.rev;
  S.props.clear();
  if (LIVE && S.conn && !S.prices) loadPrices();
  loadMonitor();
  loadCosts();
  if (S.screen !== "main") { show("main"); return; }
  buildMain();
}

// ============================================================ main shell
const TABS = [["explorer", "grid", "Explorer"], ["files", "list", "Files"], ["types", "pie", "Types"], ["insights", "sparkle", "Insights"], ["traffic", "bars", "Traffic"], ["activity", "pulse", "Activity"]];
function buildMain() {
  if (!S.root) { app.innerHTML = topBar() + `<div class="screen"><div class="empty"><span class="spinner"></span>Loading…</div></div>`; wireWho(); return; }
  const acct = S.meta.account || "", scope = S.meta.scope.slice(acct.length).replace(/^\//, "");
  document.title = "Wastegate · " + S.meta.scope;
  if (S.tab === "traffic" && S.conn && S.conn.fabric) S.tab = "explorer"; // no Azure Monitor for OneLake
  const tabs = TABS.filter(t => (LIVE || !["activity", "traffic"].includes(t[0])) && !(t[0] === "traffic" && S.conn && S.conn.fabric)).map(([id, i, l]) => `<button data-tab="${id}" class="${S.tab === id ? "on" : ""}">${ic(i)}<span class="lbl">${l}</span>${id === "activity" ? `<span class="count" id="jobCount"></span>` : ""}</button>`).join("");
  app.innerHTML = `<div id="mainShell" style="display:contents">
    <header class="top"><div class="brand">${logo}</div>
      <button class="acct" id="acctBtn" title="${LIVE ? "Switch storage account" : ""}">${ic(S.root.kind === 0 ? "db" : "box")}<b>${esc(S.conn && S.conn.fabric ? "OneLake" : acct)}</b>${scope ? `<span class="scope">/ ${esc(scope)}</span>` : ""}${LIVE ? ic("down") : ""}</button>
      <nav class="tabs" id="tabs">${tabs}</nav><div class="grow"></div>
      <div class="search">${ic("search")}<input class="input" id="gq" placeholder="Search blobs, e.g. *.pdf, invoice or /\d{8}\.csv$/" value="${esc(S.ff.q)}"></div>
      ${LIVE ? `<button class="btn iconbtn" id="rescanBtn" title="Scan again">${ic("refresh")}</button>` : ""}
      <button class="btn iconbtn" id="detBtn" title="Show or hide details">${ic("panel")}</button>
      <button class="btn iconbtn" id="exportBtn" title="Export">${ic("download")}</button>
      ${LIVE ? `<span id="whoSlot"></span>` : `<button class="btn iconbtn" id="aboutBtn" title="About Wastegate">${ic("info")}</button>`}
    </header>
    <div id="scanbarSlot"></div>
    <div class="strip" id="strip"></div>
    <div class="notes" id="notes"></div>
    <main class="body">
      <section class="view" id="v-explorer"><div class="explorer">
        <div class="pane tree-pane" id="treePane">
          <div class="thead cols"><span>Name</span><span class="num">Size</span><span class="num">% of parent</span><span class="num">Blobs</span><span class="num">Modified</span><span class="num">Tiers</span></div>
          <div class="scroll" id="tree" tabindex="0" aria-label="Folder tree"><div id="spacer"></div><div class="rows" id="rows"></div></div>
        </div>
        <div class="split" id="split" title="Drag to resize"></div>
        <div class="pane map-pane">
          <nav id="crumbs"></nav>
          <div class="mapbox" id="mapBox"><canvas id="map" aria-label="Treemap of sizes; the tree above lists the same data"></canvas><canvas id="ov"></canvas><div id="tip"></div></div>
          <div class="legend" id="legend"></div>
        </div>
      </div></section>
      <section class="view" id="v-files" hidden></section>
      <section class="view" id="v-types" hidden></section>
      <section class="view" id="v-insights" hidden></section>
      <section class="view" id="v-traffic" hidden></section>
      <section class="view" id="v-activity" hidden></section>
      <aside class="details" id="details"><div class="dsplit" id="detSplit" title="Drag to resize, double-click to reset"></div><div class="pane" id="detPane"></div></aside>
    </main></div>`;
  if (LIVE) { $("#whoSlot").outerHTML = whoHTML(); wireWho(); } else $("#aboutBtn").onclick = aboutDialog;
  $("#acctBtn").onclick = () => { if (LIVE) go(S.authOK ? "picker" : "signin"); };
  $$("#tabs button").forEach(b => (b.onclick = () => setTab(b.dataset.tab)));
  $("#gq").oninput = debounce(e => { S.ff.q = e.target.value; if (S.tab !== "files") setTab("files"); else runSearch(); }, 250);
  $("#gq").onkeydown = e => { if (e.key === "Enter") { S.ff.q = e.target.value; setTab("files"); } };
  if (LIVE) $("#rescanBtn").onclick = () => rescanDialog();
  $("#exportBtn").onclick = e => menu(e.currentTarget, exportItems());
  $("#detBtn").onclick = () => setDet(!S.det.open[S.tab]);
  wireDetSplit();
  wireTree();
  wireMap();
  wireSplit();
  wireDrop();
  renderChrome();
  setTab(S.tab, true);
}
function renderChrome() {
  renderStrip();
  renderNotes();
  renderScanbar();
  renderJobCount();
}
function setTab(t, initial) {
  S.tab = t;
  $$("#tabs button").forEach(b => b.classList.toggle("on", b.dataset.tab === t));
  for (const [id] of TABS) { const v = $("#v-" + id); if (v) v.hidden = id !== t; }
  if (t === "explorer") { renderTree(); requestAnimationFrame(resizeMap); }
  if (t === "files") renderFiles();
  if (t === "types") renderTypes();
  if (t === "insights") renderInsights();
  if (t === "traffic") renderTraffic();
  if (t === "activity") renderActivity();
  applyDet();
  renderDetails();
}
// The details panel is shown or hidden per view and can be resized; both are
// remembered. It starts hidden where it would only crowd the view.
function loadDet() {
  let d = {};
  try { d = JSON.parse(localStorage.getItem("wg.details") || "{}"); } catch {}
  return { open: { explorer: true, files: true, types: false, insights: false, traffic: false, activity: false, ...(d.open || {}) }, width: d.width || 372 };
}
function saveDet() { try { localStorage.setItem("wg.details", JSON.stringify(S.det)); } catch {} }
function setDet(open) { S.det.open[S.tab] = open; saveDet(); applyDet(); renderDetails(); }
function applyDet() {
  const d = $("#details");
  if (!d) return;
  const open = !!S.det.open[S.tab];
  d.hidden = !open;
  d.style.width = S.det.width + "px";
  $("#detBtn").classList.toggle("on", open);
}
function wireDetSplit() {
  const h = $("#detSplit"), d = $("#details");
  h.onpointerdown = e => {
    e.preventDefault();
    h.setPointerCapture(e.pointerId);
    const x0 = e.clientX, w0 = d.getBoundingClientRect().width;
    h.onpointermove = ev => { S.det.width = Math.round(Math.max(300, Math.min(window.innerWidth * 0.5, w0 + x0 - ev.clientX))); d.style.width = S.det.width + "px"; };
    h.onpointerup = () => { h.onpointermove = h.onpointerup = null; saveDet(); };
  };
  h.ondblclick = () => { S.det.width = 372; d.style.width = "372px"; saveDet(); };
}
function renderScanbar() {
  const slot = $("#scanbarSlot");
  if (!slot) return;
  const running = LIVE && S.st && S.st.scan.running;
  slot.innerHTML = running ? `<div class="scanbar"><span class="spinner"></span><span id="sbText">Scanning…</span><div class="prog indet" id="scanbarProg"><i></i></div><div class="grow"></div><button class="btn sm" id="sbStop">${ic("stop")}Stop</button></div>` : "";
  if (running) { $("#sbStop").onclick = () => api("/api/scan/cancel", {}); S.scanProg = S.scanProg || S.st.scan; updateScanProgress(); }
}
// The strip leads with what is billed: when Azure Monitor counts more than the
// scan found, the billed total and the hidden part come first, and the cost
// estimate covers both.
function renderStrip() {
  const m = S.meta, r = S.root, el = $("#strip");
  if (!el) return;
  const h = hiddenGap(), pr = S.prices && S.prices.prices;
  const tiers = [1, 2, 3, 4, 0, 5].filter(i => r.tb[i] > 0).map(i => `<span><i class="sw" style="background:${tierBg(i)}"></i>${TIERS[i]} <b>${fmtBytes(r.tb[i])}</b></span>`).join("");
  const billed = h && h.gap > 0 ? `<span class="sep"></span><button class="stat hidden-stat" id="stHidden" title="Azure Monitor: ${exact(h.mon.bytes)}, published around ${esc(fmtDate(monTime(h.mon)))}. ${esc(hiddenParts(h))}. Open Insights for details.">${ic("alert")}<b>${fmtBytes(h.mon.bytes)}</b><span class="muted">billed ·</span><b>${fmtBytes(h.gap)}</b><span class="muted">not in current blobs</span></button>` : "";
  const lm = S.costs && S.costs.lastMonth, mtd = S.costs && S.costs.monthToDate;
  const cost = lm ? `<span class="sep"></span><button class="stat hidden-stat" id="stCost" title="Azure Cost Management: everything billed for this account, ${esc(dayRange(lm))}${mtd ? `. This month so far (${esc(dayRange(mtd))}): ${esc(money(mtd.total, mtd.currency))}` : ""}. Open Insights for the breakdown."><b>${money(lm.total, lm.currency)}</b><span class="muted">billed in ${esc(monthName(lm.from))}</span><span class="tag">actual</span></button>`
    : pr ? `<span class="sep"></span><span class="stat" title="${h ? `List price for the ${fmtBytes(h.mon.bytes)} Azure Monitor counts, by tier.` : "List price for the stored data."} Storage only: operations, data transfer and other charges aren't included.${S.costs && S.costs.error ? " Billed costs: " + esc(S.costs.error) : ""}">≈ <b>${money(monthlyCost(r.tb) + (h ? hiddenCost(h) : 0), pr.currency)}</b><span class="muted">/ month storage</span><span class="tag">estimate</span></span>` : "";
  el.innerHTML = `<span class="stat"><span class="big">${fmtBytes(r.s)}</span>${h ? `<span class="muted">found</span>` : ""}</span>
    <span class="stat"><b>${fmtInt(r.c)}</b><span class="muted">blobs</span></span>
    <span class="stat"><b>${fmtInt(r.nd)}</b><span class="muted">folders</span></span>${billed}${cost}
    <span class="sep"></span><span class="tiermix">${tiers}</span><div class="grow"></div>
    ${m.fromDisk ? `<span class="pill" title="Opened from this PC: nothing was listed again. Insights still reads Azure Monitor, prices and billed costs. Scan again with the refresh button at the top.">saved scan</span>` : ""}
    <span class="muted" title="${fmtInt(m.requests)} requests">${LIVE ? "Scanned" : "Report from"} ${esc(fmtDate(m.now))} · ${dur(m.seconds)}</span>`;

  if ($("#stHidden")) $("#stHidden").onclick = () => showCard("hidden");
  if ($("#stCost")) $("#stCost").onclick = () => showCard("cost");
}
// showCard opens Insights at one card and marks it briefly.
function showCard(id) {
  setTab("insights");
  requestAnimationFrame(() => { const c = $("#card-" + id); if (!c) return; c.scrollIntoView({ block: "nearest", behavior: "smooth" }); c.classList.add("flash"); setTimeout(() => c.classList.remove("flash"), 1200); });
}
// Azure Monitor counts everything billed; a listing misses soft-deleted data,
// versions and snapshots. The difference is hidden but paid for.
// Billed costs come from Azure Cost Management, per account; they update a few
// times a day, so one load per account is enough. When Cost Management asked
// to wait, the open account asks once more when the wait is over.
let costTimer = 0;
async function loadCosts() {
  if (!LIVE || !S.conn || !S.conn.info) { S.costs = null; return; }
  const id = S.conn.info.id;
  if (S.costs && S.costs.id === id) return;
  S.costs = { id, loading: true };
  let c;
  try { c = await api("/api/costs?id=" + encodeURIComponent(id)); } catch (e) { c = { error: e.message }; }
  if (!S.conn || !S.conn.info || S.conn.info.id !== id) return;
  S.costs = { ...c, id };
  clearTimeout(costTimer);
  if (c.retryAt) {
    costTimer = setTimeout(() => {
      if (S.conn && S.conn.info && S.conn.info.id === id && S.costs && S.costs.id === id) { S.costs = null; loadCosts(); }
    }, Math.max(1000, Date.parse(c.retryAt) - Date.now() + 1500));
  }
  renderStrip();
  if (S.tab === "insights") renderInsights();
  if (S.tab === "traffic") renderTraffic();
}
// costGroup sorts a billed meter into the groups the cost card shows.
function costGroup(row) {
  const c = (row.category || "").toLowerCase(), m = (row.meter || "").toLowerCase(), u = (row.unit || "").toLowerCase();
  if (c.includes("defender")) return "Microsoft Defender for Storage";
  if (m.includes("retrieval") || m.includes("early delete")) return "Data retrieval and early deletion";
  if (m.includes("data stored") || u.includes("gb/month")) return "Storage";
  if (c.includes("bandwidth") || m.includes("data transfer") || c.includes("rtn preference")) return "Data transfer";
  if (m.includes("operations") || u === "10k") return "Operations";
  return row.category || "Other";
}
function costGroups(p) {
  const g = new Map();
  for (const r of (p && p.rows) || []) { const k = costGroup(r); const e = g.get(k) || { name: k, cost: 0, rows: [] }; e.cost += r.cost; e.rows.push(r); g.set(k, e); }
  return [...g.values()].sort((a, b) => b.cost - a.cost);
}
const monthName = d => new Date(d + "T00:00:00Z").toLocaleDateString(undefined, { month: "long", timeZone: "UTC" });
const dayRange = p => { const f = new Date(p.from + "T00:00:00Z"), t = new Date(p.to + "T00:00:00Z"), o = { day: "numeric", month: "short", timeZone: "UTC" }; return f.toLocaleDateString(undefined, o) + "–" + t.toLocaleDateString(undefined, o); };
const qty = r => (/10k/i.test(r.unit) ? fmtInt(Math.round(r.quantity * 10000)) + " operations" : /gb\/month/i.test(r.unit) ? fmtInt(Math.round(r.quantity)) + " GB-months" : /gb/i.test(r.unit) ? fmtInt(Math.round(r.quantity)) + " GB" : fmtInt(r.quantity) + " × " + r.unit);

// Azure Monitor's capacity is loaded per account, and again for each new scan,
// so the comparison never mixes accounts or times.
async function loadMonitor() {
  if (!LIVE || !S.conn || !S.conn.info || !S.root || S.root.kind !== 0) { S.monitor = null; return; }
  const id = S.conn.info.id, key = id + "|" + S.meta.rev;
  if (S.monitor && S.monitor.key === key) return;
  let m;
  try { m = await api("/api/capacity?id=" + encodeURIComponent(id)); } catch { return; }
  if (!S.conn || !S.conn.info || S.conn.info.id !== id) return;
  S.monitor = { ...m, id, key };
  S.since = null;
  if (m.at && S.meta.indexed) {
    try { const s = await api("/api/since?t=" + monTime(m)); if (s.ok) S.since = { ...s, key }; } catch {}
  }
  renderStrip();
  renderNotes();
  if (S.tab === "insights") renderInsights();
}
// hiddenGap compares what Azure Monitor counts (what is billed) with what the
// scan listed. Measured: the scan listed versions, snapshots and soft-deleted
// items, so the hidden part is known by category and tier, and only a small
// residual stays unexplained. Not measured: the whole difference is hidden,
// and only Azure Monitor's split by tier says where it sits.
function hiddenGap() {
  const mon = S.monitor, r = S.root;
  if (!mon || mon.error || !r || r.kind !== 0 || !S.meta || !comparable()) return null;
  const measured = !!S.meta.hiddenMeasured, hid = sum(r.v);
  const items = r.c + (measured ? sum(r.vc) : 0), overhead = items * ITEM_OVERHEAD;
  const listed = r.s + (measured ? hid : 0) + overhead, residual = mon.bytes - listed;
  // What Azure bills beyond the current blobs: the hidden part, whatever holds it.
  const gap = Math.max(0, mon.bytes - r.s - r.c * ITEM_OVERHEAD);
  const tiers = measured && hid > 0 ? r.vt.slice() : (mon.tiers || Z6).map((b, t) => Math.max(0, b - (r.tb[t] || 0)));
  const show = measured ? hid > 0 || Math.abs(residual) > 0 : gap > Math.max(r.s * 0.05, 256 << 20);
  return show ? { gap, mon, measured, hid, listed, residual, tiers, items, overhead } : null;
}
// comparable says whether the scan can be set against Azure Monitor's figure:
// complete, and taken no more than a day and a half before Monitor's figure
// came out (it's published about once a day).
function comparable() {
  const m = S.meta, mon = S.monitor;
  return !(m.partial || m.errors > 0) && !(mon && monTime(mon) && m.now < monTime(mon) - 36 * 3600);
}
// notComparable says why the scan isn't compared with Azure Monitor, if it isn't.
function notComparable() {
  const m = S.meta, mon = S.monitor;
  if (!mon || mon.error || !S.root || S.root.kind !== 0) return "";
  if (m.partial) return "This scan stopped before the end, so it isn't compared with Azure Monitor: what it didn't list would look hidden.";
  if (m.errors > 0) return `${fmtInt(m.errors)} folders couldn't be listed, so this scan isn't compared with Azure Monitor: what they hold would look hidden.`;
  if (monTime(mon) && m.now < monTime(mon) - 36 * 3600) return `This scan is from ${fmtDate(m.now)}, older than Azure Monitor's figure (${fmtDate(monTime(mon))}), so the two aren't compared. Scan again to compare.`;
  return "";
}
// hiddenCauses lists what most likely makes up the hidden part. It is inferred
// from the account's settings, not measured.
function hiddenCauses() {
  const svc = S.conn && S.conn.svc, hns = S.conn && S.conn.hns, parts = [];
  if (svc && svc.softDelete) parts.push(`soft-deleted data (kept ${svc.softDeleteDays} days here)`);
  if (!hns && svc && svc.versioning) parts.push("previous versions");
  if (!hns) parts.push("snapshots");
  parts.push("data deleted or changed since Azure Monitor's daily figure");
  return parts;
}
function hiddenText(h) {
  return `Azure Monitor counts <b>${fmtBytes(h.mon.bytes)}</b> in ${fmtInt(h.mon.blobs)} blobs for this account, but this scan found ${fmtBytes(S.root.s)} in current blobs. The other <b>${fmtBytes(h.gap)}</b> is billed but not in listings. The gap is measured; what it holds is inferred from the account's settings: most likely ${hiddenCauses().join(", ")}.${S.conn && S.conn.hns ? " In a Data Lake account a deleted folder keeps its contents until retention ends, but listings show only the folder." : ""}`;
}
// hiddenParts names what the hidden part is made of: each measured kind, then
// what no listing shows (or the listing's surplus over Azure Monitor).
function hiddenParts(h) {
  if (!h.measured) return `not measured: most likely ${hiddenCauses().slice(0, 2).join(" or ")}`;
  const L = S.meta.hidLabels || [], parts = [0, 1, 2, 3].filter(i => S.root.v[i] > 0).map(i => `${fmtBytes(S.root.v[i])} ${L[i].toLowerCase()}`);
  if (h.residual > Math.max(h.mon.bytes * 0.005, 64 << 20)) parts.push(`${fmtBytes(h.residual)} in no listing`);
  return parts.join(", ") || "nothing measured";
}
// avgRate is the scanned data's list price per GiB-month.
function avgRate() {
  const rt = rates();
  if (!rt) return 0;
  return S.root.s > 0 ? monthlyCost(S.root.tb) / (S.root.s / 2 ** 30) : rt[1];
}
// hiddenCost prices the hidden part by its tiers: measured from the listing, or
// Azure Monitor's split by tier; at the average rate only when neither is known.
function hiddenCost(h) {
  const rt = rates();
  if (!rt) return 0;
  const known = sum(h.tiers);
  if (known <= 0) return (h.gap / 2 ** 30) * avgRate();
  return h.tiers.reduce((a, b, t) => a + (b / 2 ** 30) * (rt[t] || rt[1]), 0) * (h.gap / known); // tiers give the mix; the gap is what's billed
}
// Notes are one line each, and each can be hidden for this account until the app restarts.
function renderNotes() {
  const m = S.meta, el = $("#notes");
  if (!el) return;
  const notes = [];
  const h = hiddenGap();
  if (h && h.measured && h.gap > 0) notes.push(["hidden", "alert", `<b>${fmtBytes(h.gap)}</b> of hidden data: ${esc(hiddenParts(h))}.`, `<button class="btn sm" data-card="hidden">Details</button>`]);
  else if (!h && notComparable()) notes.push(["nocompare", "info", esc(notComparable())]);
  else if (h && !h.measured) notes.push(["hidden", "alert", `<b>${fmtBytes(h.gap)}</b> is billed but not in listings: most likely ${hiddenCauses().slice(0, 2).join(" or ")}.`, `${LIVE ? `<button class="btn sm" data-measure="1">Measure it</button>` : ""}<button class="btn sm" data-card="hidden">Details</button>`]);
  if (m.partial) notes.push(["partial", "alert", "The scan was stopped early, so these numbers are incomplete."]);
  if (m.errors) {
    const samples = m.errorSamples || [], refused = samples.filter(e => / no access/.test(e));
    notes.push(["errors", "alert", refused.length
      ? `${fmtInt(m.errors)} ${m.errors === 1 ? "place" : "places"} refused access or couldn't be listed (marked ⚠), so they aren't counted: ${esc(samples.slice(0, 3).join("; "))}${m.errors > 3 ? "…" : ""}. Access can be given per container, and per folder in Data Lake.`
      : `${fmtInt(m.errors)} folders could not be listed completely (marked ⚠). First: ${esc(samples[0] || "")}`]);
  }
  if (m.accessNote) notes.push(["access", "alert", `None of these containers can be read with this sign-in, so they show empty (marked ⚠): ${esc(m.accessNote)}`]);
  if (S.conn && S.conn.anonymous) notes.push(["anon", "info", "Opened anonymously, as a public container: read-only, and account settings, costs and Azure Monitor need a sign-in."]);
  if (S.conn && S.conn.keyAuth) notes.push(["keyauth", "info", "Reading with the account key: your sign-in has no Storage Blob Data role on this account, but its role can read the account's keys, so Wastegate uses the key. Changes are made with the key too; History records them under your name. The key stays in memory only."]);
  const svc = S.conn && S.conn.svc;
  if (svc && svc.versioning && !m.hiddenMeasured && !h) notes.push(["versions", "info", "Versioning is on: previous versions are billed but not listed here.", LIVE ? `<button class="btn sm" data-measure="1">Measure hidden data</button>` : ""]);
  if (!LIVE) notes.push(["report", "info", "This is a saved report: browsing only. Open it in Wastegate to download, re-tier or delete."]);
  const key = id => m.scope + "/" + id;
  el.innerHTML = notes.filter(([id]) => !S.hiddenNotes.has(key(id))).map(([id, i, t, extra]) => `<div class="note ${i === "info" ? "info" : ""}">${ic(i)}<span class="tx" title="${esc(t.replace(/<[^>]+>/g, ""))}">${t}</span>${extra || ""}<button class="btn ghost sm iconbtn" data-hide="${id}" title="Hide this note">${ic("x")}</button></div>`).join("");
  $$("[data-card]", el).forEach(b => (b.onclick = () => showCard(b.dataset.card)));
  $$("[data-hide]", el).forEach(b => (b.onclick = () => { S.hiddenNotes.add(key(b.dataset.hide)); renderNotes(); }));
  $$("[data-measure]", el).forEach(b => (b.onclick = measureHidden));
}
function exportItems() {
  const items = [];
  if (LIVE) {
    items.push({ label: "Save report (HTML)", icon: "file", action: () => download("/api/report") });
    items.push({ label: "Folders as CSV", icon: "list", action: () => download("/api/export?what=folders") });
    items.push({ label: "Files as CSV", icon: "list", action: () => download("/api/export?what=files") });
    items.push({ label: "File types as CSV", icon: "pie", action: () => download("/api/export?what=types") });
  } else {
    items.push({ label: "File types as CSV", icon: "pie", action: () => saveText("types.csv", "extension,bytes,blobs\n" + S.data.exts.map(r => r.join(",")).join("\n")) });
  }
  return items;
}
function download(url) { const a = document.createElement("a"); a.href = url; a.download = ""; document.body.appendChild(a); a.click(); a.remove(); }
function saveText(name, text) { const a = document.createElement("a"); a.href = URL.createObjectURL(new Blob(["\ufeff" + text], { type: "text/csv" })); a.download = name; a.click(); }
// measureHidden scans the same scope again, listing versions, snapshots and soft-deleted items too.
function measureHidden() {
  const c = S.st.conn || {};
  api("/api/scan", { container: c.container || "", prefix: (c.prefix || "").replace(/\/$/, ""), include: HIDDEN_ALL }).then(refreshState, e => toast(e.message, "alert"));
}
function rescanDialog() {
  const c = S.st.conn || {};
  dialog({
    title: "Scan again",
    body: `${field("dCont", "Container", { value: c.container, hint: "empty for the whole account" })}${field("dPrefix", "Folder", { value: (c.prefix || "").replace(/\/$/, ""), hint: "optional" })}
      <label class="check measure"><input type="checkbox" id="dHid" ${S.meta && S.meta.hiddenMeasured ? "checked" : ""}><span><b>Measure hidden data</b><small>Also list previous versions, snapshots and soft-deleted blobs: billed, but not in normal listings. Takes longer on accounts with many versions.</small></span></label>`,
    actions: [{ label: "Cancel" }, { label: "Scan", kind: "primary", value: true }],
  }).then(ok => {
    if (!ok) return;
    const include = ok.form.dHid ? HIDDEN_ALL : "";
    api("/api/scan", { container: ok.form.dCont, prefix: ok.form.dPrefix, include: include || " " }).then(refreshState, e => toast(e.message, "alert"));
  });
}

// ============================================================ colors
// Tiers read as temperature: Hot is warm, Cool blue, Cold ice, Archive (offline)
// grey. Blobs without a tier (page and append blobs) and premium tiers are
// hatched: they're outside the tier system, which a texture says to anyone.
const tierColor = t => [C.nt, C.t1, C.t2, C.t3, C.t4, C.nt][t] ?? C.nt;
const hatched = t => !(t >= 1 && t <= 4);
const hatchCSS = () => `repeating-linear-gradient(135deg, ${C.nt} 0 3px, ${C.ntl} 3px 4px)`;
// tierBg is a tier as a CSS background.
const tierBg = t => (hatched(t) ? hatchCSS() : tierColor(t));
// mixBar is a CSS background for a strip of a node's tiers, left to right.
function mixBar(tb) {
  const tot = tb.reduce((a, b) => a + b, 0) || 1;
  let at = 0;
  const stops = [1, 2, 3, 4, 0, 5].filter(t => tb[t] > 0).map(t => { const from = at; at += (tb[t] / tot) * 100; return `${hatched(t) ? C.ntl : tierColor(t)} ${from.toFixed(1)}% ${at.toFixed(1)}%`; });
  return `linear-gradient(90deg, ${stops.join(", ")})`;
}
// tierPaint is how a treemap tile shows its tier in the Tier view: a colour,
// "hatch" for no tier, or { mixed: tb } for a folder without a main tier.
function tierPaint(n) {
  if (!n.k && !n.agg && !n.dust) return hatched(n.t) ? "hatch" : tierColor(n.t);
  const tb = n.k ? n.tb : n.p.tb, t = domTier(tb);
  if (t >= 0) return hatched(t) ? "hatch" : tierColor(t);
  return n.k ? { mixed: tb } : C.rest;
}
const ageIdx = mod => { if (!mod) return -1; const d = (S.meta.now - mod) / 86400; return d < 30 ? 0 : d < 90 ? 1 : d < 180 ? 2 : d < 365 ? 3 : d < 730 ? 4 : 5; };
const ageColor = i => (i < 0 ? C.file : C["a" + Math.min(5, i + 1)]);
function medianAge(ab) {
  const tot = ab.reduce((a, b) => a + b, 0);
  if (!tot) return -1;
  let acc = 0;
  for (let i = 0; i < ab.length; i++) { acc += ab[i]; if (acc >= tot / 2) return i; }
  return ab.length - 1;
}
function domTier(tb) {
  const tot = tb.reduce((a, b) => a + b, 0);
  let best = 0;
  for (let i = 1; i < 6; i++) if (tb[i] > tb[best]) best = i;
  return tot && tb[best] >= 0.6 * tot ? best : -1;
}
function typeColor(ext) {
  if (S.selExt !== null) return ext === S.selExt ? C.s1 : C.file;
  const i = S.topExts.indexOf(ext);
  return i >= 0 ? C["s" + (i + 1)] : C.file;
}
function mixColor(n) {
  if (S.mode === "tier") { const t = domTier(n.tb); return t >= 0 ? tierColor(t) : C.dirsmall; }
  if (S.mode === "age") { const a = medianAge(n.ab); return a >= 0 ? ageColor(a) : C.dirsmall; }
  return n.domExt === null || n.domExt === undefined ? C.dirsmall : S.selExt !== null ? (n.domExt === S.selExt ? C.s1 : C.dirsmall) : (S.topExts.includes(n.domExt) ? typeColor(n.domExt) : C.dirsmall);
}
// leafBg is a node's colour as a CSS background, for swatches beside names.
function leafBg(n) {
  if (S.mode !== "tier") return leafColor(n);
  const p = tierPaint(n);
  return p === "hatch" ? hatchCSS() : p.mixed ? `${mixBar(p.mixed)} bottom / 100% 35% no-repeat, ${C.dirsmall}` : p;
}
function leafColor(n) {
  if (n.dust) return mixColor(n.p);
  if (n.agg) { const c = mixColor(n.p); return c === C.dirsmall ? C.rest : c; } // likely the folder's main kind
  if (n.k) return mixColor(n);
  if (S.mode === "tier") return tierColor(n.t);
  if (S.mode === "age") return ageColor(ageIdx(n.m));
  return typeColor(n.x);
}
function lum(hex) {
  const v = parseInt(hex.slice(1), 16);
  const ch = c => { c /= 255; return c <= 0.04045 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4); };
  return 0.2126 * ch((v >> 16) & 255) + 0.7152 * ch((v >> 8) & 255) + 0.0722 * ch(v & 255);
}
const inkCache = new Map();
function labelInk(fill) {
  if (fill === C.s1 || fill === C.s2 || fill === C.s3) return "#ffffff";
  if (!inkCache.has(fill)) { const L = lum(fill); inkCache.set(fill, 1.05 / (L + 0.05) >= (L + 0.05) / 0.0545 ? "#ffffff" : "#111214"); }
  return inkCache.get(fill);
}
function legendHTML() {
  const sw = (c, l) => `<span><i class="sw" style="background:${c}"></i>${esc(l)}</span>`;
  let h = "";
  if (S.mode === "tier") h = [1, 2, 3, 4].map(i => sw(tierColor(i), TIERS[i])).join("") + sw(hatchCSS(), "No tier") + sw(`${mixBar([0, 3, 2, 0, 1, 0])} bottom / 100% 35% no-repeat, ${C.dirsmall}`, "Mixed: its tiers along the bottom");
  else if (S.mode === "age") h = ["< 30 days", "1–3 months", "3–6 months", "6–12 months", "> 1 year"].map((l, i) => sw(C["a" + (i + 1)], l)).join("") + `<span class="faint">by last modified</span>`;
  else h = (S.selExt !== null ? [sw(C.s1, S.selExt ? "." + S.selExt : "No extension")] : S.topExts.map((e, i) => sw(C["s" + (i + 1)], e ? "." + e : "No extension"))).join("") + sw(C.file, "Other types") + sw(C.dirsmall, "Mixed folders");
  return h + sw(C.rest, "Summed small blobs, mixed");
}

// ============================================================ tree (virtualized)
const RH = 28;
let rows = [];
function rebuildRows() {
  rows = [];
  const walk = n => { rows.push(n); if (n.k && n.open) for (const k of n.k) walk(k); };
  walk(S.root);
}
// A Delta table's folder holds _delta_log; a OneLake shortcut is listed by Fabric.
const isDeltaNode = n => n.k && n.k.some(c => nodeName(c) === "_delta_log");
function shortcutOf(n) {
  const f = S.conn && S.conn.fabric;
  if (!f || !(f.shortcuts || []).length || n.kind !== 2) return null;
  const r = ref(n);
  return f.shortcuts.find(s => s.path === r.path) || null;
}
function rowHTML(n, i) {
  const p = n.p ? pct(n.s, n.p.s) : 100;
  const sc = shortcutOf(n);
  const tw = n.k && n.k.length ? `<span class="tw">${ic(n.open ? "down" : "right")}</span>` : `<span class="tw"></span>`;
  const icon = n.kind === 0 ? ic("db", "fd") : n.kind === 1 ? ic("box", "fd") : n.k ? ic("folder", "fd") : n.agg ? ic("more") : `<i class="sw" style="background:${leafBg(n)}"></i>`;
  const mix = n.k ? `<span class="mix">${[1, 2, 3, 4, 0, 5].filter(t => n.tb[t] > 0).map(t => `<i style="width:${pct(n.tb[t], n.s)}%;background:${tierBg(t)}"></i>`).join("")}</span>`
    : n.agg ? "" : `<span class="pill" style="margin-left:auto">${TIERS[n.t] || "—"}</span>`;
  return `<div class="row cols${n === S.sel ? " sel" : ""}${n.agg ? " agg" : ""}" data-i="${i}">
    <span class="nm" style="padding-left:${n.d * 16}px">${tw}${icon}<span class="tx">${esc(nodeName(n))}</span>${isDeltaNode(n) ? `<span class="tag">Delta</span>` : ""}${sc ? `<span class="tag" title="Shortcut to ${esc(sc.target)}: its data lives there, so it isn't scanned">shortcut</span>` : ""}${n.f ? `<span class="warn" title="Listing failed: incomplete">${ic("alert")}</span>` : ""}</span>
    <span class="num">${fmtBytes(n.s)}</span>
    <span class="bar"><i style="width:${p > 0 ? Math.max(1, p * 0.7) : 0}px"></i><em>${fmtPct(p)}</em></span>
    <span class="num">${fmtInt(n.c)}</span>
    <span class="num muted" title="${esc(fmtDate(n.m))}">${n.agg ? "" : ago(n.m)}</span>
    ${mix}</div>`;
}
function renderTree() {
  const tree = $("#tree");
  if (!tree || S.tab !== "explorer") return;
  if (!rows.length || rows[0] !== S.root) rebuildRows();
  $("#spacer").style.height = rows.length * RH + "px";
  const top = tree.scrollTop, h = tree.clientHeight;
  const a = Math.max(0, Math.floor(top / RH) - 10), b = Math.min(rows.length, Math.ceil((top + h) / RH) + 10);
  let html = "";
  for (let i = a; i < b; i++) html += rowHTML(rows[i], i);
  const r = $("#rows");
  r.style.transform = `translateY(${a * RH}px)`;
  r.innerHTML = html;
}
function toggle(n) { n.open = !n.open; rebuildRows(); renderTree(); }
function scrollToRow(i) {
  const t = $("#tree"), top = i * RH;
  if (top < t.scrollTop) t.scrollTop = top;
  else if (top + RH > t.scrollTop + t.clientHeight) t.scrollTop = top + RH - t.clientHeight;
}
const within = (n, anc) => { for (let x = n; x; x = x.p) if (x === anc) return true; return false; };
function select(n, fromTree) {
  S.sel = n;
  if (n && !n.ref) {
    let changed = false;
    for (let x = n.p; x; x = x.p) if (!x.open) { x.open = true; changed = true; }
    if (changed) rebuildRows();
    const i = rows.indexOf(n);
    if (i >= 0 && $("#tree")) scrollToRow(i);
    renderTree();
    if (fromTree) {
      const r = rectOf.get(n);
      if (!within(n, S.focus) || !r || r.w * r.h < 150) { setFocus(n.k ? n : n.p || S.root); renderDetails(); return; }
    }
    drawOverlay();
  }
  renderDetails();
}
function wireTree() {
  const tree = $("#tree"), rowsEl = $("#rows");
  let q = false;
  tree.addEventListener("scroll", () => { if (q) return; q = true; requestAnimationFrame(() => { q = false; renderTree(); }); });
  new ResizeObserver(() => renderTree()).observe(tree);
  const rowOf = e => { const r = e.target.closest(".row"); return r ? rows[+r.dataset.i] : null; };
  // Clicks re-render the rows, so a double-click is two quick clicks on the same item.
  rowsEl.addEventListener("click", e => {
    const n = rowOf(e); if (!n) return;
    if (e.target.closest(".tw") && n.k) { toggle(n); return; }
    if (isDouble(n)) { if (n.k) { toggle(n); setFocus(n); } else if (n.kind === 3 && LIVE && !n.agg && !n.dust) previewDialog(n); return; }
    select(n, true);
  });
  rowsEl.addEventListener("contextmenu", e => { const n = rowOf(e); if (!n || n.agg) return; e.preventDefault(); select(n, false); nodeMenu(n, e); });
  tree.addEventListener("keydown", e => {
    let i = S.sel ? rows.indexOf(S.sel) : -1;
    const s = S.sel;
    switch (e.key) {
      case "ArrowDown": i = Math.min(rows.length - 1, i + 1); break;
      case "ArrowUp": i = Math.max(0, i - 1); break;
      case "ArrowRight": if (s && s.k && !s.open) { toggle(s); e.preventDefault(); return; } i = Math.min(rows.length - 1, i + 1); break;
      case "ArrowLeft": e.preventDefault(); if (s && s.k && s.open) toggle(s); else if (s && s.p) select(s.p, true); return;
      case "Enter": e.preventDefault(); if (s) setFocus(s.k ? s : s.p || S.root); return;
      default: return;
    }
    e.preventDefault();
    select(rows[Math.max(0, i)], true);
  });
}
function wireSplit() {
  const split = $("#split"), top = $("#treePane");
  split.addEventListener("pointerdown", e => {
    split.setPointerCapture(e.pointerId);
    const y0 = e.clientY, h0 = top.offsetHeight;
    const move = ev => { top.style.height = Math.max(110, Math.min(innerHeight - 300, h0 + ev.clientY - y0)) + "px"; };
    const up = () => { split.removeEventListener("pointermove", move); split.removeEventListener("pointerup", up); };
    split.addEventListener("pointermove", move);
    split.addEventListener("pointerup", up);
  });
}

// ============================================================ treemap
let W = 0, H = 0, dpr = 1, rects = [], rectOf = new Map(), hover = null;
function squarify(items, x, y, w, h, scale, emit) {
  let i = 0;
  while (i < items.length) {
    const side = Math.min(w, h), big = items[i].s * scale;
    let sum = 0, worst = Infinity, j = i;
    while (j < items.length) {
      const a = items[j].s * scale, s2 = sum + a;
      const r = Math.max((side * side * big) / (s2 * s2), (s2 * s2) / (side * side * a));
      if (r > worst) break;
      worst = r; sum = s2; j++;
    }
    const thick = sum / side;
    let off = 0;
    for (let k = i; k < j; k++) {
      const len = (items[k].s * scale) / thick;
      if (w >= h) emit(items[k], x, y + off, thick, len); else emit(items[k], x + off, y, len, thick);
      off += len;
    }
    if (w >= h) { x += thick; w -= thick; } else { y += thick; h -= thick; }
    i = j;
  }
}
function place(n, x, y, w, h, d) {
  const r = { n, x, y, w, h, d, hdr: false, open: false };
  rects.push(r);
  if (!n.dust) rectOf.set(n, r);
  if (!n.k) return;
  let ix = x, iy = y, iw = w, ih = h;
  if (d > 0) {
    if (w < 8 || h < 8) return;
    ix += 2; iy += 2; iw -= 4; ih -= 4;
    if (iw > 50 && ih > 44) { r.hdr = true; iy += 17; ih -= 17; }
  }
  if (iw < 2 || ih < 2 || n.s <= 0) return;
  r.open = true;
  const scale = (iw * ih) / n.s, items = [];
  let dust = null;
  for (const k of n.k) {
    if (k.s <= 0) continue;
    if (dust || k.s * scale < 3) { dust = dust || { dust: true, s: 0, c: 0, p: n }; dust.s += k.s; dust.c += k.c; }
    else items.push(k);
  }
  if (dust) items.push(dust);
  squarify(items, ix, iy, iw, ih, scale, (k, a, b, c, e) => place(k, a, b, c, e, d + 1));
}
function layout() { rects = []; rectOf = new Map(); if (W > 2 && H > 2 && S.focus) place(S.focus, 0, 0, W, H, 0); }
function fit(ctx, s, max) {
  if (max < 10) return "";
  const w = ctx.measureText(s).width;
  if (w <= max) return s;
  let n = Math.max(0, Math.floor((s.length * max) / w) - 1);
  while (n > 0 && ctx.measureText(s.slice(0, n) + "…").width > max) n--;
  return n > 0 ? s.slice(0, n) + "…" : "";
}
function draw() {
  const map = $("#map");
  if (!map) return;
  const ctx = map.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.fillStyle = C.panel; ctx.fillRect(0, 0, W, H);
  ctx.font = '11px "Segoe UI Variable Text", "Segoe UI", system-ui, sans-serif';
  ctx.textBaseline = "top";
  if (!S.focus || S.focus.s <= 0) { ctx.fillStyle = C.ink2; ctx.fillText("Nothing to show: this holds 0 bytes.", 14, 14); return; }
  for (const r of rects) {
    const n = r.n;
    if (r.open) {
      if (r.d === 0) continue;
      ctx.fillStyle = C.dir; ctx.fillRect(r.x + 1, r.y + 1, r.w - 2, r.h - 2);
      ctx.strokeStyle = C.frame; ctx.lineWidth = 1; ctx.strokeRect(r.x + 1.5, r.y + 1.5, r.w - 3, r.h - 3);
      if (r.hdr) { ctx.fillStyle = C.ink2; ctx.fillText(fit(ctx, nodeName(n) + "   " + fmtBytes(n.s), r.w - 12), r.x + 6, r.y + 5); }
      continue;
    }
    const paint = S.mode === "tier" ? tierPaint(n) : leafColor(n), g = r.w >= 5 && r.h >= 5 ? 1 : 0;
    const fill = paint === "hatch" ? C.nt : paint.mixed ? C.dirsmall : paint;
    ctx.fillStyle = paint === "hatch" ? hatchFill(ctx) : fill;
    const x = r.x + g, y = r.y + g, w = r.w - 2 * g, h = r.h - 2 * g;
    if (r.w > 14 && r.h > 14) { ctx.beginPath(); ctx.roundRect(x, y, w, h, 3); ctx.fill(); }
    else ctx.fillRect(x, y, w, h);
    if (paint.mixed && w > 6 && h > 10) drawMixBar(ctx, paint.mixed, x, y, w, h);
    if (w > 6 && h > 6 && (paint === "hatch" || lum(fill) > 0.7) && S.mode === "tier") { // pale tiles keep an edge
      ctx.strokeStyle = C.frame; ctx.lineWidth = 1; ctx.strokeRect(x + 0.5, y + 0.5, w - 1, h - 1);
    }
    if (r.w > 46 && r.h > 18) {
      ctx.fillStyle = labelInk(fill);
      ctx.fillText(fit(ctx, nodeName(n), r.w - 10), r.x + 5, r.y + 4);
      if (r.h > 34) { ctx.globalAlpha = 0.8; ctx.fillText(fit(ctx, fmtBytes(n.s), r.w - 10), r.x + 5, r.y + 18); ctx.globalAlpha = 1; }
    }
  }
}
// hatchFill is the No-tier texture for the treemap: diagonal lines.
function hatchFill(ctx) {
  if (!hatchPattern) {
    const c = document.createElement("canvas");
    c.width = c.height = Math.round(6 * dpr);
    const x = c.getContext("2d");
    x.fillStyle = C.nt; x.fillRect(0, 0, c.width, c.height);
    x.strokeStyle = C.ntl; x.lineWidth = Math.max(1, dpr);
    x.beginPath();
    for (const o of [-c.width, 0, c.width]) { x.moveTo(o, c.height); x.lineTo(o + c.width, 0); }
    x.stroke();
    hatchPattern = ctx.createPattern(c, "repeat");
    hatchPattern.setTransform(new DOMMatrix([1 / dpr, 0, 0, 1 / dpr, 0, 0]));
  }
  return hatchPattern;
}
// drawMixBar shows a mixed folder's tiers along the bottom of its tile.
function drawMixBar(ctx, tb, x, y, w, h) {
  const bh = Math.max(3, Math.min(8, Math.round(h * 0.18))), tot = tb.reduce((a, b) => a + b, 0) || 1;
  let at = x;
  ctx.save();
  if (w > 14 && h > 14) { ctx.beginPath(); ctx.roundRect(x, y, w, h, 3); ctx.clip(); }
  for (const t of [1, 2, 3, 4, 0, 5]) {
    if (!(tb[t] > 0)) continue;
    const sw = (tb[t] / tot) * w;
    ctx.fillStyle = hatched(t) ? hatchFill(ctx) : tierColor(t);
    ctx.fillRect(at, y + h - bh, sw, bh);
    at += sw;
  }
  ctx.restore();
}
function drawOverlay() {
  const ov = $("#ov");
  if (!ov) return;
  const ctx = ov.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, W, H);
  if (S.sel && !S.sel.ref) {
    let n = S.sel, r = rectOf.get(n);
    while (!r && n.p) { n = n.p; r = rectOf.get(n); }
    if (r && r.d > 0) {
      ctx.setLineDash(n === S.sel ? [] : [4, 3]);
      ctx.strokeStyle = C.panel; ctx.lineWidth = 4; ctx.strokeRect(r.x + 1, r.y + 1, r.w - 2, r.h - 2);
      ctx.strokeStyle = C.ink; ctx.lineWidth = 2; ctx.strokeRect(r.x + 1, r.y + 1, r.w - 2, r.h - 2);
      ctx.setLineDash([]);
    }
  }
  if (hover && hover.d > 0 && hover.n !== S.sel) { ctx.strokeStyle = C.ink; ctx.lineWidth = 1; ctx.strokeRect(hover.x + 0.5, hover.y + 0.5, hover.w - 1, hover.h - 1); }
}
function hit(x, y) {
  for (let i = rects.length - 1; i >= 0; i--) { const r = rects[i]; if (x >= r.x && x < r.x + r.w && y >= r.y && y < r.y + r.h) return r; }
  return null;
}
function showTip(r, mx, my) {
  const tip = $("#tip");
  if (!r) { tip.style.display = "none"; return; }
  const n = r.n, parent = n.dust ? n.p : n.p;
  let html = `<div class="path">${esc(parent ? full(ref(parent)) + "/" : "")}</div><b>${esc(nodeName(n))}</b>${fmtBytes(n.s)} · ${fmtPct(pct(n.s, S.root.s))} of total`;
  if (S.focus !== S.root) html += ` · ${fmtPct(pct(n.s, S.focus.s))} of ${esc(nodeName(S.focus))}`;
  if (n.k || n.agg || n.dust) {
    html += `<br>${blobs(n.c)}`;
    const mix = n.dust ? n.p : n.k ? n : null;
    if (mix && S.mode === "type" && mix.domExt != null) html += ` · mostly ${mix.domExt ? "." + esc(mix.domExt) : "no extension"}`;
    if (mix && S.mode === "tier" && domTier(mix.tb) >= 0) html += ` · mostly ${TIERS[domTier(mix.tb)]}`;
    if (n.k && n.m) html += `<br>newest change ${esc(ago(n.m))}`;
  } else html += `<br>${n.x ? "." + esc(n.x) : "no extension"} · ${TIERS[n.t] || "—"} · modified ${esc(ago(n.m))}`;
  if (n.f) html += `<br><span class="warn">Listing failed: incomplete</span>`;
  if (n.k && n !== S.focus) html += `<br><span class="faint">Double-click to zoom in · right-click for actions</span>`;
  tip.innerHTML = html;
  tip.style.display = "block";
  const tw = tip.offsetWidth, th = tip.offsetHeight;
  tip.style.left = Math.max(4, mx + 16 + tw > W ? mx - tw - 12 : mx + 16) + "px";
  tip.style.top = Math.max(4, my + 16 + th > H ? my - th - 12 : my + 16) + "px";
}
function wireMap() {
  const ov = $("#ov"), box = $("#mapBox");
  const pos = e => { const b = ov.getBoundingClientRect(); return [e.clientX - b.left, e.clientY - b.top]; };
  ov.addEventListener("mousemove", e => { const [x, y] = pos(e), r = hit(x, y); if (r !== hover) { hover = r; drawOverlay(); } showTip(r, x, y); });
  ov.addEventListener("mouseleave", () => { hover = null; drawOverlay(); $("#tip").style.display = "none"; });
  ov.addEventListener("click", e => { const r = hit(...pos(e)); if (r && !r.n.dust && r.d > 0) select(r.n, false); });
  ov.addEventListener("dblclick", e => { const r = hit(...pos(e)); if (!r) return; let n = r.n; if (!n.k) n = n.p; if (n && n !== S.focus) setFocus(n); });
  ov.addEventListener("contextmenu", e => { const r = hit(...pos(e)); if (!r || r.n.dust || r.n.agg) return; e.preventDefault(); select(r.n, false); nodeMenu(r.n, e); });
  new ResizeObserver(() => resizeMap()).observe(box);
}
function resizeMap() {
  const box = $("#mapBox");
  if (!box || S.tab !== "explorer") return;
  const b = box.getBoundingClientRect();
  dpr = window.devicePixelRatio || 1;
  hatchPattern = null; // drawn for this pixel density
  W = Math.floor(b.width); H = Math.floor(b.height);
  for (const c of [$("#map"), $("#ov")]) { c.width = Math.max(1, W * dpr); c.height = Math.max(1, H * dpr); }
  layout(); draw(); drawOverlay(); renderCrumbs();
}
function setFocus(n) {
  S.focus = n; hover = null;
  if ($("#tip")) $("#tip").style.display = "none";
  layout(); draw(); drawOverlay(); renderCrumbs();
}
function renderCrumbs() {
  const el = $("#crumbs");
  if (!el) return;
  const chain = [];
  for (let n = S.focus; n; n = n.p) chain.unshift(n);
  el.innerHTML = chain.map((n, i) => (i === chain.length - 1 ? `<b>${esc(nodeName(n))}</b>` : `<a data-i="${i}">${esc(nodeName(n))}</a>`)).join(`<span class="faint">›</span>`)
    + `<span class="hint">${fmtBytes(S.focus.s)}${S.focus.p ? " · Esc to zoom out" : ""}</span>
    <div class="seg" id="modeSeg"><button data-m="type">Type</button><button data-m="tier">Tier</button><button data-m="age">Age</button></div>`;
  $$("a", el).forEach(a => (a.onclick = () => setFocus(chain[+a.dataset.i])));
  $$("#modeSeg button").forEach(b => { b.classList.toggle("on", b.dataset.m === S.mode); b.onclick = () => setMode(b.dataset.m); });
  $("#legend").innerHTML = legendHTML();
}
function setMode(m) {
  S.mode = m;
  draw(); drawOverlay(); renderCrumbs(); renderTree();
}

// ============================================================ details panel
// WR says whether changes are offered: not in a report, and not on OneLake.
// RO: started read-only (--read-only or WASTEGATE_READ_ONLY); WR: changes can be made.
const RO = () => !!(S.st && S.st.readOnly);
const WR = () => LIVE && !RO() && !(S.conn && (S.conn.fabric || S.conn.anonymous));
function kindLabel(n) { return n.kind === 0 ? "Storage account" : n.kind === 1 ? "Container" : n.kind === 3 ? "Blob" : "Folder"; }
function opItem(n) { const r = ref(n); return { cont: r.cont, path: r.path, kind: r.kind, size: n.s, count: n.c }; }
function actionButtons(n) {
  if (!LIVE || n.agg || n.dust) return "";
  if (n.hid) return `<p class="faint" style="margin:0">A ${n.hid & 1 ? "soft-deleted item" : n.hid & 4 ? "snapshot" : "previous version"}: shown for measuring. Changing it isn't supported yet.</p>`;
  const k = n.kind;
  return `<div class="det-actions">
    ${k === 3 ? `<button class="btn sm" data-act="preview">${ic("search")}Preview</button>` : ""}
    ${WR() && (k === 1 || k === 2) ? `<button class="btn sm" data-act="upload">${ic("upload")}Upload</button>` : ""}
    ${k !== 0 ? `<button class="btn sm" data-act="download">${ic("download")}Download</button>` : ""}
    ${WR() && k !== 0 ? `<button class="btn sm" data-act="tier">${ic("layers")}Change tier</button>` : ""}
    ${WR() && k !== 0 ? `<button class="btn sm danger-soft" data-act="delete">${ic("trash")}Delete</button>` : ""}
    <button class="btn sm iconbtn" data-act="more" title="More">${ic("more")}</button></div>`;
}
function renderDetails() {
  const pane = $("#detPane");
  if (!pane) return;
  if ($("#details").hidden) { S.detStale = true; return; }
  S.detStale = false;
  const n = S.sel || S.focus || S.root;
  const r = ref(n);
  const badge = n.kind === 0 ? "db" : n.kind === 1 ? "box" : n.kind === 3 ? "file" : "folder";
  const where = n.kind === 0 ? (S.conn && S.conn.endpoint) || "" : full(r);
  pane.innerHTML = `<div class="det-head">
      <div class="det-title"><span class="badge">${ic(badge, "lg")}</span><div style="flex:1"><h3>${esc(n.kind === 0 ? S.meta.account : nodeName(n))}</h3><span class="faint">${kindLabel(n)}${n.kind === 3 && n.x ? " · ." + esc(n.x) : ""}</span></div><button class="btn ghost sm iconbtn det-close" id="detClose" title="Close">${ic("x")}</button></div>
      <div class="det-path"><span>${esc(where)}</span><button class="btn ghost sm iconbtn" id="cpPath" title="Copy path">${ic("copy")}</button></div>
      <div class="det-size"><b>${fmtBytes(n.s)}</b><span class="muted">${n.kind === 3 ? fmtInt(n.s) + " bytes" : blobs(n.c) + (n.nd ? " · " + fmtInt(n.nd) + (n.nd === 1 ? " folder" : " folders") : "")}</span></div>
      ${actionButtons(n)}
    </div><div class="det-body" id="detBody">${n.kind === 3 ? fileFacts(n) : folderBody(n)}</div>`;
  $("#cpPath").onclick = () => copy(where);
  $("#detClose").onclick = () => setDet(false);
  $$("[data-act]", pane).forEach(b => (b.onclick = e => act(b.dataset.act, [n], e)));
  if (LIVE && !n.agg && !n.dust && !n.hid) loadProps(n);
}
function fileFacts(n) {
  return `<div class="sec"><div class="facts">
    <div class="fact"><small>Last modified</small><b>${esc(fmtDay(n.m))}</b><small>${esc(ago(n.m))}</small></div>
    <div class="fact"><small>Created</small><b>${esc(fmtDay(n.cr))}</b><small>${esc(ago(n.cr))}</small></div>
    <div class="fact"><small>Access tier</small><b>${TIERS[n.t] || "—"}</b></div>
    <div class="fact"><small>Blob type</small><b>${BTYPES[n.bt] || "—"}</b></div></div></div>
    <div id="propSecs">${LIVE ? `<div class="sec empty"><span class="spinner"></span>Reading properties…</div>` : ""}</div>`;
}
function tierBars(tb, total) {
  return [1, 2, 3, 4, 0, 5].filter(i => tb[i] > 0).map(i => `<div class="hbar"><span>${TIERS[i]}</span><span class="track"><i style="width:${pct(tb[i], total)}%;background:${tierBg(i)}"></i></span><span class="v">${fmtBytes(tb[i])}</span></div>`).join("");
}
function ageBars(ab, total) {
  return ab.map((v, i) => `<div class="hbar"><span>${esc(S.meta.ageLabels ? S.meta.ageLabels[i] : AGE_SHORT[i])}</span><span class="track"><i style="width:${pct(v, total)}%;background:${C["a" + Math.min(5, i + 1)]}"></i></span><span class="v">${fmtBytes(v)}</span></div>`).join("");
}
// hiddenRows lists a folder's hidden bytes by category, exact counts on hover.
function hiddenRows(n) {
  const L = S.meta.hidLabels || [];
  return [0, 1, 2, 3].filter(i => n.v[i] > 0).map(i => `<div class="hbar"><span>${esc(L[i])}</span><span class="track"><i style="width:${pct(n.v[i], sum(n.v))}%;background:var(--warning)"></i></span><span class="v" title="${fmtInt(n.vc[i])} items · ${exact(n.v[i])}">${fmtBytes(n.v[i])}</span></div>`).join("");
}
function folderBody(n) {
  if (n.agg || n.dust) return `<div class="sec"><p class="muted">${fmtInt(n.c)} blobs too small to list one by one are summed here. Search in the Files tab to find them.</p></div>`;
  const kids = (n.k || []).filter(k => !k.agg).slice(0, 8);
  const cost = S.prices && S.prices.prices ? `<div class="fact"><small>Storage cost</small><b>${money(monthlyCost(n.tb), S.prices.prices.currency)}</b><small>per month, list price</small></div>` : "";
  return `<div class="sec"><div class="facts">
      <div class="fact"><small>Newest change</small><b>${esc(fmtDay(n.m))}</b><small>${esc(ago(n.m))}</small></div>
      <div class="fact"><small>Oldest blob</small><b>${esc(fmtDay(n.o))}</b><small>${esc(ago(n.o))}</small></div>
      <div class="fact"><small>Share of total</small><b>${fmtPct(pct(n.s, S.root.s))}</b><small>of ${fmtBytes(S.root.s)}</small></div>${cost}</div></div>
    ${n.s > 0 ? `<div class="sec"><h4>${ic("layers")}Access tiers</h4>${tierBars(n.tb, n.s)}</div>
    <div class="sec"><h4>${ic("clock")}Age (last modified)</h4>${ageBars(n.ab, n.s)}</div>` : ""}
    ${sum(n.v) > 0 ? `<div class="sec"><h4>${ic("alert")}Hidden data here</h4>${hiddenRows(n)}</div>` : ""}
    ${kids.length ? `<div class="sec"><h4>${ic("list")}Largest items</h4><div class="minilist">${kids.map(k => `<div data-pick="${(n.k || []).indexOf(k)}">${k.k ? ic("folder") : `<i class="sw" style="background:${leafBg(k)}"></i>`}<span class="tx">${esc(nodeName(k))}</span><span class="muted">${fmtBytes(k.s)}</span></div>`).join("")}</div></div>` : ""}
    <div id="propSecs"></div>`;
}
document.addEventListener("click", e => {
  const p = e.target.closest("[data-pick]");
  if (p && S.sel !== undefined) { const base = S.sel || S.focus || S.root; const k = base.k && base.k[+p.dataset.pick]; if (k) select(k, true); }
});
async function loadProps(n) {
  const r = ref(n), key = keyOf(n) + "|" + S.rev;
  let data = S.props.get(key);
  if (!data) {
    try {
      data = await api(`/api/props?cont=${encodeURIComponent(r.cont)}&path=${encodeURIComponent(r.path)}&kind=${r.kind}`);
      S.props.set(key, data);
    } catch (e) { data = { error: e.message }; }
  }
  if ((S.sel || S.focus || S.root) !== n) return;
  const box = $("#propSecs");
  if (box) box.innerHTML = propsHTML(n, data);
}
function kv(rows) {
  const r = rows.filter(([, v]) => v !== undefined && v !== null && v !== "");
  return r.length ? `<dl class="kv">${r.map(([k, v, mono]) => `<dt>${esc(k)}</dt><dd class="${mono ? "mono" : ""}">${v instanceof Object && v.html ? v.html : esc(v)}</dd>`).join("")}</dl>` : `<p class="faint" style="margin:0">Nothing set.</p>`;
}
const raw = v => ({ html: v });
function hd(h, k) { return h ? h[k] : undefined; }
function httpDate(s) { if (!s) return undefined; const t = Date.parse(s); return isNaN(t) ? s : `${fmtDate(t / 1000)} (${ago(t / 1000)})`; }
function b64hex(s) { try { return [...atob(s)].map(c => c.charCodeAt(0).toString(16).padStart(2, "0")).join(""); } catch { return s; } }
function sec(title, iconName, inner, open = true, badge = "") {
  return `<details class="sec" ${open ? "open" : ""}><summary>${ic("right", "chev")}${ic(iconName)}${esc(title)}${badge}</summary>${inner}</details>`;
}
function propsHTML(n, d) {
  if (d.error) return `<div class="sec"><div class="err">${esc(d.error)}</div></div>`;
  let out = "";
  if (d.acl) {
    out += sec("Access control (Data Lake)", "shield", kv([["Owner", d.acl.owner, true], ["Group", d.acl.group, true], ["Permissions", d.acl.permissions, true],
      ["ACL", d.acl.acl ? raw(d.acl.acl.split(",").map(x => `<div class="mono">${esc(x)}</div>`).join("")) : ""]]));
  } else if (d.aclError) out += sec("Access control", "shield", `<p class="faint" style="margin:0">${esc(d.aclError)}</p>`, false);
  if (n.kind === 3) {
    const h = d.headers || {};
    const blocks = d.blocks ? (d.blocks.count === 0 ? "Uploaded in one request (Put Blob)" : `Uploaded in ${fmtInt(d.blocks.count)} block${d.blocks.count === 1 ? "" : "s"}${d.blocks.count > 1 ? ` of ${fmtBytes(d.blocks.min)}${d.blocks.max !== d.blocks.min ? "–" + fmtBytes(d.blocks.max) : ""}` : ""}`) : d.blocksError ? "" : undefined;
    const created = Date.parse(h["x-ms-creation-time"]), modified = Date.parse(h["last-modified"]);
    const once = created && modified && Math.abs(modified - created) < 2000 ? "Written once, never changed since" : created && modified ? `Changed ${ago(modified / 1000)}, ${dur((modified - created) / 1000)} after it was created` : "";
    out = sec("How it was written", "pulse", kv([
      ["Created", httpDate(h["x-ms-creation-time"])], ["Last modified", httpDate(h["last-modified"])], ["History", once],
      ["Upload", blocks], ["Blob type", h["x-ms-blob-type"]], ["Committed blocks", h["x-ms-blob-committed-block-count"]],
      ["Copied from", h["x-ms-copy-source"], true], ["Copy status", h["x-ms-copy-status"] ? `${h["x-ms-copy-status"]}${h["x-ms-copy-progress"] ? " · " + h["x-ms-copy-progress"] : ""}` : ""],
      ["Copy completed", httpDate(h["x-ms-copy-completion-time"])], ["Copy ID", h["x-ms-copy-id"], true],
      ["Last accessed", httpDate(h["x-ms-last-access-time"])],
    ])) + out;
    out += sec("Content", "file", kv([
      ["Content type", h["content-type"]], ["Encoding", h["content-encoding"]], ["Language", h["content-language"]],
      ["Disposition", h["content-disposition"]], ["Cache control", h["cache-control"]],
      ["MD5", h["content-md5"] ? `${h["content-md5"]} (${b64hex(h["content-md5"])})` : "", true], ["CRC64", h["x-ms-content-crc64"], true],
      ["ETag", h["etag"], true], ["Size", h["content-length"] ? fmtInt(h["content-length"]) + " bytes" : ""],
    ]));
    out += sec("Storage", "layers", kv([
      ["Access tier", h["x-ms-access-tier"] ? `${h["x-ms-access-tier"]}${h["x-ms-access-tier-inferred"] === "true" ? " (account default)" : ""}` : ""],
      ["Tier changed", httpDate(h["x-ms-access-tier-change-time"])], ["Archive status", h["x-ms-archive-status"]], ["Rehydrate priority", h["x-ms-rehydrate-priority"]],
      ["Encrypted", h["x-ms-server-encrypted"] === "true" ? "Yes, at rest" : h["x-ms-server-encrypted"]], ["Encryption scope", h["x-ms-encryption-scope"]],
      ["Customer key", h["x-ms-encryption-key-sha256"], true], ["Lease", h["x-ms-lease-state"] ? `${h["x-ms-lease-state"]} · ${h["x-ms-lease-status"]}${h["x-ms-lease-duration"] ? " · " + h["x-ms-lease-duration"] : ""}` : ""],
      ["Version ID", h["x-ms-version-id"], true], ["Current version", h["x-ms-is-current-version"]],
      ["Legal hold", h["x-ms-legal-hold"]], ["Immutable until", httpDate(h["x-ms-immutability-policy-until-date"])], ["Immutability mode", h["x-ms-immutability-policy-mode"]],
      ["Sealed", h["x-ms-blob-sealed"]], ["Sequence number", h["x-ms-blob-sequence-number"]], ["Resource type", h["x-ms-resource-type"]],
    ]));
    const md = Object.entries(d.metadata || {});
    out += sec("Metadata", "tag", md.length ? kv(md.map(([k, v]) => [k, v])) : `<p class="faint" style="margin:0">No metadata.</p>`, md.length > 0, `<span class="pill">${md.length}</span>`);
    const tags = d.tags || [];
    out += sec("Index tags", "tag", d.tagsError ? `<p class="faint" style="margin:0">${esc(d.tagsError)}</p>` : tags.length ? kv(tags.map(([k, v]) => [k, v])) : `<p class="faint" style="margin:0">No tags.</p>`, tags.length > 0, `<span class="pill">${tags.length}</span>`);
    const vs = d.versions || [];
    out += sec("Versions and snapshots", "copy", d.versionsError ? `<p class="faint" style="margin:0">${esc(d.versionsError)}</p>` :
      vs.length <= 1 ? `<p class="faint" style="margin:0">Only the current blob.</p>` :
        `<table class="mini"><tr><th>Kind</th><th>Modified</th><th class="num">Size</th><th>Tier</th></tr>${vs.map(v => `<tr><td>${v.snapshot ? "Snapshot" : v.current ? "Current" : v.version ? "Version" : "Blob"}${v.deleted ? " · deleted" : ""}</td><td>${esc(fmtDate(v.modified))}</td><td class="num">${fmtBytes(v.size)}</td><td>${TIERS[v.tier] || ""}</td></tr>`).join("")}</table>`,
      vs.length > 1, `<span class="pill">${vs.length}</span>`);
    out += sec("All response headers", "list", kv(Object.entries(h).sort().map(([k, v]) => [k, v, true])), false);
  }
  if (n.kind === 1 && d.container) {
    const h = d.container.headers || {};
    out += sec("Container", "box", kv([["Last modified", httpDate(h["last-modified"])], ["Public access", h["x-ms-blob-public-access"] || "None (private)"],
      ["Lease", h["x-ms-lease-state"] ? h["x-ms-lease-state"] + " · " + h["x-ms-lease-status"] : ""], ["Default encryption scope", h["x-ms-default-encryption-scope"]],
      ["Immutability policy", h["x-ms-has-immutability-policy"]], ["Legal hold", h["x-ms-has-legal-hold"]], ["Version-level immutability", h["x-ms-immutable-storage-with-versioning-enabled"]], ["ETag", h["etag"], true]]));
    const md = Object.entries(d.container.metadata || {});
    if (md.length) out += sec("Metadata", "tag", kv(md));
  } else if (n.kind === 1 && d.containerError) out += `<div class="sec"><p class="faint">${esc(d.containerError)}</p></div>`;
  if (n.kind === 0) out += accountSecs(d);
  if (d.summary && d.summary.exts && d.summary.exts.length) {
    const tot = d.summary.size || 1;
    out = sec("File types", "pie", d.summary.exts.map(([e, s, c]) => `<div class="hbar"><span>${e === "*" ? "Others" : e ? "." + esc(e) : "No extension"}</span><span class="track"><i style="width:${pct(s, tot)}%;background:${typeColor(e)}"></i></span><span class="v">${fmtBytes(s)}</span></div>`).join("")) + out;
  }
  return out;
}
function accountSecs(d) {
  const info = d.info || {}, svc = d.svc || {}, sp = d.service || {};
  const yes = b => (b === undefined || b === null ? "" : b ? "On" : "Off");
  let out = sec("Account", "db", kv([["Endpoint", d.url, true], ["Kind", d.kind || info.kind], ["Redundancy", redund(d.sku || info.sku)], ["Region", info.location],
    ["Hierarchical namespace", d.hns ? "On (Data Lake Gen2)" : "Off"], ["Default tier", info.accessTier], ["Created", info.created ? fmtDate(Date.parse(info.created) / 1000) : ""],
    ["Resource group", info.resourceGroup], ["Subscription", info.subscriptionName || info.subscription]]));
  if (d.capacity) out += sec("Azure Monitor", "pulse", kv([["Blob capacity", fmtBytes(d.capacity.bytes)], ["Blob count", fmtInt(d.capacity.blobs)], ["Containers", fmtInt(d.capacity.containers)]]));
  out += sec("Data protection", "shield", kv([["Blob soft delete", d.svc ? (svc.softDelete ? `On · ${svc.softDeleteDays} days` : "Off") : sp.DeleteRetention ? (sp.DeleteRetention.Enabled ? `On · ${sp.DeleteRetention.Days} days` : "Off") : ""],
    ["Container soft delete", d.svc ? (svc.containerSoftDelete ? `On · ${svc.containerSoftDeleteDays} days` : "Off") : ""], ["Versioning", yes(d.svc && svc.versioning)],
    ["Change feed", yes(d.svc && svc.changeFeed)], ["Point-in-time restore", yes(d.svc && svc.pointInTimeRestore)], ["Last access tracking", yes(d.svc && svc.lastAccessTracking)],
    ["Lifecycle rules", d.svc ? (svc.lifecycleRules < 0 ? "Unknown" : fmtInt(svc.lifecycleRules)) : ""]]));
  out += sec("Security", "lock", kv([["Anonymous blob access", info.publicAccess === undefined ? "" : info.publicAccess ? "Allowed" : "Not allowed"], ["Shared key access", info.sharedKey === undefined ? "" : info.sharedKey === false ? "Off (Entra ID only)" : "On"],
    ["Minimum TLS", info.minTls], ["Network access", info.networkDefault ? (info.networkDefault === "Allow" ? "All networks" : "Selected networks") : ""]]));
  return out;
}

// ============================================================ actions
function nodeMenu(n, e) {
  const items = [];
  if (n.k && n !== S.focus) items.push({ label: "Zoom in", icon: "zoom", action: () => { setTab("explorer"); setFocus(n); } });
  if (n.kind === 3 && !n.ref) items.push({ label: "Show in treemap", icon: "grid", action: () => { setTab("explorer"); select(n, true); } });
  if (LIVE && n.kind === 3) items.push({ label: "Preview", icon: "search", key: "Space", action: () => previewDialog(n) });
  if (LIVE && n.kind !== 0) {
    items.push({ label: n.kind === 3 ? "Download" : "Download as zip", icon: "download", action: () => act("zip", [n]) });
    items.push({ label: "Download to a folder…", icon: "folderOpen", action: () => act("todir", [n]) });
    if (WR()) items.push({ label: "Change access tier…", icon: "layers", action: () => act("tier", [n]) });
    if (n.kind !== 3) items.push({ label: "Scan this again", icon: "refresh", action: () => act("refresh", [n]) });
    if (n.kind !== 3) items.push({ label: "Check schema drift…", icon: "layers", action: () => driftDialog(n) });
    if (WR() && (n.kind === 1 || n.kind === 2)) { items.push({ label: "Upload files…", icon: "upload", action: () => pickFiles(n, false) }); items.push({ label: "Upload a folder…", icon: "upload", action: () => pickFiles(n, true) }); }
  }
  items.push("-");
  items.push({ label: "Copy path", icon: "copy", action: () => copy(full(ref(n))) });
  if (LIVE && S.conn) items.push({ label: "Copy URL", icon: "link", action: () => copy(blobURL(ref(n))) });
  if (S.conn && S.conn.info) items.push({ label: "Open in Azure portal", icon: "ext", action: () => window.open(portalURL(n), "_blank") });
  if (WR() && n.kind !== 0) { items.push("-"); items.push({ label: "Delete…", icon: "trash", danger: true, key: "Del", action: () => act("delete", [n]) }); }
  menu({ x: e.clientX, y: e.clientY }, items);
}
function blobURL(r) { const base = (S.conn.endpoint || "").replace(/\/?$/, "/"); return base + (r.cont ? encodeURIComponent(r.cont) + (r.path ? "/" + r.path.split("/").map(encodeURIComponent).join("/") : "") : ""); }
function portalURL(n) {
  const id = S.conn.info.id, r = ref(n);
  if (r.kind === "account") return `https://portal.azure.com/#@/resource${id}/overview`;
  return `https://portal.azure.com/#view/Microsoft_Azure_Storage/ContainerMenuBlade/~/overview/storageAccountId/${encodeURIComponent(id)}/path/${encodeURIComponent(r.cont)}`;
}
function act(what, nodes, e) {
  if (what === "more") { const n = nodes[0]; const b = e.currentTarget.getBoundingClientRect(); nodeMenu(n, { clientX: b.left, clientY: b.bottom + 4 }); return; }
  const items = nodes.map(n => (n.ref ? { ...n.ref, size: n.s, count: 1 } : opItem(n)));
  if (what === "preview") return previewDialog(nodes[0]);
  if (what === "upload") { const b = e.currentTarget.getBoundingClientRect(); return menu({ x: b.left, y: b.bottom + 4 }, [{ label: "Upload files…", icon: "file", action: () => pickFiles(nodes[0], false) }, { label: "Upload a folder…", icon: "folder", action: () => pickFiles(nodes[0], true) }]); }
  if (what === "download") return downloadDialog(items);
  if (what === "zip") return startZip(items);
  if (what === "todir") return downloadDialog(items, "dir");
  if (what === "delete") return deleteDialog(items);
  if (what === "tier") return tierDialog(items);
  if (what === "refresh") return startJob({ kind: "refresh", items });
}
async function startJob(req) {
  try { await api("/api/jobs", req); toast(req.kind === "refresh" ? "Scanning again…" : "Started: see Activity", "pulse", "Activity", () => setTab("activity")); }
  catch (e) { toast(e.message, "alert"); }
}
async function startZip(items) {
  if (items.length === 1 && items[0].kind === "file") { download(`/api/download?cont=${encodeURIComponent(items[0].cont)}&path=${encodeURIComponent(items[0].path)}&kind=file`); return; }
  try { const r = await api("/api/zip", { items }); download("/api/download?zip=" + r.id); toast("Download started in your browser", "download"); }
  catch (e) { toast(e.message, "alert"); }
}
const sumOf = items => items.reduce((a, it) => [a[0] + (it.kind === "file" ? 1 : it.count || 0), a[1] + (it.size || 0)], [0, 0]);
function itemList(items) {
  return `<div class="itemlist">${items.slice(0, 50).map(it => `<div>${ic(it.kind === "file" ? "file" : it.kind === "container" ? "box" : "folder")}<span class="tx">${esc(it.cont + (it.path ? "/" + it.path : ""))}</span><span class="muted">${fmtBytes(it.size)}</span></div>`).join("")}${items.length > 50 ? `<div class="muted">…and ${fmtInt(items.length - 50)} more</div>` : ""}</div>`;
}
function downloadDialog(items, pre) {
  const [cnt, bytes] = sumOf(items);
  const single = items.length === 1 && items[0].kind === "file";
  const acct = (S.conn && S.conn.account) || "account";
  const rec = bytes > 2 * 2 ** 30 || cnt > 1000 ? "dir" : "zip", how = pre || rec;
  const recTag = h => (h === rec ? `<span class="tag">recommended for this size</span>` : "");
  dialog({
    title: "Download " + (items.length === 1 ? (items[0].path.split("/").pop() || items[0].cont) : fmtInt(items.length) + " items"),
    body: `${itemList(items)}<p class="muted" style="margin:0">${fmtInt(cnt)} blob${cnt === 1 ? "" : "s"} · ${fmtBytes(bytes)}</p>
      <div class="radio-cards">
        <label><input type="radio" name="how" value="zip" ${how === "zip" ? "checked" : ""}><span><b>${single ? "Save with the browser" : "Save as a .zip with the browser"}${recTag("zip")}</b><small>Goes to your browser's downloads. Best up to about 2 GiB.</small></span></label>
        <label><input type="radio" name="how" value="dir" ${how === "dir" ? "checked" : ""}><span><b>Copy to a folder on this PC${recTag("dir")}</b><small>Keeps the folder structure, downloads 16 blobs at a time and can skip files you already have. Best for large or many files.</small></span></label>
      </div>
      <div id="dirOpts" style="display:grid;gap:10px">${field("dDest", "Folder", { ph: `Downloads\\Wastegate\\${acct}`, hint: "empty for Downloads\\Wastegate\\" + acct })}
      <label class="check"><input type="checkbox" id="dSkip" checked>Skip files that already exist with the same size</label></div>`,
    actions: [{ label: "Cancel" }, { label: "Download", kind: "primary", value: true }],
    onOpen: d => { const sync = () => ($("#dirOpts", d).hidden = d.querySelector("input[name=how]:checked").value !== "dir"); $$("input[name=how]", d).forEach(r => (r.onchange = sync)); sync(); },
  }).then(ok => {
    if (!ok) return;
    if (ok.form.how === "zip") startZip(items);
    else startJob({ kind: "download", items, dest: ok.form.dDest, skipExisting: ok.form.dSkip });
  });
}
function deleteDialog(items) {
  const [cnt, bytes] = sumOf(items);
  const svc = S.conn && S.conn.svc;
  const big = cnt > 100 || items.some(i => i.kind !== "file");
  const word = items.length === 1 ? (items[0].kind === "container" ? items[0].cont : items[0].path.split("/").pop()) : "delete";
  let protect;
  if (!svc) protect = `<div class="callout warn">${ic("alert")}<span>Wastegate can't tell whether soft delete is on for this account. Assume this can't be undone.</span></div>`;
  else if (svc.softDelete) protect = `<div class="callout ok">${ic("shield")}<span>Blob soft delete is on: deleted blobs can be restored for ${svc.softDeleteDays} days, and are billed until then.${items.some(i => i.kind === "container") ? (svc.containerSoftDelete ? ` Containers for ${svc.containerSoftDeleteDays} days.` : " Container soft delete is off: deleted containers can't be restored.") : ""} Undo it from Activity, under History.</span></div>`;
  else protect = `<div class="callout warn">${ic("alert")}<span>Soft delete is off for this account: this can't be undone.</span></div>`;
  const ver = svc && svc.versioning ? `<div class="callout">${ic("info")}<span>Versioning is on: the current versions become previous versions, which are kept and billed until a lifecycle rule or you delete them.</span></div>` : "";
  const hns = S.conn && S.conn.hns && items.some(i => i.kind === "folder") ? `<p class="muted" style="margin:0">Data Lake folders are deleted with one recursive request.</p>` : "";
  return dialog({
    title: "Delete " + (items.length === 1 ? kindName(items[0].kind) : fmtInt(items.length) + " items") + "?",
    body: `${itemList(items)}<p style="margin:0"><b>${fmtInt(cnt)} blob${cnt === 1 ? "" : "s"}, ${fmtBytes(bytes)}</b> will be deleted from <b>${esc(S.conn.account)}</b>.</p>${protect}${ver}${hns}
      ${big ? field("dConfirm", `Type ${word} to confirm`, { ph: word }) : ""}`,
    actions: [{ label: "Cancel" }, { label: "Delete", kind: "danger", value: true, id: "dGo" }],
    onOpen: d => {
      if (!big) return;
      const go = $("#dGo", d), inp = $("#dConfirm", d);
      go.disabled = true;
      inp.oninput = () => (go.disabled = inp.value.trim() !== word);
      inp.focus();
    },
  }).then(ok => { if (ok) startJob({ kind: "delete", items }); return ok; });
}
const kindName = k => (k === "file" ? "this blob" : k === "container" ? "this container" : "this folder");
// tierOffered says whether a tier can be chosen: with list prices loaded, a
// tier without a price doesn't exist for the account's redundancy (Archive on
// ZRS, GZRS and RA-GZRS accounts).
const tierOffered = t => { const pr = S.prices && S.prices.prices; return !pr || pr.perGB[t] > 0; };
// versionNote warns that re-tiering versioned blobs can raise the bill.
function versionNote() {
  const svc = S.conn && S.conn.svc;
  return svc && svc.versioning ? `<div class="callout warn">${ic("alert")}<span>Versioning is on. Once a blob's tier is set, Azure bills it in full in the new tier, and its earlier versions in full in theirs, though they shared their data before: this can raise the bill instead of lowering it.</span></div>` : "";
}
function tierDialog(items) {
  const [cnt, bytes] = sumOf(items);
  const pr = S.prices && S.prices.prices;
  const per = t => (pr && pr.perGB[t] > 0 ? ` · ${unitPrice(pr.perGB[t], pr.currency)} per GiB / month` : "");
  const folders = items.some(i => i.kind !== "file");
  const maybeArchive = items.length > 40 || items.some(i => (i.kind === "file" ? findTier(i) === 4 : true));
  const radio = (t, sub) => tierOffered(t)
    ? `<label><input type="radio" name="tier" value="${TIERS[t]}" ${t === 2 ? "checked" : ""}><span><b>${TIERS[t]}${per(t)}</b><small>${sub}</small></span></label>`
    : `<label class="off"><input type="radio" name="tier" value="${TIERS[t]}" disabled><span><b>${TIERS[t]}</b><small>Not available for ${esc(pr.redundancy)} accounts.</small></span></label>`;
  return dialog({
    title: "Change access tier",
    body: `${itemList(items)}<p class="muted" style="margin:0">${blobs(cnt)} · ${fmtBytes(bytes)} · block blobs only; page and append blobs are skipped.</p>
      <div class="radio-cards">
        ${radio(1, "Frequent access. Highest storage price, lowest access price.")}
        ${radio(2, "Infrequent access, kept at least 30 days.")}
        ${radio(3, "Rare access, kept at least 90 days.")}
        ${radio(4, "Offline. Reading needs rehydration (hours); kept at least 180 days.")}
      </div>
      ${folders ? `<label class="check"><input type="checkbox" id="dKeep" checked>Leave blobs already in a cooler tier where they are (choosing Hot moves them all)</label>` : ""}
      ${maybeArchive ? `<label class="check"><input type="checkbox" id="dReh">Also move archived blobs: they're rehydrated, which takes hours and is charged</label>
        <label class="field">Rehydration priority <span class="hint">for blobs leaving Archive</span><select class="input" id="dPri"><option>Standard</option><option>High</option></select></label>` : ""}
      ${versionNote()}
      <div class="callout">${ic("info")}<span>Moving to a cooler tier lowers storage cost but adds per-read costs, and deleting or moving data before the minimum days are up is charged as if it had stayed.</span></div>`,
    actions: [{ label: "Cancel" }, { label: "Change tier", kind: "primary", value: true }],
  }).then(ok => {
    if (ok) startJob({ kind: "tier", items, tier: ok.form.tier, priority: ok.form.dPri || "", tierOpts: { keepCooler: folders ? !!ok.form.dKeep : false, rehydrate: !!ok.form.dReh } });
    return ok;
  });
}
// coolTierDialog moves what the Cool-down card counted in a folder: its Hot
// blobs unchanged for the chosen time, to the chosen tier. Nothing else moves.
function coolTierDialog(n, th, target, bytes) {
  const days = [0, 30, 90, 180, 365][th];
  return dialog({
    title: "Cool down old Hot data",
    body: `${itemList([opItem(n)])}<p style="margin:0">Moves the Hot blobs here that haven't changed in ${days}+ days to <b>${TIERS[target]}</b>: ${fmtBytes(bytes)} when scanned. Newer Hot blobs, and blobs in other tiers, stay as they are. Block blobs only.</p>
      ${versionNote()}
      <div class="callout">${ic("info")}<span>Reads from ${TIERS[target]} cost more, and moving or deleting a blob within ${[0, 0, 30, 90, 180][target]} days of the change is charged as if it had stayed.</span></div>`,
    actions: [{ label: "Cancel" }, { label: `Move to ${TIERS[target]}`, kind: "primary", value: true }],
  }).then(ok => {
    if (ok) startJob({ kind: "tier", items: [opItem(n)], tier: TIERS[target], priority: "", tierOpts: { from: ["Hot"], olderThanDays: days } });
    return ok;
  });
}
function findTier(it) { const n = S.root && findNode(it.cont, it.path, "file"); return n ? n.t : -1; }


// ============================================================ file preview
// The server reads only what a preview needs (the start of a text file, a
// Parquet footer, one sheet); nothing from a blob runs as code here.
function rawURL(r) { return `/api/raw?cont=${encodeURIComponent(r.cont)}&path=${encodeURIComponent(r.path)}`; }
// parseCSV splits delimited text into rows, with quotes ("a,b" and "" escapes)
// and line breaks inside quotes.
function parseCSV(text, delim, maxRows) {
  const rows = []; let row = [], f = "", q = false, i = 0;
  const n = text.length;
  while (i < n && rows.length < maxRows) {
    const c = text[i];
    if (q) {
      if (c === '"') { if (text[i + 1] === '"') { f += '"'; i += 2; continue; } q = false; i++; continue; }
      f += c; i++; continue;
    }
    if (c === '"' && f === "") { q = true; i++; continue; }
    if (c === delim) { row.push(f); f = ""; i++; continue; }
    if (c === "\r" && text[i + 1] === "\n") { i++; continue; }
    if (c === "\n" || c === "\r") { row.push(f); rows.push(row); row = []; f = ""; i++; continue; }
    f += c; i++;
  }
  if ((f !== "" || row.length) && rows.length < maxRows) { row.push(f); rows.push(row); }
  return { rows, more: i < n };
}
// sniffDelimiter picks the delimiter that splits the first lines most evenly.
function sniffDelimiter(text, ext) {
  if (ext === "tsv" || ext === "tab") return "\t";
  if (ext === "psv") return "|";
  const lines = text.split(/\r?\n/, 21).filter(Boolean).slice(0, 20);
  let best = ",", score = -1;
  for (const d of [",", ";", "\t", "|"]) {
    const counts = lines.map(l => l.split(d).length - 1);
    const min = Math.min(...counts), max = Math.max(...counts);
    const s = min > 0 ? min * 10 - (max - min) : -1;
    if (s > score) { score = s; best = d; }
  }
  return best;
}
const delimName = d => ({ ",": "comma", ";": "semicolon", "\t": "tab", "|": "pipe" })[d] || d;
function gridHTML(rows, header = true) {
  const cols = Math.max(0, ...rows.map(r => r.length));
  const head = header && rows.length ? rows[0] : null, body = header ? rows.slice(1) : rows;
  const cell = v => `<td title="${esc(v)}">${esc(v.length > 200 ? v.slice(0, 200) + "…" : v)}</td>`;
  return `<div class="pgrid-wrap"><table class="pgrid">${head ? `<thead><tr><th class="rn"></th>${Array.from({ length: cols }, (_, i) => `<th>${esc(head[i] ?? "")}</th>`).join("")}</tr></thead>` : ""}
    <tbody>${body.map((r, i) => `<tr><td class="rn">${i + (header ? 2 : 1)}</td>${Array.from({ length: cols }, (_, j) => cell(r[j] ?? "")).join("")}</tr>`).join("")}</tbody></table></div>`;
}
function parquetHTML(pq, p) {
  const ratio = pq.columns.reduce((a, c) => a + c.rawBytes, 0) / Math.max(1, pq.columns.reduce((a, c) => a + c.bytes, 0));
  const codecs = [...new Set(pq.columns.map(c => c.codec).filter(Boolean))].join(", ");
  return `<div class="facts pfacts">
      <div class="fact"><small>Rows</small><b>${fmtInt(pq.rows)}</b><small>exact, from the footer</small></div>
      <div class="fact"><small>Columns</small><b>${fmtInt(pq.columns.length)}</b><small>${pq.nested ? "nested schema" : "flat schema"}</small></div>
      <div class="fact"><small>Row groups</small><b>${fmtInt(pq.rowGroups)}</b><small>${fmtBytes(p.size / Math.max(1, pq.rowGroups))} each on average</small></div>
      <div class="fact"><small>Compression</small><b>${esc(codecs || "—")}</b><small>${ratio > 0 ? ratio.toFixed(1) + "× smaller than raw" : ""}</small></div></div>
    <div class="pgrid-wrap"><table class="pgrid ptable"><thead><tr><th>Column</th><th>Type</th><th class="num">Nulls</th><th>Min</th><th>Max</th><th class="num">Size</th></tr></thead><tbody>
    ${pq.columns.map(c => `<tr><td><b>${esc(c.name)}</b>${c.optional ? "" : ` <span class="faint">required</span>`}${c.repeated ? ` <span class="faint">repeated</span>` : ""}</td><td>${esc(c.logical || c.type.toLowerCase())}${c.logical ? ` <span class="faint">${esc(c.type.toLowerCase())}</span>` : ""}</td><td class="num">${c.nulls < 0 ? "—" : fmtInt(c.nulls)}</td><td title="${esc(c.min)}">${esc(c.min)}</td><td title="${esc(c.max)}">${esc(c.max)}</td><td class="num" title="${fmtBytes(c.rawBytes)} raw">${fmtBytes(c.bytes)}</td></tr>`).join("")}
    </tbody></table></div>
    <p class="faint">${pq.createdBy ? `Written by ${esc(pq.createdBy)}. ` : ""}Rows aren't read: this shows the file's own metadata (${fmtBytes(pq.footerBytes)} footer).</p>`;
}
let lastClick = { key: null, t: 0 };
// isDouble says whether this click on key follows one on the same key just before.
function isDouble(key) {
  const now = Date.now(), d = lastClick.key === key && now - lastClick.t < 450;
  lastClick = d ? { key: null, t: 0 } : { key, t: now };
  return d;
}
async function previewDialog(n) {
  const r = ref(n), name = r.path.split("/").pop();
  const st = { r, name, editing: null };
  dialog({
    title: name, size: "full", body: `<div class="pv" id="pv"><div class="empty"><span class="spinner"></span>Reading the start of the file…</div></div>`, actions: [{ label: "Close" }],
    // While a save is on its way the changes aren't lost: closing doesn't ask.
    beforeClose: () => !st.editing || st.saving || !st.editing.dirty() || confirm("Discard your changes to " + name + "?"),
  });
  showPreview(st);
}
async function showPreview(st) {
  const { r, name } = st, ext = extOf(name.replace(/\.gz$/i, "")) || extOf(name);
  st.editing = null;
  let p;
  try { p = await api(`/api/preview?cont=${encodeURIComponent(r.cont)}&path=${encodeURIComponent(r.path)}`); }
  catch (e) { const el = $("#pv"); if (el) el.innerHTML = `<div class="empty">${ic("alert")}${esc(e.message)}</div>`; return; }
  const el = $("#pv");
  if (!el) return;
  const what = [`${fmtBytes(p.size)}`, p.gzip ? "gzip" : "", p.encoding || "", p.tier || ""].filter(Boolean).join(" · ");
  const partial = p.truncated ? `Showing the first ${fmtBytes(p.text.length)}${p.gzip ? " (uncompressed)" : ""} of ${fmtBytes(p.size)}${p.gzip ? " compressed" : ""}.` : "";
  const readNote = p.readBytes ? `Read ${fmtBytes(p.readBytes)} from Azure.` : "";
  const canEdit = WR() && p.editable && ["csv", "json", "text"].includes(p.kind);
  let body = "";
  switch (p.kind) {
    case "csv": {
      const delim = sniffDelimiter(p.text, ext), g = parseCSV(p.text, delim, 2000);
      body = `<div class="pv-bar"><span>${esc(delimName(delim))}-separated · ${fmtInt(g.rows.length)}${g.more || p.truncated ? "+" : ""} rows shown</span></div>${gridHTML(g.rows)}`;
      break;
    }
    case "json": {
      let t = p.text;
      if (!p.truncated && !/\.(jsonl|ndjson)$/i.test(name)) { try { t = JSON.stringify(JSON.parse(t), null, 2); } catch { } }
      body = `<pre class="pv-text">${esc(t)}</pre>`;
      break;
    }
    case "text": body = p.text ? `<pre class="pv-text">${esc(p.text)}</pre>` : `<div class="empty">${esc(p.note || "Empty.")}</div>`; break;
    case "parquet": body = parquetHTML(p.parquet, p); break;
    case "sheet": body = `<div class="pv-bar"><span>Sheet <b>${esc(p.sheet.name)}</b>${p.sheet.sheets.length > 1 ? ` · ${p.sheet.sheets.length} sheets: ${esc(p.sheet.sheets.join(", "))}` : ""}${p.sheet.more ? " · first 500 rows" : ""}</span></div>${gridHTML(p.sheet.rows, false)}`; break;
    case "image": body = `<div class="pv-media"><img src="${rawURL(r)}" alt="${esc(name)}"></div>`; break;
    case "pdf": body = `<iframe class="pv-pdf" src="${rawURL(r)}" title="${esc(name)}"></iframe>`; break;
    default: body = `<div class="empty">${ic("info")}${esc(p.note || "No preview for this kind of file.")}</div>`;
  }
  el.innerHTML = `<div class="pv-meta"><span>${esc(what)}</span>${partial ? `<span class="pill">${esc(partial)}</span>` : ""}<span class="faint">${esc(readNote)}</span><div class="grow"></div>
      ${canEdit ? `<button type="button" class="btn sm" id="pvEdit">${ic("file")}Edit</button>` : LIVE && p.editNote && ["csv", "json", "text"].includes(p.kind) ? `<span class="faint" title="${esc(p.editNote)}">Not editable here</span>` : ""}</div>${body}`;
  if ($("#pvEdit")) $("#pvEdit").onclick = () => startEdit(st, p.kind, ext);
}

// ---------- editing ----------
// csvSpans splits CSV text into rows of fields, each with its place in the
// text, so an edit replaces exactly one field and leaves every other byte as is.
function csvSpans(text, delim) {
  const rows = []; let row = [], i = 0; const n = text.length;
  for (;;) {
    const s = i; let q = false;
    if (text[i] === '"') { q = true; i++; while (i < n) { if (text[i] === '"') { if (text[i + 1] === '"') { i += 2; continue; } i++; break; } i++; } }
    while (i < n && text[i] !== delim && text[i] !== "\n" && text[i] !== "\r") i++;
    row.push({ s, e: i, q });
    if (i >= n) { rows.push(row); break; }
    if (text[i] === delim) { i++; continue; }
    i += text[i] === "\r" && text[i + 1] === "\n" ? 2 : 1;
    rows.push(row); row = [];
    if (i >= n) break;
  }
  return rows;
}
function fieldValue(text, f) {
  const raw = text.slice(f.s, f.e);
  if (!f.q) return raw;
  const close = raw.lastIndexOf('"');
  return close > 0 ? raw.slice(1, close).replace(/""/g, '"') + raw.slice(close + 1) : raw.slice(1).replace(/""/g, '"');
}
// A field keeps its quoting; it gains quotes when the new value needs them.
function serializeField(v, f, delim) {
  return f.q || v.includes(delim) || /["\r\n]/.test(v) ? '"' + v.replace(/"/g, '""') + '"' : v;
}
function eolOf(text) {
  const crlf = (text.match(/\r\n/g) || []).length, lf = (text.match(/(^|[^\r])\n/g) || []).length, cr = (text.match(/\r(?!\n)/g) || []).length;
  return { eol: crlf > 0 ? "\r\n" : "\n", mixed: (crlf > 0) + (lf > 0) + (cr > 0) > 1 };
}
async function startEdit(st, kind, ext) {
  const { r, name } = st, el = $("#pv");
  el.innerHTML = `<div class="empty"><span class="spinner"></span>Reading the whole file…</div>`;
  let doc;
  try { doc = await api(`/api/edit?cont=${encodeURIComponent(r.cont)}&path=${encodeURIComponent(r.path)}`); }
  catch (e) { el.innerHTML = `<div class="empty">${ic("alert")}${esc(e.message)}</div>`; return; }
  if (doc.reason) { el.innerHTML = `<div class="empty">${ic("info")}${esc(doc.reason)}</div>`; return; }
  const text = doc.text, isCSV = kind === "csv";
  const { eol, mixed } = eolOf(text);
  if (!isCSV && mixed) { el.innerHTML = `<div class="empty">${ic("info")}This file mixes line endings (Windows and Unix), so saving it from a text editor would change lines you didn't touch. It isn't editable here.</div>`; return; }
  el.innerHTML = `<div class="ed-bar"><span class="pill">Editing</span><span id="edCount" class="muted">No changes</span><span id="edErr" class="ed-err"></span><div class="grow"></div>
      <button type="button" class="btn sm" id="edCancel">Stop editing</button><button type="button" class="btn sm primary" id="edSave" disabled>Review and save…</button></div><div class="ed-body" id="edBody"></div>`;
  let ed;
  if (isCSV) ed = csvEditor($("#edBody"), text, sniffDelimiter(text.slice(0, 65536), ext), refresh);
  else {
    const shown = eol === "\r\n" ? text.replace(/\r\n/g, "\n") : text;
    $("#edBody").innerHTML = `<textarea class="ed-text" id="edText" spellcheck="false" wrap="off"></textarea>`;
    const ta = $("#edText");
    ta.value = shown;
    ta.oninput = refresh;
    ed = {
      result: () => (eol === "\r\n" ? ta.value.replace(/\n/g, "\r\n") : ta.value),
      summary: () => { const out = ed.result(); return out === text ? "" : textDiffSummary(text, out); },
      count: () => (ed.result() === text ? 0 : 1),
    };
  }
  st.editing = { dirty: () => ed.result() !== text };
  function validate(out) {
    if (ext === "json" || ext === "geojson") { try { JSON.parse(out.replace(/^\uFEFF/, "")); } catch (e) { return "Not valid JSON: " + e.message; } }
    if (ext === "jsonl" || ext === "ndjson") { const lines = out.split(/\r?\n/); for (let i = 0; i < lines.length; i++) { if (lines[i].trim()) { try { JSON.parse(lines[i]); } catch { return `Line ${fmtInt(i + 1)} isn't valid JSON.`; } } } }
    return "";
  }
  function refresh() {
    const out = ed.result(), changed = out !== text, err = changed ? validate(out) : "";
    $("#edCount").textContent = !changed ? "No changes" : isCSV ? `${fmtInt(ed.count())} ${ed.count() === 1 ? "cell" : "cells"} changed` : "Changed";
    $("#edErr").textContent = err;
    $("#edSave").disabled = !changed || !!err;
  }
  $("#edCancel").onclick = () => { if (st.saving || !st.editing.dirty() || confirm("Discard your changes?")) showPreview(st); };
  $("#edSave").onclick = () => reviewAndSave(st, doc, ed.result(), ed.summary());
}
function textDiffSummary(a, b) {
  const A = a.split("\n"), B = b.split("\n");
  let p = 0;
  while (p < A.length && p < B.length && A[p] === B[p]) p++;
  let s = 0;
  while (s < A.length - p && s < B.length - p && A[A.length - 1 - s] === B[B.length - 1 - s]) s++;
  const del = A.slice(p, A.length - s), add = B.slice(p, B.length - s);
  const line = (sign, t, i) => `<div class="dl ${sign === "+" ? "add" : "del"}"><span class="ln">${fmtInt(p + i + 1)}</span><span>${sign} ${esc(t.length > 300 ? t.slice(0, 300) + "…" : t)}</span></div>`;
  return `<p>${fmtInt(del.length)} ${del.length === 1 ? "line" : "lines"} replaced by ${fmtInt(add.length)}, from line ${fmtInt(p + 1)}.</p>
    <div class="diff">${del.slice(0, 40).map((t, i) => line("−", t, i)).join("")}${add.slice(0, 40).map((t, i) => line("+", t, i)).join("")}${del.length > 40 || add.length > 40 ? `<div class="faint">…</div>` : ""}</div>`;
}
// csvEditor draws only the rows in view, so files with many rows stay quick.
function csvEditor(box, text, delim, onChange) {
  const rows = csvSpans(text, delim);
  const nCols = rows.reduce((m, r) => Math.max(m, r.length), 0);
  const edits = new Map();
  const val = (r, c) => { const k = r + "," + c; return edits.has(k) ? edits.get(k) : rows[r][c] ? fieldValue(text, rows[r][c]) : ""; };
  const ERH = 28;
  box.innerHTML = `<div class="ed-grid"><div class="ed-scroll" id="edScroll" tabindex="0"><div class="ed-head" id="edHead"></div><div class="ed-spacer" id="edSpacer"></div><div class="ed-rows" id="edRows"></div><input class="ed-input" id="edInput" hidden></div></div>`;
  const sc = $("#edScroll"), rowsEl = $("#edRows"), input = $("#edInput");
  const cols = `grid-template-columns: 56px repeat(${nCols}, minmax(120px, 180px))`;
  let sel = { r: 1, c: 0 }, editing = null;
  const cellHTML = (r, c) => { const has = !!rows[r][c], k = r + "," + c; return `<div class="ec${edits.has(k) ? " edited" : ""}${sel.r === r && sel.c === c ? " sel" : ""}${has ? "" : " none"}" data-r="${r}" data-c="${c}" title="${esc(val(r, c))}">${esc(val(r, c))}</div>`; };
  function render() {
    $("#edHead").innerHTML = `<div class="er" style="${cols}"><div class="rn">1</div>${Array.from({ length: nCols }, (_, c) => cellHTML(0, c)).join("")}</div>`;
    $("#edSpacer").style.height = Math.max(0, rows.length - 1) * ERH + "px";
    const a = Math.max(1, Math.floor(sc.scrollTop / ERH) - 5), b = Math.min(rows.length, Math.ceil((sc.scrollTop + sc.clientHeight) / ERH) + 5);
    let html = "";
    for (let r = a; r < b; r++) html += `<div class="er" style="${cols}"><div class="rn">${fmtInt(r + 1)}</div>${Array.from({ length: nCols }, (_, c) => cellHTML(r, c)).join("")}</div>`;
    rowsEl.style.transform = `translateY(${(a - 1) * ERH}px)`;
    rowsEl.innerHTML = html;
  }
  function cellEl(r, c) { return sc.querySelector(`.ec[data-r="${r}"][data-c="${c}"]`); }
  function reveal(r) {
    if (r === 0) return;
    const top = (r - 1) * ERH, head = ERH;
    if (top < sc.scrollTop) sc.scrollTop = top;
    else if (top + ERH > sc.scrollTop + sc.clientHeight - head) sc.scrollTop = top + ERH - sc.clientHeight + head;
  }
  function begin(initial) {
    if (!rows[sel.r] || !rows[sel.r][sel.c]) return;
    const el = cellEl(sel.r, sel.c);
    if (!el) return;
    editing = { ...sel };
    const b = el.getBoundingClientRect(), o = sc.getBoundingClientRect();
    Object.assign(input.style, { left: b.left - o.left + sc.scrollLeft + "px", top: b.top - o.top + sc.scrollTop + "px", width: Math.max(b.width, 160) + "px", height: b.height + "px" });
    input.hidden = false;
    input.value = initial ?? val(sel.r, sel.c);
    input.focus();
    if (initial == null) input.select();
  }
  function commit() {
    if (!editing) return;
    const { r, c } = editing, v = input.value, orig = fieldValue(text, rows[r][c]);
    if (v === orig) edits.delete(r + "," + c); else edits.set(r + "," + c, v);
    editing = null; input.hidden = true;
    render(); onChange(); sc.focus();
  }
  function move(dr, dc) {
    sel = { r: Math.max(0, Math.min(rows.length - 1, sel.r + dr)), c: Math.max(0, Math.min(nCols - 1, sel.c + dc)) };
    reveal(sel.r); render();
  }
  sc.addEventListener("scroll", () => { if (!editing) render(); });
  sc.addEventListener("mousedown", e => {
    const cell = e.target.closest(".ec");
    if (!cell || e.target === input) return;
    e.preventDefault(); // keep focus where the grid puts it: the input while editing
    if (editing) commit();
    const r = +cell.dataset.r, c = +cell.dataset.c;
    sel = { r, c }; render();
    if (isDouble("cell" + r + "," + c)) begin(); else sc.focus();
  });
  input.addEventListener("keydown", e => {
    e.stopPropagation(); // the grid's own keys mustn't act on keys typed into a cell
    if (e.key === "Enter") { e.preventDefault(); commit(); move(1, 0); }
    else if (e.key === "Tab") { e.preventDefault(); commit(); move(0, e.shiftKey ? -1 : 1); }
    else if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); editing = null; input.hidden = true; sc.focus(); }
  });
  input.addEventListener("blur", () => { if (editing) commit(); });
  sc.addEventListener("keydown", e => {
    if (editing) return;
    const k = e.key;
    if (k === "ArrowDown") move(1, 0); else if (k === "ArrowUp") move(-1, 0); else if (k === "ArrowRight" || k === "Tab") move(0, e.shiftKey && k === "Tab" ? -1 : 1); else if (k === "ArrowLeft") move(0, -1);
    else if (k === "Enter" || k === "F2") begin();
    else if (k === "Delete" || k === "Backspace") { begin(""); }
    else if (k.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) { begin(k); }
    else return;
    e.preventDefault();
  });
  render();
  sc.focus();
  return {
    count: () => edits.size,
    result() {
      const reps = [];
      for (const [k, v] of edits) { const [r, c] = k.split(",").map(Number), f = rows[r][c]; reps.push({ s: f.s, e: f.e, t: serializeField(v, f, delim) }); }
      reps.sort((x, y) => x.s - y.s);
      let out = "", at = 0;
      for (const p of reps) { out += text.slice(at, p.s) + p.t; at = p.e; }
      return out + text.slice(at);
    },
    summary() {
      const head = rows[0] || [], list = [...edits].map(([k, v]) => { const [r, c] = k.split(",").map(Number); return { r, c, old: fieldValue(text, rows[r][c]), v }; }).sort((x, y) => x.r - y.r || x.c - y.c);
      const colName = c => (head[c] ? fieldValue(text, head[c]) : "") || `column ${c + 1}`;
      return `<table class="recon"><thead><tr><th>Row</th><th>Column</th><th>Before</th><th>After</th></tr></thead><tbody>${list.slice(0, 100).map(x => `<tr><td>${fmtInt(x.r + 1)}</td><td>${esc(colName(x.c))}</td><td class="faint">${esc(x.old)}</td><td>${esc(x.v)}</td></tr>`).join("")}</tbody></table>${list.length > 100 ? `<p class="faint">…and ${fmtInt(list.length - 100)} more.</p>` : ""}`;
    },
  };
}
// reviewAndSave shows what will change and what happens to the current content, then saves.
async function reviewAndSave(st, doc, out, summary) {
  const svc = (S.conn && S.conn.svc) || {}, hns = S.conn && S.conn.hns;
  // Data Lake keeps no copy of what a write overwrites, soft delete or not, and takes no snapshots.
  const keep = hns ? `<div class="callout warn">${ic("alert")}<span>Data Lake accounts keep no copy of what a save overwrites${svc.softDelete ? " (soft delete covers deletes only)" : ""}: the current content is gone once you save, and the save can't be undone.</span></div>`
    : svc.versioning ? `<div class="callout">${ic("info")}<span>Versioning is on: the current content stays as a previous version, billed until it is deleted. Undo in Activity puts it back.</span></div>`
    : svc.softDelete ? `<div class="callout">${ic("info")}<span>Soft delete is on: Azure keeps the current content as a soft-deleted snapshot for ${svc.softDeleteDays} days, billed until then. Undo in Activity puts it back.</span></div>`
    : `<label class="check"><input type="checkbox" id="dSnap" checked>Keep a snapshot of the current content first, so the save can be undone (billed until you delete it)</label>`;
  const ok = await dialog({
    title: "Save " + st.name, wide: true,
    body: `${summary}${keep}
      ${hns ? `<div class="callout">${ic("shield")}<span>Data Lake file: its owner, group and permissions are checked after saving and put back if Azure reset them.</span></div>` : ""}
      <p class="muted" style="margin:0">The whole file is written again (${fmtBytes(new Blob([out]).size)}). Its content type, metadata, tags and tier stay as they are. If someone changed it since you opened it, nothing is saved.</p>`,
    actions: [{ label: "Cancel" }, { label: "Save", kind: "primary", value: true }],
  });
  if (!ok) return;
  let res;
  st.saving = true;
  try { res = await api("/api/edit", { cont: st.r.cont, path: st.r.path, etag: doc.etag, text: out, bom: doc.bom, snapshot: !!ok.form.dSnap }); }
  catch (e) { toast("Not saved: " + e.message, "alert"); return; }
  finally { st.saving = false; }
  if (res.conflict) {
    const again = await dialog({ title: "Not saved: the file changed", body: `<p>Someone changed ${esc(st.name)} after you opened it${res.modified ? ` (last modified ${esc(fmtDate(Date.parse(res.modified) / 1000))})` : ""}. Nothing was saved.</p><p class="muted" style="margin:0">Reload to see the new version. Your edits will be lost.</p>`,
      actions: [{ label: "Keep editing" }, { label: "Reload the file", kind: "primary", value: true }] });
    if (again) showPreview(st);
    return;
  }
  toast(res.acl && res.acl !== "kept" && res.acl !== "restored" ? res.acl : `Saved ${st.name}${res.acl === "restored" ? " (access control put back)" : ""}`, res.acl && res.acl !== "kept" && res.acl !== "restored" ? "alert" : "check");
  showPreview(st);
}


// ============================================================ upload
// Files go from the browser through the app to Azure, one request per file.
// Existing names are found first; nothing is replaced unless chosen.
function uploadTarget(n) {
  if (!n || n.kind === 0 || n.kind === 3 || n.agg || n.dust) return null;
  const r = ref(n);
  return { cont: r.cont, path: r.path ? r.path.replace(/\/$/, "") + "/" : "" };
}
function pickFiles(n, folder) {
  const t = uploadTarget(n);
  if (!t) { toast("Pick a container or folder to upload into", "info"); return; }
  const inp = document.createElement("input");
  inp.type = "file"; inp.multiple = true;
  if (folder) inp.webkitdirectory = true;
  inp.onchange = () => { const files = [...inp.files].map(f => ({ file: f, rel: folder ? f.webkitRelativePath : f.name })); if (files.length) uploadDialog(t, files); };
  inp.click();
}
// filesFromDrop reads dropped files and folders, with their paths inside the drop.
async function filesFromDrop(dt) {
  const out = [], entries = [...dt.items].map(i => i.webkitGetAsEntry && i.webkitGetAsEntry()).filter(Boolean);
  const walk = async e => {
    if (e.isFile) { const f = await new Promise((res, rej) => e.file(res, rej)); out.push({ file: f, rel: e.fullPath.replace(/^\//, "") }); return; }
    const rd = e.createReader();
    for (;;) { const batch = await new Promise((res, rej) => rd.readEntries(res, rej)); if (!batch.length) break; for (const c of batch) await walk(c); }
  };
  for (const e of entries) await walk(e);
  if (!entries.length) for (const f of dt.files) out.push({ file: f, rel: f.name });
  return out;
}
async function uploadDialog(t, files) {
  const total = files.reduce((a, f) => a + f.file.size, 0), where = t.cont + "/" + t.path;
  const paths = files.map(f => t.path + f.rel);
  let existing = [];
  try { for (let i = 0; i < paths.length; i += 500) existing = existing.concat((await api("/api/upload/check", { cont: t.cont, paths: paths.slice(i, i + 500) })).existing || []); }
  catch (e) { toast("Couldn't check for existing files: " + e.message, "alert"); return; }
  const ok = await dialog({
    title: `Upload ${files.length === 1 ? files[0].rel : fmtInt(files.length) + " files"}`, wide: true,
    body: `<p style="margin:0">${fmtInt(files.length)} ${files.length === 1 ? "file" : "files"} · ${fmtBytes(total)} into <b>${esc(where.replace(/\/$/, ""))}</b></p>
      ${existing.length ? `<div class="radio-cards">
        <label><input type="radio" name="dup" value="skip" checked><span><b>Skip the ${fmtInt(existing.length)} that already exist${existing.length === 1 ? "s" : ""}</b><small>${esc(existing.slice(0, 3).map(x => x.path.split("/").pop()).join(", "))}${existing.length > 3 ? "…" : ""}</small></span></label>
        <label><input type="radio" name="dup" value="replace"><span><b>Replace them</b><small>${svcKeepsOld()}</small></span></label></div>` : `<p class="muted" style="margin:0">None of these names exist there yet.</p>`}
      <label class="field">Access tier<select class="input" id="dTier"><option value="">Account default</option><option>Hot</option><option>Cool</option><option>Cold</option><option>Archive</option></select></label>`,
    actions: [{ label: "Cancel" }, { label: "Upload", kind: "primary", value: true }],
  });
  if (!ok) return;
  const replace = ok.form.dup === "replace", skip = new Set(replace ? [] : existing.map(x => x.path));
  runUploads(t, files.filter(f => !skip.has(t.path + f.rel)), ok.form.dTier || "", replace, skip.size);
}
function svcKeepsOld() {
  const svc = (S.conn && S.conn.svc) || {};
  if (S.conn && S.conn.hns) return "Their current content is gone for good: Data Lake accounts keep no copy of what's overwritten.";
  return svc.versioning ? "Their current content stays as previous versions, billed until deleted." : svc.softDelete ? `Their current content is kept as soft-deleted snapshots for ${svc.softDeleteDays} days.` : "Their current content is gone for good: there's no versioning or soft delete on this account.";
}
function runUploads(t, files, tier, replace, skipped) {
  const total = files.reduce((a, f) => a + f.file.size, 0);
  const st = { done: 0, bytes: 0, failed: 0, errors: [], live: new Map(), xhrs: new Set(), stopped: false };
  const batch = Date.now().toString(36) + Math.random().toString(36).slice(2, 8); // one entry in the action log
  const bd = document.createElement("div");
  bd.className = "upl";
  bd.innerHTML = `<div class="upl-head"><b>Uploading to ${esc((t.cont + "/" + t.path).replace(/\/$/, ""))}</b><button class="btn ghost sm" id="uplStop">Stop</button></div><div class="prog"><i style="width:0"></i></div><div class="upl-text muted"></div><div class="upl-list"></div>`;
  layer.appendChild(bd);
  const draw = () => {
    const sent = st.bytes + [...st.live.values()].reduce((a, v) => a + v.sent, 0);
    bd.querySelector(".prog i").style.width = (total ? pct(sent, total) : 100).toFixed(1) + "%";
    bd.querySelector(".upl-text").textContent = `${fmtInt(st.done)} of ${fmtInt(files.length)} files · ${fmtBytes(sent)} of ${fmtBytes(total)}${st.failed ? ` · ${fmtInt(st.failed)} failed` : ""}`;
    bd.querySelector(".upl-list").innerHTML = [...st.live.values()].map(v => `<div><span class="tx">${esc(v.rel)}</span><span class="muted">${fmtPct(pct(v.sent, v.size || 1))}</span></div>`).join("");
  };
  bd.querySelector("#uplStop").onclick = () => { st.stopped = true; for (const x of st.xhrs) x.abort(); };
  const one = f => new Promise(resolve => {
    const x = new XMLHttpRequest(), path = t.path + f.rel, v = { rel: f.rel, size: f.file.size, sent: 0 };
    st.live.set(path, v); st.xhrs.add(x);
    x.open("POST", `/api/upload?cont=${encodeURIComponent(t.cont)}&path=${encodeURIComponent(path)}&tier=${encodeURIComponent(tier)}&replace=${replace ? 1 : 0}&batch=${batch}`);
    x.setRequestHeader("Content-Type", "application/octet-stream");
    x.upload.onprogress = e => { v.sent = e.loaded; draw(); };
    const fin = err => { st.live.delete(path); st.xhrs.delete(x); if (err) { st.failed++; if (st.errors.length < 20) st.errors.push(f.rel + ": " + err); } else { st.done++; st.bytes += f.file.size; } draw(); resolve(); };
    x.onload = () => { let d = {}; try { d = JSON.parse(x.responseText); } catch { } fin(x.status >= 300 ? d.error || "HTTP " + x.status : d.exists ? "it was created meanwhile: kept" : ""); };
    x.onerror = () => fin("network error");
    x.onabort = () => fin("stopped");
    x.send(f.file);
  });
  (async () => {
    const queue = files.slice(), workers = Array.from({ length: Math.min(3, queue.length) }, async () => { while (queue.length && !st.stopped) await one(queue.shift()); });
    await Promise.all(workers);
    draw();
    try { await api("/api/upload/done", { batch, cont: t.cont, folder: t.path, files: st.done, bytes: st.bytes, failed: st.failed + (st.stopped ? queue.length : 0), skipped, errors: st.errors }); } catch { }
    bd.querySelector("#uplStop").textContent = "Close";
    bd.querySelector("#uplStop").onclick = () => bd.remove();
    toast(st.failed ? `${fmtInt(st.done)} uploaded, ${fmtInt(st.failed)} failed: see Activity` : `Uploaded ${fmtInt(st.done)} ${st.done === 1 ? "file" : "files"}${skipped ? `, skipped ${fmtInt(skipped)}` : ""}`, st.failed ? "alert" : "check", "Activity", () => setTab("activity"));
    if (!st.failed) setTimeout(() => bd.remove(), 4000);
  })();
}
// Dropping files on a folder in the tree, or on the treemap, uploads into it.
function wireDrop() {
  const zone = $("#v-explorer");
  if (!zone || !WR()) return;
  const targetOf = e => { const row = e.target.closest && e.target.closest(".row"); const n = row && rows[+row.dataset.i]; return n && n.k ? n : n && n.p ? n.p : S.focus; };
  zone.addEventListener("dragover", e => { if ([...e.dataTransfer.types].includes("Files")) { e.preventDefault(); zone.classList.add("dropping"); } });
  zone.addEventListener("dragleave", e => { if (!zone.contains(e.relatedTarget)) zone.classList.remove("dropping"); });
  zone.addEventListener("drop", async e => {
    e.preventDefault(); zone.classList.remove("dropping");
    const n = targetOf(e), t = uploadTarget(n);
    if (!t) { toast("Drop onto a container or folder", "info"); return; }
    const files = await filesFromDrop(e.dataTransfer);
    if (files.length) uploadDialog(t, files);
  });
}


// ============================================================ traffic (Azure Monitor)
const API_NAMES = { GetBlob: "Read blob", PutBlob: "Write blob", ListBlobs: "List blobs", PutBlock: "Upload block", PutBlockList: "Commit blocks", GetBlobProperties: "Read properties", DeleteBlob: "Delete blob", SetBlobTier: "Change tier", CopyBlob: "Copy blob", GetBlockList: "Read block list", ListContainers: "List containers", GetContainerProperties: "Read container", SetBlobMetadata: "Set metadata", SetBlobProperties: "Set properties", GetBlobServiceProperties: "Read service settings", GetAccountInformation: "Read account info", AppendBlock: "Append block", PutPage: "Write pages", CreatePathFile: "Create file (Data Lake)", CreatePathDir: "Create folder (Data Lake)", AppendFile: "Append to file (Data Lake)", FlushFile: "Flush file (Data Lake)", ReadFile: "Read file (Data Lake)", ListFilesystemDir: "List folder (Data Lake)", ListFilesystemFile: "List files (Data Lake)", GetPathProperties: "Read path properties (Data Lake)", DeletePath: "Delete path (Data Lake)", RenamePathFile: "Rename file (Data Lake)" };
const RESULT_NAMES = { Success: "Succeeded", ClientOtherError: "Client errors (e.g. not found, conflict)", AuthorizationError: "Refused: no permission", AuthenticationError: "Refused: sign-in failed", ServerBusyError: "Throttled: server busy", ClientThrottlingError: "Throttled: over the account's limits", NetworkError: "Network errors", ClientTimeoutError: "Client timeouts", ServerTimeoutError: "Server timeouts", ServerOtherError: "Server errors", SASSuccess: "Succeeded (SAS)" };
const AUTH_NAMES = { OAuth: "Microsoft Entra ID", SAS: "SAS tokens", AccountKey: "Account key", Anonymous: "Anonymous (public)" };
async function loadTraffic(rng) {
  const id = S.conn && S.conn.info && S.conn.info.id;
  if (!id) return;
  S.traffic = S.traffic || {};
  const key = id + "|" + rng;
  if (S.traffic[key]) return;
  S.traffic[key] = { loading: true };
  try { S.traffic[key] = await api(`/api/traffic?id=${encodeURIComponent(id)}&range=${rng}`); } catch (e) { S.traffic[key] = { error: e.message }; }
  if (S.tab === "traffic") renderTraffic();
}
// lineChart draws one or two series over time: thin lines, the latest value
// marked, the y-axis top labelled, and every point hoverable.
function lineChart(times, series, fmt) {
  const W = 760, Hh = 150, padL = 56, padR = 12, padT = 10, padB = 22;
  const all = series.flatMap(s => s.values), hi = Math.max(1, ...all);
  const x = i => padL + (i * (W - padL - padR)) / Math.max(1, times.length - 1), y = v => padT + (1 - v / hi) * (Hh - padT - padB);
  const paths = series.map(s => `<path d="${s.values.map((v, i) => `${i ? "L" : "M"}${x(i).toFixed(1)} ${y(v).toFixed(1)}`).join("")}" fill="none" stroke="${s.color}" stroke-width="2" vector-effect="non-scaling-stroke"/>`).join("");
  const step = (W - padL - padR) / Math.max(1, times.length);
  const hit = times.map((t, i) => `<rect x="${(x(i) - step / 2).toFixed(1)}" y="${padT}" width="${step.toFixed(1)}" height="${Hh - padT - padB}" fill="transparent"><title>${esc(fmtDate(Date.parse(t) / 1000))}\n${series.map(s => `${s.name}: ${fmt(s.values[i])}`).join("\n")}</title></rect>`).join("");
  const day = t => new Date(Date.parse(t)).toLocaleDateString(undefined, { day: "numeric", month: "short" });
  return `<svg class="lchart" viewBox="0 0 ${W} ${Hh}" role="img" aria-label="${esc(series.map(s => s.name).join(" and "))} over time">
    <line x1="${padL}" x2="${W - padR}" y1="${y(0)}" y2="${y(0)}" stroke="var(--line2)"/><line x1="${padL}" x2="${W - padR}" y1="${y(hi)}" y2="${y(hi)}" stroke="var(--line)" stroke-dasharray="2 3"/>
    <text x="${padL - 6}" y="${y(hi) + 4}" text-anchor="end">${esc(fmt(hi))}</text><text x="${padL - 6}" y="${y(0) + 4}" text-anchor="end">0</text>
    <text x="${padL}" y="${Hh - 6}">${esc(day(times[0]))}</text><text x="${W - padR}" y="${Hh - 6}" text-anchor="end">${esc(day(times[times.length - 1]))}</text>
    ${paths}${series.map(s => `<circle cx="${x(s.values.length - 1)}" cy="${y(s.values[s.values.length - 1])}" r="3" fill="${s.color}"/>`).join("")}${hit}</svg>`;
}
function splitTable(rows, total, names, cols) {
  return `<table class="recon"><thead><tr><th></th><th class="num">Requests</th><th>Share</th>${cols.map(c => `<th class="num">${c.label}</th>`).join("")}</tr></thead><tbody>
    ${rows.map(r => `<tr><td>${esc(names[r.name] || r.name)}${names[r.name] ? ` <span class="faint">${esc(r.name)}</span>` : ""}</td><td class="num">${fmtInt(r.requests)}</td><td><span class="share"><span class="track"><i style="width:${pct(r.requests, total)}%"></i></span><span class="num">${fmtPct(pct(r.requests, total))}</span></span></td>${cols.map(c => `<td class="num">${c.fmt(r)}</td>`).join("")}</tr>`).join("")}</tbody></table>`;
}
function renderTraffic() {
  const v = $("#v-traffic");
  if (!v) return;
  const id = S.conn && S.conn.info && S.conn.info.id;
  if (!LIVE || !id) { v.innerHTML = `<div class="pane" style="flex:1"><div class="empty">${ic("info")}Traffic comes from Azure Monitor: sign in with Microsoft Entra ID and pick the account from the list.</div></div>`; return; }
  const rng = S.trRange || "7d", t = (S.traffic || {})[id + "|" + rng];
  if (!t) loadTraffic(rng);
  const seg = `<div class="seg" id="trRange">${[["24h", "24 hours"], ["7d", "7 days"], ["30d", "30 days"]].map(([k, l]) => `<button data-r="${k}" class="${k === rng ? "on" : ""}">${l}</button>`).join("")}</div>`;
  if (!t || t.loading) { v.innerHTML = `<div class="cards"><div class="card wide"><h3>${ic("pulse")}Traffic${seg}</h3><div class="empty"><span class="spinner"></span>Reading Azure Monitor…</div></div></div>`; wireRange(); return; }
  if (t.error && !t.points.length) { v.innerHTML = `<div class="cards"><div class="card wide"><h3>${ic("pulse")}Traffic${seg}</h3><p>${esc(t.error)}</p></div></div>`; wireRange(); return; }
  const failed = t.byResult.filter(r => r.name !== "Success").reduce((a, r) => a + r.requests, 0);
  const throttled = t.byResult.filter(r => /Throttling|ServerBusy/.test(r.name)).reduce((a, r) => a + r.requests, 0);
  const lat = t.points.reduce((a, p) => a + p.latency * p.requests, 0) / Math.max(1, t.points.reduce((a, p) => a + (p.latency ? p.requests : 0), 0));
  const avail = Math.min(...t.points.filter(p => p.requests).map(p => p.avail), 100);
  const times = t.points.map(p => p.t);
  const lm = S.costs && S.costs.lastMonth, groups = lm ? costGroups(lm) : [];
  const g = n => groups.find(x => x.name === n);
  const dt = g("Data transfer"), ops = g("Operations"), def = g("Microsoft Defender for Storage");
  const gbOut = dt ? dt.rows.filter(r => /out/i.test(r.meter)).reduce((a, r) => a + r.quantity, 0) : 0;
  const perGB = dt && gbOut ? dt.rows.filter(r => /out/i.test(r.meter)).reduce((a, r) => a + r.cost, 0) / gbOut : 0;
  const cost = lm ? `<div class="card"><h3>${ic("coins")}What traffic cost${tagHTML("actual, " + monthName(lm.from))}</h3>
      ${kv([["Operations", ops ? money(ops.cost, lm.currency) : "—"], ["Data transfer", dt ? money(dt.cost, lm.currency) + (perGB ? ` · ${unitPrice(perGB, lm.currency)} per GB out` : "") : "—"], ["Microsoft Defender for Storage", def ? money(def.cost, lm.currency) : "—"], ["All traffic", money((ops ? ops.cost : 0) + (dt ? dt.cost : 0) + (def ? def.cost : 0), lm.currency) + ` of ${money(lm.total, lm.currency)}`]])}
      ${perGB && t.out ? `<p class="faint">At ${esc(monthName(lm.from))}'s rate, this range's ${fmtBytes(t.out)} out would cost about ${money((t.out / 1e9) * perGB, lm.currency)}.</p>` : ""}</div>`
    : `<div class="card"><h3>${ic("coins")}What traffic cost</h3><p class="muted">${esc((S.costs && S.costs.error) || "Billed costs are loading, or aren't readable with this sign-in.")}</p></div>`;
  const notes = [];
  const pctOf = n => pct(n, t.requests);
  if (failed && pctOf(failed) >= 5) notes.push(`${fmtPct(pctOf(failed))} of requests failed (${fmtInt(failed)}). Client errors are usually checks for blobs that don't exist; each is still billed as an operation${def ? " and counted by Defender" : ""}.`);
  const list = t.byApi.find(a => a.name === "ListBlobs");
  if (list && pctOf(list.requests) >= 15) notes.push(`Listing is ${fmtPct(pctOf(list.requests))} of all requests (${fmtInt(list.requests)}), returning ${fmtBytes(list.out)} of listings: a job may be listing more often or more widely than it needs.`);
  const anon = t.byAuth.find(a => a.name === "Anonymous");
  if (anon && anon.requests) notes.push(`${fmtInt(anon.requests)} anonymous ${anon.requests === 1 ? "request" : "requests"}: someone reached this account without signing in.`);
  if (throttled) notes.push(`${fmtInt(throttled)} requests were throttled: clients went faster than the account allows.`);
  const logs = t.logs || {};
  const perMonth = t.requests * (30 * 24 * 3600 * 1000) / Math.max(1, Date.parse(times[times.length - 1] || 0) - Date.parse(times[0] || 0) + (rng === "24h" ? 3600e3 : rng === "7d" ? 6 * 3600e3 : 86400e3));
  const who = logs.configured
    ? `<p>Resource logs (${esc((logs.categories || []).join(", "))}) go to ${logs.workspace ? "the Log Analytics workspace <b>" + esc(logs.workspace.split("/").pop()) + "</b>" : "storage account <b>" + esc((logs.storage || "").split("/").pop()) + "</b>"}. Who made the requests (IP addresses, apps, identities) and which folders are read most can be queried from there.</p>`
    : `<p>Not recorded. This account's resource logs aren't sent anywhere, so who made these requests (IP addresses, apps, identities) and which folders are read most can't be known, for this period or before.</p>
       <p class="muted">Turning on Diagnostic settings for blob logs (StorageRead, StorageWrite, StorageDelete) records each request. Sent to Log Analytics they are billed by volume: at this account's pace, about ${fmtInt(Math.round(perMonth / 1e6 * 10) / 10)} million entries a month, roughly ${fmtBytes(perMonth * 1000)} at an assumed ~1 KB each.</p>`;
  v.innerHTML = `<div class="cards">
    <div class="card wide"><h3>${ic("pulse")}Traffic${tagHTML("measured, Azure Monitor")}${seg}</h3>
      <div class="facts tfacts">
        <div class="fact"><small>Requests</small><b>${fmtInt(t.requests)}</b><small>${esc(rng)}</small></div>
        <div class="fact"><small>Data out</small><b>${fmtBytes(t.out)}</b><small>downloads and responses</small></div>
        <div class="fact"><small>Data in</small><b>${fmtBytes(t.in)}</b><small>uploads and requests</small></div>
        <div class="fact"><small>Failed</small><b>${fmtPct(pctOf(failed))}</b><small>${fmtInt(failed)} requests</small></div>
        <div class="fact"><small>Latency</small><b>${lat ? Math.round(lat) + " ms" : "—"}</b><small>average, end to end</small></div>
        <div class="fact"><small>Availability</small><b>${isFinite(avail) ? avail.toFixed(2) + "%" : "—"}</b><small>lowest ${rng === "24h" ? "hour" : rng === "7d" ? "6 hours" : "day"}</small></div></div>
      ${notes.length ? `<div class="tnotes">${notes.map(n => `<div class="callout">${ic("info")}<span>${n}</span></div>`).join("")}</div>` : ""}
      <div class="dgrid">
        <div><h4 class="minihead">Requests</h4>${times.length > 1 ? lineChart(times, [{ name: "Requests", color: "var(--s1)", values: t.points.map(p => p.requests) }], n => fmtInt(Math.round(n))) : `<p class="faint">No data.</p>`}</div>
        <div><h4 class="minihead">Data in and out <span class="lg"><i class="sw" style="background:var(--s1)"></i>Out <i class="sw" style="background:var(--s2)"></i>In</span></h4>${times.length > 1 ? lineChart(times, [{ name: "Out", color: "var(--s1)", values: t.points.map(p => p.out) }, { name: "In", color: "var(--s2)", values: t.points.map(p => p.in) }], fmtBytes) : `<p class="faint">No data.</p>`}</div>
      </div></div>
    <div class="card wide"><h3>${ic("list")}By operation</h3>${splitTable(t.byApi.slice(0, 15), t.requests, API_NAMES, [{ label: "Data out", fmt: r => fmtBytes(r.out) }, { label: "Data in", fmt: r => fmtBytes(r.in) }])}</div>
    <div class="card"><h3>${ic("check")}By result</h3>${splitTable(t.byResult, t.requests, RESULT_NAMES, [])}</div>
    <div class="card"><h3>${ic("key")}By sign-in type</h3>${splitTable(t.byAuth, t.requests, AUTH_NAMES, [])}</div>
    ${cost}
    <div class="card"><h3>${ic("user")}Who and what</h3>${who}</div>
  </div>`;
  wireRange();
}
function wireRange() { $$("#trRange button").forEach(b => (b.onclick = () => { S.trRange = b.dataset.r; renderTraffic(); })); }
const tagHTML = t => `<span class="tag">${t}</span>`;


// ============================================================ lifecycle rules
async function loadLifecycle(force) {
  if (!LIVE || !S.conn || !S.conn.info) return;
  if (S.lc && S.lc.id === S.conn.info.id && !force) return;
  S.lc = { id: S.conn.info.id, loading: true };
  try { S.lc = { ...(await api("/api/lifecycle")), id: S.conn.info.id }; } catch (e) { S.lc = { id: S.conn.info.id, error: e.message }; }
  if (S.tab === "insights") renderInsights();
}
// lcSummary says what one Azure policy rule does, in words.
function lcSummary(rule) {
  const d = (rule.definition || {}), a = d.actions || {}, f = d.filters || {}, out = [];
  const age = x => { const k = Object.keys(x || {})[0] || ""; return `${x[k]} days after ${k.includes("Creation") ? "creation" : k.includes("Access") ? "last access" : k.includes("TierChange") ? "the last tier change" : "last change"}`; };
  for (const [k, l] of [["tierToCool", "to Cool"], ["tierToCold", "to Cold"], ["tierToArchive", "to Archive"], ["delete", "deleted"]]) if ((a.baseBlob || {})[k]) out.push(`blobs ${l} ${age(a.baseBlob[k])}`);
  for (const [k, l] of [["version", "previous versions"], ["snapshot", "snapshots"]]) for (const [act, al] of [["delete", "deleted"], ["tierToCool", "to Cool"], ["tierToCold", "to Cold"], ["tierToArchive", "to Archive"]]) if ((a[k] || {})[act]) out.push(`${l} ${al} ${age(a[k][act])}`);
  return `${out.join("; ") || "no actions"}${(f.prefixMatch || []).length ? ` · in ${f.prefixMatch.join(", ")}` : " · whole account"}${rule.enabled === false ? " · off" : ""}`;
}
function lifecycleCard(tag) {
  if (!LIVE || !S.conn || !S.conn.info) return "";
  const l = S.lc;
  let body;
  if (!l || l.loading) body = `<div class="empty"><span class="spinner"></span>Reading the account's rules…</div>`;
  else if (l.error) body = `<p>${esc(l.error)}</p>`;
  else {
    const rules = (l.policy && l.policy.rules) || [];
    body = rules.length ? `<div class="drows">${rules.map(r => `<div>${ic("layers")}<span class="tx"><b>${esc(r.name)}</b></span><span class="dwhy">${esc(lcSummary(r))}</span></div>`).join("")}</div>` : `<p>No lifecycle rules: nothing moves to a cooler tier or gets deleted automatically.</p>`;
  }
  return `<div class="card" id="card-lifecycle"><h3>${ic("layers")}Lifecycle rules${tag("Azure settings")}<button class="btn sm" data-lc="" style="margin-left:auto">Build a rule…</button></h3>${body}</div>`;
}
// Rule names are letters and digits only: Azure rejects others.
const LC_PRESETS = {
  versions: { name: "deleteOldVersions", label: "Clean up old versions", rule: { versions: 30 } },
  cool: { name: "coolDown", label: "Cool down unchanged data", rule: { cool: 90 } },
  snapshots: { name: "deleteOldSnapshots", label: "Delete old snapshots", rule: { snapshots: 30 } },
  backups: { name: "expireBackups", label: "Expire old backups", rule: { delete: 90 } },
};
// scanScope is the scanned container or folder as a rule prefix; "" for a whole-account scan.
function scanScope() {
  const m = S.meta;
  return m && m.cont ? m.cont + "/" + (m.prefix || "") : "";
}
function newRule(preset, prefixes, overrides) {
  const p = LC_PRESETS[preset] || {};
  // On a container or folder scan the preview covers that scope only, so the rule does too unless changed.
  const pre = prefixes && prefixes.length ? prefixes : scanScope() ? [scanScope()] : [];
  return { name: p.name || "wastegateRule", prefixes: pre, by: "modified", cool: 0, cold: 0, archive: 0, delete: 0, versions: 0, snapshots: 0, ...(p.rule || {}), ...(overrides || {}) };
}
// lifecycleBuilder edits rules and shows, as they change, what they would do now.
function lifecycleBuilder(preset, prefixes, overrides) {
  const st = { rules: [newRule(preset, prefixes, overrides)], sim: null, seq: 0 };
  const svcNow = () => (S.conn && S.conn.svc) || {}; // account settings can arrive after the dialog opens
  dialog({ title: "Lifecycle rules for " + (S.conn.account || ""), size: "full", body: `<div class="lcb"><div class="lc-rules" id="lcRules"></div><div class="lc-sim" id="lcSim"></div></div>`,
    actions: WR() ? [{ label: "Close" }, { label: `Apply to ${S.conn.account}…`, kind: "primary", id: "lcApply" }] : [{ label: "Close" }],
    onOpen: d => {
      draw();
      const ap = $("#lcApply", d);
      if (ap) { ap.type = "button"; ap.onclick = () => applyRules(st); }
    } });
  function field(i, k, label, hint) {
    const r = st.rules[i];
    return `<label class="lc-f"><input type="checkbox" data-on="${i}:${k}" ${r[k] > 0 ? "checked" : ""}><span>${label}</span><input class="input" type="number" min="1" max="36500" data-d="${i}:${k}" value="${r[k] || ""}" placeholder="days" ${r[k] > 0 ? "" : "disabled"}><span class="faint">${hint}</span></label>`;
  }
  function draw() {
    $("#lcRules").innerHTML = `<div class="lc-presets"><span class="muted">Start from:</span>${Object.entries(LC_PRESETS).map(([k, p]) => `<button type="button" class="btn sm" data-preset="${k}">${esc(p.label)}</button>`).join("")}</div>
      ${st.rules.map((r, i) => `<div class="lc-rule"><div class="lc-head"><input class="input" data-name="${i}" value="${esc(r.name)}" title="Rule name" spellcheck="false">${st.rules.length > 1 ? `<button type="button" class="btn ghost sm iconbtn" data-del="${i}" title="Remove this rule">${ic("x")}</button>` : ""}</div>
        <label class="field">Applies to<input class="input" data-pre="${i}" value="${esc(r.prefixes.join(", "))}" placeholder="the whole account, or container/folder/, … (comma-separated)" spellcheck="false"></label>
        <div class="lc-group"><b>Current blobs</b> <select class="input lc-by" data-by="${i}"><option value="modified" ${r.by !== "created" ? "selected" : ""}>by days since last change</option><option value="created" ${r.by === "created" ? "selected" : ""}>by days since creation</option>${svcNow().lastAccessTracking || r.by === "access" ? `<option value="access" ${r.by === "access" ? "selected" : ""}>by days since last read or change</option>` : ""}</select>
          ${field(i, "cool", "Move to Cool after", "")}${field(i, "cold", "Move to Cold after", "")}${tierOffered(4) ? field(i, "archive", "Move to Archive after", "offline until rehydrated") : `<label class="lc-f off"><input type="checkbox" disabled><span>Move to Archive after</span><span class="faint">not available for ${esc(S.prices.prices.redundancy)} accounts</span></label>`}${field(i, "delete", "Delete after", "")}</div>
        <div class="lc-group"><b>Previous versions</b>${field(i, "versions", "Delete after", svcNow().versioning ? "versioning is on" : "versioning is off")}</div>
        <div class="lc-group"><b>Snapshots</b>${field(i, "snapshots", "Delete after", "")}</div></div>`).join("")}
      <button type="button" class="btn sm" id="lcAdd">${ic("layers")}Add a rule</button>`;
    wire();
    simulate();
  }
  function wire() {
    const box = $("#lcRules");
    $$("[data-preset]", box).forEach(b => (b.onclick = () => { st.rules.push(newRule(b.dataset.preset, [])); draw(); }));
    $$("[data-del]", box).forEach(b => (b.onclick = () => { st.rules.splice(+b.dataset.del, 1); draw(); }));
    $("#lcAdd").onclick = () => { st.rules.push(newRule("", [])); draw(); };
    $$("[data-name]", box).forEach(el => (el.oninput = () => { st.rules[+el.dataset.name].name = el.value.trim(); simulate(); }));
    $$("[data-pre]", box).forEach(el => (el.oninput = () => { st.rules[+el.dataset.pre].prefixes = el.value.split(",").map(s => s.trim()).filter(Boolean); simulate(); }));
    $$("[data-by]", box).forEach(el => (el.onchange = () => { st.rules[+el.dataset.by].by = el.value; simulate(); }));
    $$("[data-on]", box).forEach(el => (el.onchange = () => {
      const [i, k] = el.dataset.on.split(":"), inp = box.querySelector(`[data-d="${i}:${k}"]`);
      inp.disabled = !el.checked;
      st.rules[+i][k] = el.checked ? +inp.value || ({ cool: 30, cold: 90, archive: 180, delete: 365, versions: 30, snapshots: 30 })[k] : 0;
      inp.value = st.rules[+i][k] || "";
      simulate();
    }));
    $$("[data-d]", box).forEach(el => (el.oninput = () => { const [i, k] = el.dataset.d.split(":"); st.rules[+i][k] = Math.max(0, Math.floor(+el.value || 0)); simulate(); }));
  }

  function simulate() { clearTimeout(st.timer); st.timer = setTimeout(runSim, 300); }
  async function runSim() {
    const seq = ++st.seq;
    $("#lcSim") && ($("#lcSim").innerHTML = `<div class="empty"><span class="spinner"></span>Simulating on every blob…</div>`);
    let sim;
    try { [sim] = await Promise.all([api("/api/lifecycle/simulate", { rules: st.rules }), loadReads()]); } catch (e) { st.sim = null; st.simErr = e.message; if ($("#lcSim")) $("#lcSim").innerHTML = `<div class="empty">${ic("alert")}${esc(e.message)}</div>`; return; }
    st.simErr = "";
    if (seq !== st.seq || !$("#lcSim")) return;
    st.sim = sim;
    st.simFor = JSON.stringify(st.rules);
    $("#lcSim").innerHTML = simHTML(sim);
    $("#lcCopy") && ($("#lcCopy").onclick = e => { e.preventDefault(); copy(JSON.stringify(sim.policy, null, 2)); });
    $$("[data-measure]", $("#lcSim")).forEach(b => (b.onclick = () => { closeDialog(); measureHidden(); }));
  }
  function simHTML(sim) {
    const pr = S.prices && S.prices.prices, rt = rates(), cur = pr && pr.currency;
    const cost = (a, to) => (rt ? a.byTier.reduce((x, b, t) => x + (b / 2 ** 30) * ((rt[t] || rt[1]) - (to == null ? 0 : rt[to])), 0) : 0);
    const rows = [
      ["Delete current blobs", sim.delete, cost(sim.delete)], ["Delete previous versions", sim.delVersions, cost(sim.delVersions)], ["Delete snapshots", sim.delSnapshots, cost(sim.delSnapshots)],
      ["Move to Archive", sim.toArchive, cost(sim.toArchive, 4)], ["Move to Cold", sim.toCold, cost(sim.toCold, 3)], ["Move to Cool", sim.toCool, cost(sim.toCool, 2)],
    ].filter(r => r[1].count);
    let saving = rows.reduce((a, r) => a + r[2], 0);
    const less = c => (c >= 0.01 ? "−" + money(c, cur) : "under " + money(0.01, cur));
    // Moved data that's read costs more: unless every rule goes by last access, count a month of reads as if from it.
    const to = sim.toArchive.count ? 4 : sim.toCold.count ? 3 : sim.toCool.count ? 2 : 0;
    const rd = S.reads && !S.reads.loading && !S.reads.error ? S.reads : null;
    const rc = to && rt && rd && st.rules.some(r => r.by !== "access") ? readCost(pr, to, rd, S.meta.hns) : 0;
    saving -= rc;
    const once = pr ? (sim.toCool.count * pr.write10k[2] + sim.toCold.count * pr.write10k[3] + sim.toArchive.count * pr.write10k[4]) / 10000 : 0;
    const notes = [];
    if (!sim.measured && (st.rules.some(r => r.versions || r.snapshots))) notes.push(`This scan didn't list previous versions and snapshots, so they aren't counted here. <button type="button" class="btn sm" data-measure="1">Measure hidden data</button>`);
    const svc = svcNow();
    if (svc.softDelete && (sim.delete.count + sim.delVersions.count + sim.delSnapshots.count)) notes.push(`Soft delete is on: what the rules delete stays recoverable, and billed, for ${svc.softDeleteDays} more days.`);
    if (sim.keptVersions.count) notes.push(`Previous versions newer than the limit stay: ${fmtBytes(sim.keptVersions.bytes)} now. With the rule, the total settles around the versions made in that many days, instead of growing.`);
    if (rc >= 0.01) notes.push(`Which data is read isn't known, so the last 30 days of reads count as if all came from what moves. ${svc.lastAccessTracking ? "Go by days since last read or change to move only data nobody reads." : "Last access tracking would show which data is read."}`);
    if (sim.toArchive.count) notes.push("Archived blobs are offline: reading one takes hours of rehydration and costs more. Blobs leaving Cool, Cold or Archive before 30, 90 or 180 days are charged as if they had stayed.");
    notes.push("Azure runs lifecycle rules about once a day; changes can take up to 24 hours to start.");
    const flist = a => a.folders.slice(0, 5).map(f => `<div>${ic("folder")}<span class="tx">${esc(f.cont + "/" + f.path)}</span><span class="muted">${fmtBytes(f.bytes)}</span></div>`).join("");
    return `<h4 class="minihead">What these rules would do today${tagHTML(sim.measured ? "simulated on every blob" : "simulated on current blobs")}</h4>
      ${rows.length ? `<table class="recon"><thead><tr><th></th><th class="num">Items</th><th class="num">Size</th><th class="num">Storage cost</th></tr></thead><tbody>
        ${rows.map(([l, a, c]) => `<tr><td><details class="meters"><summary>${l}</summary><div class="minilist">${flist(a)}</div></details></td><td class="num">${fmtInt(a.count)}</td><td class="num" title="${exact(a.bytes)}">${fmtBytes(a.bytes)}</td><td class="num">${rt ? less(c) + "/mo" : "—"}</td></tr>`).join("")}
        ${rc >= 0.01 ? `<tr><td title="${fmtInt(rd.ops)} reads of ${fmtBytes(rd.bytes)} in the last 30 days, all counted as from the moved data">Reads, at most</td><td></td><td></td><td class="num">+${money(rc, cur)}/mo</td></tr>` : ""}
        <tr class="total"><td><b>In all</b></td><td></td><td></td><td class="num"><b>${!rt ? "—" : saving < 0 ? `+${money(-saving, cur)} / month, at most` : less(saving) + " / month"}</b></td></tr></tbody></table>
        ${once ? `<p class="muted">One-off: ${fmtInt(sim.toCool.count + sim.toCold.count + sim.toArchive.count)} tier changes, about ${money(once, cur)} in write operations.</p>` : ""}`
      : `<p class="muted">Nothing in this account matches these rules today.</p>`}
      ${notes.map(n => `<div class="callout">${ic("info")}<span>${n}</span></div>`).join("")}
      <p class="faint">Storage cost at list prices for this account's region. Items matched by no rule: ${fmtInt(sim.unmatched)}.</p>
      <details class="sec"><summary>${ic("right", "chev")}The policy, as Azure gets it <button type="button" class="btn ghost sm" id="lcCopy">${ic("copy")}Copy</button></summary><pre class="pv-text lc-json">${esc(JSON.stringify(sim.policy, null, 2))}</pre></details>`;
  }
}
async function applyRules(st) {
  const bad = st.rules.find(r => !/^[A-Za-z0-9]{1,256}$/.test(r.name || ""));
  if (bad) { toast(`Rule names can only hold letters and digits: "${bad.name}" won't be accepted by Azure`, "alert"); return; }
  if (st.simFor !== JSON.stringify(st.rules)) { // the preview is for earlier rules: bring it up to date first
    clearTimeout(st.timer);
    try { st.sim = await api("/api/lifecycle/simulate", { rules: st.rules }); st.simFor = JSON.stringify(st.rules); st.simErr = ""; }
    catch (e) { st.sim = null; st.simErr = e.message; }
  }
  const sim = st.sim, deletesCurrent = st.rules.some(r => r.delete > 0), acct = S.conn.account;
  if (!sim) { toast("The rules can't be previewed, so they aren't applied: " + (st.simErr || "no preview"), "alert"); return; }
  const scope = scanScope(), wide = scope ? st.rules.filter(r => !r.prefixes.length || r.prefixes.some(p => !p.startsWith(scope))) : [];
  const hiddenUncounted = !sim.measured && st.rules.some(r => r.versions || r.snapshots);
  const confirmTyped = deletesCurrent || wide.length > 0;
  const names = st.rules.map(r => r.name || "(unnamed)");
  const existing = ((S.lc && S.lc.policy && S.lc.policy.rules) || []).map(r => r.name);
  const replaced = names.filter(n => existing.includes(n));
  const ok = await dialog({
    title: `Apply ${st.rules.length === 1 ? "this rule" : st.rules.length + " rules"} to ${acct}`, wide: true,
    body: `<p style="margin:0">Azure will then, about once a day: ${esc(st.rules.map(r => lcSummary(lcPolicyRule(r))).join(" · "))}.</p>
      <p class="muted" style="margin:0">${wide.length ? "In the scanned scope, today" : "Today"} that means ${fmtInt(sim.delete.count + sim.delVersions.count + sim.delSnapshots.count)} items deleted (${fmtBytes(sim.delete.bytes + sim.delVersions.bytes + sim.delSnapshots.bytes)}) and ${fmtInt(sim.toCool.count + sim.toCold.count + sim.toArchive.count)} moved to a cooler tier.${existing.length ? ` The account's other rules stay${replaced.length ? `; ${esc(replaced.join(", "))} ${replaced.length === 1 ? "is" : "are"} replaced` : ""}.` : ""}</p>
      ${hiddenUncounted ? `<div class="callout warn">${ic("alert")}<span>This scan didn't list previous versions and snapshots, so how many of them these rules delete isn't known: none are counted above.</span></div>` : ""}
      ${wide.length ? `<div class="callout danger">${ic("alert")}<span>${esc(wide.map(r => r.name).join(", "))} ${wide.length === 1 ? "reaches" : "reach"} beyond ${esc(scope)}, the part of the account this scan covers${wide.some(r => !r.prefixes.length) ? ": with no \"Applies to\", a rule acts on the whole account" : ""}. What it does there isn't previewed.</span></div>` : ""}
      ${deletesCurrent ? `<div class="callout danger">${ic("alert")}<span>These rules delete current blobs, not just old versions.</span></div>` : ""}
      ${confirmTyped ? field("dConfirm", `Type ${acct} to confirm`, { ph: acct }) : ""}`,
    actions: [{ label: "Cancel" }, { label: "Apply rules", kind: confirmTyped ? "danger" : "primary", value: true }],
  });
  if (!ok) return;
  if (confirmTyped && ok.form.dConfirm !== acct) { toast("The name didn't match: nothing was applied", "alert"); return; }
  try { await api("/api/lifecycle/apply", { rules: st.rules }); toast("Lifecycle rules applied: Azure starts on them within a day", "check"); loadLifecycle(true); }
  catch (e) { toast("Not applied: " + e.message, "alert"); }
}
// lcPolicyRule mirrors the server's policy for one builder rule, for wording.
function lcPolicyRule(r) {
  const age = { created: "daysAfterCreationGreaterThan", access: "daysAfterLastAccessTimeGreaterThan" }[r.by] || "daysAfterModificationGreaterThan", base = {};
  if (r.by === "access" && r.cool > 0) base.enableAutoTierToHotFromCool = true;
  for (const [k, n] of [["cool", "tierToCool"], ["cold", "tierToCold"], ["archive", "tierToArchive"], ["delete", "delete"]]) if (r[k] > 0) base[n] = { [age]: r[k] };
  const actions = {};
  if (Object.keys(base).length) actions.baseBlob = base;
  if (r.versions > 0) actions.version = { delete: { daysAfterCreationGreaterThan: r.versions } };
  if (r.snapshots > 0) actions.snapshot = { delete: { daysAfterCreationGreaterThan: r.snapshots } };
  return { name: r.name, definition: { actions, filters: r.prefixes.length ? { prefixMatch: r.prefixes } : {} } };
}

// ============================================================ files view
function renderFiles() {
  const v = $("#v-files");
  const f = S.ff;
  const scopeName = S.focus && S.focus !== S.root ? nodeName(S.focus) : "";
  v.innerHTML = `<div class="pane" style="flex:1">
    <div class="filters">
      <div class="search" style="width:240px">${ic("search")}<input class="input" id="fq" placeholder="Name or pattern: *.pdf, report*" value="${esc(f.q)}"></div>
      <input class="input" id="fext" style="width:150px" placeholder="Types: pdf, jpg" value="${esc(f.exts)}">
      <select class="input" id="ftier"><option value="">Any tier</option>${[1, 2, 3, 4, 0].map(t => `<option value="${t}">${TIERS[t]}</option>`).join("")}</select>
      <select class="input" id="fsize"><option value="">Any size</option><option value="1048576">≥ 1 MiB</option><option value="104857600">≥ 100 MiB</option><option value="1073741824">≥ 1 GiB</option><option value="10737418240">≥ 10 GiB</option></select>
      <select class="input" id="fmod"><option value="">Any date</option><option value="-30">Older than 30 days</option><option value="-90">Older than 90 days</option><option value="-365">Older than 1 year</option><option value="-730">Older than 2 years</option><option value="7">Changed in the last 7 days</option><option value="30">Changed in the last 30 days</option></select>
      ${S.meta.hiddenMeasured ? `<select class="input" id="fstate" title="Which items to list"><option value="">Current blobs</option><option value="versions">Previous versions</option><option value="snapshots">Snapshots</option><option value="deleted">Soft-deleted</option><option value="hidden">All hidden data</option><option value="all">Everything</option></select>` : ""}
      ${scopeName ? `<select class="input" id="fscope"><option value="all">Everywhere</option><option value="focus">In ${esc(scopeName)}</option></select>` : ""}
      <div class="grow"></div><span class="muted" id="fcount"></span>
    </div>
    <div class="fnotes" id="fnote"></div>
    <div id="fselbar"></div>
    <div class="thead fcols" id="fhead"><span><input type="checkbox" id="fall" title="Select all shown"></span><span class="sortable" data-s="name">Name</span><span>Folder</span><span class="sortable num" data-s="size">Size</span><span class="sortable num" data-s="mod">Modified</span><span>Tier</span><span>Type</span></div>
    <div class="scroll" id="flist"><div id="fspacer"></div><div class="rows" id="frows"></div></div>
    <div class="foot" id="ffoot"></div></div>`;
  $("#ftier").value = f.tier; $("#fsize").value = f.size; $("#fmod").value = f.mod;
  if ($("#fscope")) $("#fscope").value = f.scope;
  if ($("#fstate")) $("#fstate").value = f.state;
  const upd = () => { f.q = $("#fq").value; f.exts = $("#fext").value; f.tier = $("#ftier").value; f.size = $("#fsize").value; f.mod = $("#fmod").value; f.scope = $("#fscope") ? $("#fscope").value : "all"; f.state = $("#fstate") ? $("#fstate").value : ""; $("#gq").value = f.q; runSearch(); };
  $("#fq").oninput = debounce(upd, 250); $("#fext").oninput = debounce(upd, 350);
  for (const id of ["ftier", "fsize", "fmod", "fscope", "fstate"]) if ($("#" + id)) $("#" + id).onchange = upd;
  $$("#fhead .sortable").forEach(h => (h.onclick = () => { const s = h.dataset.s; f.sort = s === "mod" ? (f.sort === "mod" ? "-mod" : "mod") : s; runSearch(); }));
  $("#fall").onchange = e => { for (const it of ((S.fr && S.fr.items) || []).filter(it => !it.flags)) { const k = it.cont + "\0" + it.path; if (e.target.checked) S.fsel.set(k, it); else S.fsel.delete(k); } renderFileRows(); renderSelBar(); };
  const list = $("#flist");
  let q = false;
  list.addEventListener("scroll", () => { if (q) return; q = true; requestAnimationFrame(() => { q = false; renderFileRows(); }); });
  const itemOf = e => { const r = e.target.closest(".row"); return r && S.fr ? S.fr.items[+r.dataset.i] : null; };
  $("#frows").addEventListener("click", e => {
    const it = itemOf(e);
    if (!it) return;
    const k = it.cont + "\0" + it.path;
    if (e.target.matches("input[type=checkbox]")) { if (e.target.checked) S.fsel.set(k, it); else S.fsel.delete(k); renderSelBar(); return; }
    if (isDouble(k) && !it.flags && LIVE) { previewDialog(hitNode(it)); return; }
    selectHit(it);
    renderFileRows();
  });
  $("#frows").addEventListener("contextmenu", e => { const it = itemOf(e); if (!it) return; e.preventDefault(); const n = hitNode(it); S.sel = n; renderDetails(); if (!it.flags) nodeMenu(n, e); });
  runSearch();
}
function hitNode(it) {
  const n = S.root && findNode(it.cont, it.path, "file");
  if (n) return n;
  const name = it.path.split("/").pop();
  return { kind: 3, n: name, s: it.size, c: 1, t: it.tier, m: it.mod, bt: it.btype, cr: it.created, x: extOf(name), hid: it.flags || 0, ref: { kind: "file", cont: it.cont, path: it.path } };
}
// selectHit selects a search result; when the tree holds it, it's revealed there too.
function selectHit(it) {
  const n = hitNode(it);
  S.selHit = it.cont + "\0" + it.path;
  if (n.ref) { S.sel = n; renderDetails(); } else select(n, false);
}
async function runSearch() {
  if (S.tab !== "files") return;
  const f = S.ff, now = Date.now() / 1000;
  const q = { q: f.q, exts: f.exts.split(/[\s,]+/).filter(Boolean), tiers: f.tier !== "" ? [+f.tier] : [], minSize: +f.size || 0, sort: f.sort, limit: 5000, state: S.meta.hiddenMeasured ? f.state : "" };
  if (f.mod) { const d = +f.mod; if (d < 0) q.modBefore = Math.floor(now + d * 86400); else q.modAfter = Math.floor(now - d * 86400); }
  if (f.scope === "focus" && S.focus && S.focus !== S.root) { const r = ref(S.focus); q.cont = r.cont; q.path = r.path; }
  try { S.fr = LIVE ? await api("/api/search", q) : localSearch(q); }
  catch (e) { S.fr = { items: [], total: 0, totalBytes: 0, folders: [], error: e.message }; }
  if (S.tab !== "files") return;
  $("#flist").scrollTop = 0;
  renderFileRows();
  renderSelBar();
  const r = S.fr;
  $("#fcount").textContent = r.error ? r.error : `${blobs(r.total)} · ${fmtBytes(r.totalBytes)}`;
  // Say plainly when results are cut off, and how much of the scope search can see at all.
  const fn = [];
  if (r.total > r.items.length) fn.push(`Showing ${fmtInt(r.items.length)} of ${fmtInt(r.total)} matches, ${({ size: "largest first", mod: "oldest first", "-mod": "newest first", name: "by name" })[f.sort] || "sorted"}. Add a filter to reach the rest.`);
  if (r.unindexed > 0) fn.push(`Search covers ${fmtInt(r.blobs - r.unindexed)} of ${blobs(r.blobs)}. Folders keep their ${fmtInt(S.meta.topFiles)} largest blobs by name; the other ${blobs(r.unindexed)} (${fmtBytes(r.unindexedBytes)}) are only counted in folder totals.`);
  $("#fnote").innerHTML = fn.map(t => `<div class="note info">${ic("info")}<span class="tx" title="${esc(t)}">${t}</span></div>`).join("");
  $$("#fhead .sortable").forEach(h => h.classList.toggle("on", f.sort.replace("-", "") === h.dataset.s));
  $("#ffoot").innerHTML = (r.folders && r.folders.length ? `<span>Matching folders:</span>${r.folders.slice(0, 6).map((x, i) => `<a class="pill accent" style="cursor:pointer" data-fi="${i}">${ic("folder")}${esc(x.path.split("/").pop())} · ${fmtBytes(x.size)}</a>`).join("")}` : "")
;
  $$("[data-fi]").forEach(a => (a.onclick = () => { const x = r.folders[+a.dataset.fi]; const n = findNode(x.cont, x.path, "folder"); if (n) { setTab("explorer"); select(n, true); } }));
}
function localSearch(q) {
  const res = { items: [], total: 0, totalBytes: 0, folders: [], blobs: 0, unindexed: 0, unindexedBytes: 0 };
  const qs = (q.q || "").toLowerCase().trim(), raw = (q.q || "").trim();
  let rx = null; // /pattern/: a regular expression over the full path
  if (/^\/.+\/$/.test(raw)) try { rx = new RegExp(raw.slice(1, -1), "i"); } catch { rx = null; }
  const glob = !rx && /[*?]/.test(qs);
  const re = glob ? new RegExp("^" + qs.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".") + "$") : null;
  const exts = new Set(q.exts.map(e => e.toLowerCase().replace(/^\./, "")));
  let start = S.root;
  if (q.cont) start = findNode(q.cont, q.path) || S.root;
  res.blobs = start.c;
  walkRefs(start, (n, cont, path) => {
    if (n.k) for (const c of n.k) if (c.agg) { res.unindexed += c.c; res.unindexedBytes += c.s; }
    if (n.kind !== 3) { if (qs && n.kind === 2 && (rx ? rx.test(cont + "/" + path) : glob ? re.test(n.n.toLowerCase()) : (cont + "/" + path).toLowerCase().includes(qs))) res.folders.push({ cont, path, size: n.s }); return; }
    if (n.s < q.minSize || (q.tiers.length && !q.tiers.includes(n.t)) || (exts.size && !exts.has(n.x)) || (q.modBefore && n.m >= q.modBefore) || (q.modAfter && n.m < q.modAfter)) return;
    if (qs && !(rx ? rx.test(cont + "/" + path) : glob ? re.test(n.n.toLowerCase()) : (cont + "/" + path).toLowerCase().includes(qs))) return;
    res.total++; res.totalBytes += n.s;
    res.items.push({ cont, path, size: n.s, mod: n.m, created: n.cr, tier: n.t, btype: n.bt });
  });
  const by = { size: (a, b) => b.size - a.size, mod: (a, b) => a.mod - b.mod, "-mod": (a, b) => b.mod - a.mod, name: (a, b) => (a.cont + a.path).localeCompare(b.cont + b.path) }[q.sort] || ((a, b) => b.size - a.size);
  res.items.sort(by);
  res.items = res.items.slice(0, q.limit);
  res.folders.sort((a, b) => b.size - a.size);
  return res;
}
function renderFileRows() {
  const list = $("#flist"), r = S.fr;
  if (!list || !r) return;
  const items = r.items;
  $("#fspacer").style.height = items.length * RH + "px";
  const a = Math.max(0, Math.floor(list.scrollTop / RH) - 10), b = Math.min(items.length, Math.ceil((list.scrollTop + list.clientHeight) / RH) + 10);
  let html = "";
  for (let i = a; i < b; i++) {
    const it = items[i], k = it.cont + "\0" + it.path, name = it.path.split("/").pop(), dir = it.path.slice(0, Math.max(0, it.path.length - name.length - 1)), folder = dir ? it.cont + "/" + dir : it.cont;
    html += `<div class="row fcols${S.selHit === k ? " sel" : ""}" data-i="${i}"><span>${LIVE && !it.flags ? `<input type="checkbox" ${S.fsel.has(k) ? "checked" : ""}>` : ""}</span>
      <span class="nm"><i class="sw" style="background:${S.mode === "tier" ? tierBg(it.tier) : S.mode === "age" ? ageColor(ageIdx(it.mod)) : typeColor(extOf(name))}"></i><span class="tx" title="${esc(name)}">${esc(name)}</span>${it.flags ? `<span class="pill">${it.flags & 1 ? "soft-deleted" : it.flags & 4 ? "snapshot" : "version"}</span>` : ""}</span>
      <span class="tx muted" style="overflow:hidden;text-overflow:ellipsis" title="${esc(folder)}">${esc(folder)}</span>
      <span class="num">${fmtBytes(it.size)}</span><span class="num muted">${esc(fmtDate(it.mod))}</span><span><span class="pill">${TIERS[it.tier] || "—"}</span></span><span class="muted">${esc(extOf(name) || "—")}</span></div>`;
  }
  if (!items.length) html = `<div class="empty">${ic("search")}No blobs match these filters.</div>`;
  const rows = $("#frows");
  rows.style.transform = `translateY(${a * RH}px)`;
  rows.innerHTML = html;
}
function renderSelBar() {
  const bar = $("#fselbar");
  if (!bar) return;
  if (!S.fsel.size || !LIVE) { bar.innerHTML = ""; return; }
  const items = [...S.fsel.values()].map(it => ({ cont: it.cont, path: it.path, kind: "file", size: it.size, count: 1 }));
  const bytes = items.reduce((a, b) => a + b.size, 0);
  bar.innerHTML = `<div class="selbar"><b>${fmtInt(items.length)} selected</b><span class="muted">${fmtBytes(bytes)}</span><div class="grow"></div>
    <button class="btn sm" id="sbDl">${ic("download")}Download</button>${WR() ? `<button class="btn sm" id="sbTier">${ic("layers")}Change tier</button>
    <button class="btn sm danger-soft" id="sbDel">${ic("trash")}Delete</button>` : ""}<button class="btn sm ghost" id="sbClr">Clear</button></div>`;
  $("#sbDl").onclick = () => downloadDialog(items);
  if ($("#sbTier")) $("#sbTier").onclick = () => tierDialog(items).then(ok => { if (ok) { S.fsel.clear(); renderSelBar(); } });
  if ($("#sbDel")) $("#sbDel").onclick = () => deleteDialog(items).then(ok => { if (ok) { S.fsel.clear(); renderSelBar(); } });
  $("#sbClr").onclick = () => { S.fsel.clear(); renderFileRows(); renderSelBar(); };
}

// ============================================================ types view
function renderTypes() {
  const v = $("#v-types"), rows = (S.data.exts || []), total = S.root.s || 1;
  // One bar for the whole mix, in the treemap's colors, then the table.
  const top = rows.filter(([e]) => S.topExts.includes(e));
  const other = total - top.reduce((a, [, s]) => a + s, 0);
  const segs = [...top.map(([e, s]) => [e ? "." + e : "No extension", s, typeColor(e)]), ["Other types", other, C.file]].filter(x => x[1] > 0);
  v.innerHTML = `<div class="pane" style="flex:1"><div class="pane-head"><h2>File types</h2><span class="muted">${fmtInt(rows.length)} extensions · click one to list its blobs</span><div class="grow"></div>
    ${S.selExt !== null ? `<button class="btn sm" id="tyClear">Clear highlight</button>` : ""}</div>
    <div class="dist-wrap"><div class="dist" role="img" aria-label="Share of bytes by file type">${segs.map(([l, s, c]) => `<i style="flex:${s} 1 0;background:${c}" title="${esc(l)}: ${fmtBytes(s)} (${fmtPct(pct(s, total))})"></i>`).join("")}</div>
      <div class="dist-legend">${segs.map(([l, s, c]) => `<span><i class="sw" style="background:${c}"></i>${esc(l)} <b>${fmtPct(pct(s, total))}</b><span class="muted">${fmtBytes(s)}</span></span>`).join("")}</div></div>
    <div class="thead tcols"><span>Extension</span><span class="num">Size</span><span>Share</span><span class="num">Blobs</span><span class="num">Average</span><span></span></div>
    <div class="scroll">${rows.map(([e, s, c]) => `<div class="row tcols" data-e="${esc(e)}" style="cursor:pointer">
      <span class="nm"><i class="sw" style="background:${e === "*" ? C.file : typeColor(e)}"></i><span class="tx">${e === "*" ? "Many others" : e ? "." + esc(e) : "No extension"}</span></span>
      <span class="num">${fmtBytes(s)}</span>
      <span class="share"><span class="track"><i style="width:${pct(s, total)}%"></i></span><span class="num">${fmtPct(pct(s, total))}</span></span>
      <span class="num">${fmtInt(c)}</span><span class="num muted">${fmtBytes(Math.round(s / Math.max(c, 1)))}</span>
      <span class="act">${e === "*" ? "" : `<button class="btn ghost sm" data-hl="${esc(e)}">Highlight in map</button>`}</span></div>`).join("")}</div></div>`;
  $$("[data-e]", v).forEach(r => (r.onclick = e => {
    if (e.target.closest("[data-hl]")) { S.selExt = r.dataset.e; S.mode = "type"; setTab("explorer"); return; }
    S.ff = { ...S.ff, exts: r.dataset.e || "", q: "" }; setTab("files");
  }));
  if ($("#tyClear")) $("#tyClear").onclick = () => { S.selExt = null; renderTypes(); };
}

// ============================================================ insights
async function loadPrices(force) {
  if (!LIVE || !S.conn) return;
  if (S.prices && !force) return;
  try { S.prices = await api("/api/prices" + (force && force.region ? "?region=" + encodeURIComponent(force.region) : "")); }
  catch (e) { S.prices = { error: e.message }; }
  renderStrip();
  if (S.tab === "insights") renderInsights();
  if (S.tab === "explorer") renderDetails();
}
// readCost is what rd's reads would cost more from tier `to` than from Hot:
// retrieval per GB and the dearer read operations; Data Lake bills a read
// operation per 4 MiB. The server's readCost, the same way.
function readCost(pr, to, rd, hns) {
  if (!pr || !pr.read10k || !rd) return 0;
  const ops = hns ? Math.max(rd.ops, rd.bytes / 2 ** 22) : rd.ops;
  return (rd.bytes / 2 ** 30) * (pr.retrieval[to] || 0) + (ops / 1e4) * Math.max(0, (pr.read10k[to] || 0) - (pr.read10k[1] || 0));
}
// coolCalcHTML lays out coolCalc: storage, reads, once.
function coolCalcHTML(cc, to, cur) {
  if (!cc) return "";
  const row = (l, sub, v) => `<tr><td>${l}${sub ? `<small>${sub}</small>` : ""}</td><td class="num">${v}</td></tr>`;
  const amt = x => (x >= 0.01 ? money(x, cur) : "under " + money(0.01, cur));
  return `<table class="recon cc-calc"><tbody>
    ${row(`Storage, Hot → ${TIERS[to]}`, "", `−${amt(cc.storage)} / month`)}
    ${cc.byAccess ? "" : cc.rd && !cc.rd.ops ? row("Reads", "none in the last 30 days", "—") : row("Reads, at most", cc.rd ? `${fmtInt(cc.rd.ops)} reads of ${fmtBytes(cc.rd.bytes)} in 30 days, all counted as from this data` : cc.error ? esc(cc.error) : "", cc.rd ? `+${amt(cc.reads)} / month` : cc.loading ? `<span class="spinner"></span>` : "not known")}
    ${cc.once >= 0.01 ? row("Moving it, once", `≈ ${fmtInt(cc.blobs)} tier changes`, amt(cc.once)) : ""}
  </tbody></table>`;
}
// loadReads fetches the open account's last 30 days of reads from Azure Monitor,
// once; the promise settles when they're in (or can't be had).
function loadReads() {
  const id = S.conn && S.conn.info && S.conn.info.id;
  if (!LIVE || !id) return Promise.resolve();
  if (S.reads && S.reads.id === id) return S.reads.p;
  const p = api("/api/reads?id=" + encodeURIComponent(id)).then(r => { S.reads = r.error ? { id, p, error: r.error } : { id, p, ops: r.ops, bytes: r.bytes }; }, e => { S.reads = { id, p, error: e.message }; })
    .then(() => { if (S.tab === "insights") renderInsights(); });
  S.reads = { id, p, loading: true };
  return p;
}
// coolCalc prices moving `bytes` of Hot data to tier `to`: the storage it saves,
// what reads could cost there, and the net. Data aged by last read wasn't read, so
// reads aren't charged. Otherwise which data is read isn't known, and the last 30
// days of reads count as if all came from it: the worst case. net is null while
// the reads aren't known.
function coolCalc(bytes, to) {
  const pr = S.prices && S.prices.prices, rt = rates(), r = S.root;
  if (!rt || !bytes) return null;
  const storage = (bytes / 2 ** 30) * (rt[1] - rt[to]);
  const blobs = r.tb[1] > 0 ? Math.round((bytes / r.tb[1]) * r.tc[1]) : 0;
  const once = pr.write10k ? (blobs / 1e4) * (pr.write10k[to] || 0) : 0;
  if (S.meta.access) return { storage, net: storage, byAccess: true, blobs, once };
  const rd = S.reads && S.conn && S.conn.info && S.reads.id === S.conn.info.id && !S.reads.loading && !S.reads.error ? S.reads : null;
  if (!rd) return { storage, net: null, blobs, once, loading: !!(S.reads && S.reads.loading), error: S.reads && S.reads.error };
  const reads = readCost(pr, to, rd, S.meta.hns);
  return { storage, reads, net: storage - reads, rd, blobs, once };
}
function rates() {
  const pt = S.prices && S.prices.prices;
  if (!pt) return null;
  const r = pt.perGB.slice();
  const hotGB = S.root.tb[1] / 2 ** 30;
  if (pt.hotBands && pt.hotBands.length > 1 && hotGB > 0) {
    let cost = 0;
    pt.hotBands.forEach((b, i) => { const next = pt.hotBands[i + 1] ? pt.hotBands[i + 1].fromGB : Infinity; const gb = Math.max(0, Math.min(hotGB, next) - b.fromGB); cost += gb * b.price; });
    r[1] = cost / hotGB;
  }
  r[5] = r[0];
  return r;
}
function monthlyCost(tb) { const r = rates(); if (!r) return 0; return tb.reduce((a, b, i) => a + tierCost(i, b, r), 0); }
// tierCost prices one tier's bytes. Blobs without a tier are page blobs, billed
// on their own meter, up to the page-blob bytes Azure Monitor counts for the
// account; the rest (append blobs, accounts without tiers) at the Hot rate.
function tierCost(t, bytes, r) {
  if (t !== 0) return (bytes / 2 ** 30) * (r[t] || 0);
  const pt = S.prices && S.prices.prices, mon = S.monitor;
  const page = pt && pt.pageGB > 0 && mon && !mon.error && mon.types && S.root && S.root.kind === 0 ? Math.min(bytes, mon.types.PageBlob || 0) : 0;
  return (page > 0 ? (page / 2 ** 30) * pt.pageGB : 0) + ((bytes - page) / 2 ** 30) * (r[0] || 0);
}
// picksBy finds the folders where most of a measure sits: from each container
// it follows a child holding 80% or more of it, then takes the biggest children.
function picksBy(val, limit = 8) {
  const picks = [];
  const start = S.root.kind === 0 ? S.root.k.filter(k => k.k) : [S.root];
  for (let n of start) {
    if (!val(n)) continue;
    for (;;) { const kids = n.k.filter(k => k.k); const best = kids.reduce((a, k) => (!a || val(k) > val(a) ? k : a), null); if (best && val(best) >= 0.8 * val(n)) n = best; else break; }
    const kids = n.k.filter(k => k.k && val(k) > 0);
    if (!kids.length || val(n) - kids.reduce((a, k) => a + val(k), 0) >= 0.2 * val(n)) picks.push(n); // its own files are a big part
    else for (const k of kids.sort((a, b) => val(b) - val(a)).slice(0, 4)) picks.push(k);
  }
  return picks.sort((a, b) => val(b) - val(a)).slice(0, limit).map(n => [n, val(n)]);
}
function coolPicks(minBucket) {
  const old = n => n.hb.slice(minBucket).reduce((a, b) => a + b, 0);
  const picks = [];
  const start = S.root.kind === 0 ? S.root.k.filter(k => k.k) : [S.root];
  for (let n of start) {
    if (!old(n)) continue;
    for (;;) { const kids = n.k.filter(k => k.k); const best = kids.reduce((a, k) => (old(k) > old(a || { hb: Z6 }) ? k : a), null); if (best && old(best) >= 0.8 * old(n)) n = best; else break; }
    const kids = n.k.filter(k => k.k && old(k) > 0);
    if (!kids.length || old(n) - kids.reduce((a, k) => a + old(k), 0) >= 0.2 * old(n)) picks.push(n); // its own files are a big part
    else for (const k of kids.sort((a, b) => old(b) - old(a)).slice(0, 4)) picks.push(k);
  }
  return picks.sort((a, b) => old(b) - old(a)).slice(0, 8).map(n => [n, old(n)]);
}
// billedCard shows what Azure billed for this account, by group and meter.
function billedCard(tag) {
  const c = S.costs;
  if (!LIVE || !S.conn || !S.conn.info) return "";
  const head = `<h3>${ic("coins")}Billed cost${tag("actual, Azure Cost Management")}</h3>`;
  if (!c || c.loading) return `<div class="card" id="card-cost">${head}<div class="empty"><span class="spinner"></span>Reading the bill…</div></div>`;
  if (!c.lastMonth) return `<div class="card" id="card-cost">${head}<p>${esc(c.error || "No billed costs found for this account.")}</p></div>`;
  if (!c.error && !(c.lastMonth.rows || []).length && !((c.monthToDate && c.monthToDate.rows) || []).length)
    return `<div class="card" id="card-cost">${head}<p>Cost Management shows no charges for this account in ${esc(monthName(c.lastMonth.from))} or this month so far.</p></div>`;
  const lm = c.lastMonth, mtd = c.monthToDate, groups = costGroups(lm), gm = new Map(costGroups(mtd).map(g => [g.name, g.cost]));
  return `<div class="card wide" id="card-cost">${head}
    <div class="lead">${money(lm.total, lm.currency)}<span class="muted" style="font-size:14px;font-weight:500"> in ${esc(monthName(lm.from))}${mtd ? ` · ${money(mtd.total, mtd.currency)} so far this month (${esc(dayRange(mtd))})` : ""}</span></div>
    <table class="recon"><thead><tr><th></th><th class="num">${esc(monthName(lm.from))}</th><th class="num">Share</th>${mtd ? `<th class="num">This month so far</th>` : ""}</tr></thead><tbody>
    ${groups.map(g => `<tr><td><details class="meters"><summary>${esc(g.name)}</summary>${g.rows.sort((a, b) => b.cost - a.cost).map(r => `<div><span>${esc(r.meter)}</span><span class="faint">${esc(qty(r))}</span><span class="num">${money(r.cost, lm.currency)}</span></div>`).join("")}</details></td><td class="num">${money(g.cost, lm.currency)}</td><td class="num">${fmtPct(pct(g.cost, lm.total))}</td>${mtd ? `<td class="num">${money(gm.get(g.name) || 0, mtd.currency)}</td>` : ""}</tr>`).join("")}
    </tbody></table>
    ${c.stale ? `<div class="callout">${ic("info")}<span>${esc(c.error || "")} These figures are from ${esc(fmtDate(Date.parse(c.fetched) / 1000))}.</span></div>` : ""}
    <p class="faint">As Azure bills it, in the billing currency. Cost data reaches Cost Management a few hours late, so the last day or so may be missing. ${c.fetched ? `Read from Cost Management ${esc(ago(Date.parse(c.fetched) / 1000))}; Wastegate asks again after 6 hours.` : ""}</p></div>`;
}

// ---------- data health (diagnostics from the listing) ----------
async function loadDiagnostics() {
  if (!LIVE || !S.root) return;
  const key = S.meta.rev;
  if (S.diag && S.diag.key === key) return;
  S.diag = { key, loading: true };
  try { S.diag = { ...(await api("/api/diagnostics")), key }; } catch (e) { S.diag = { key, error: e.message }; }
  if (S.tab === "insights") renderInsights();
}
// How late a feed may be before it counts as stale, by its cadence.
const staleAfter = c => ({ daily: 2, weekly: 9, monthly: 40 })[c] || Infinity;
function feedIssues(x) {
  const out = [];
  if (x.missing) out.push(`${fmtInt(x.missing)} missing ${x.missing === 1 ? "day" : "days"}${x.missingEx && x.missingEx.length ? ` (${x.missingEx.slice(0, 3).join(", ")}${x.missing > 3 ? "…" : ""})` : ""}`);
  if (x.staleDays > staleAfter(x.cadence)) out.push(`nothing new for ${fmtInt(x.staleDays)} days`);
  if (x.topShare >= 0.5 && x.parts >= 3) out.push(`${esc(x.topName)} holds ${fmtPct(x.topShare * 100)}`);
  return out;
}
function diagIssues(d) {
  const svc = (S.conn && S.conn.svc) || {};
  const feeds = [...(d.partitions || []).map(p => ({ ...p, kind: "partitions" })), ...(d.series || []).filter(s => !s.backup).map(s => ({ ...s, kind: "series" }))].filter(x => feedIssues(x).length);
  const backups = (d.series || []).filter(s => s.backup && s.files >= 14);
  return { feeds, backups, noRules: svc.lifecycleRules === 0, count: feeds.length + (d.small || []).length + (d.empty || []).length + backups.length };
}
function healthCard(tag) {
  const d = S.diag;
  if (!LIVE && !d) return "";
  const head = `<h3>${ic("pulse")}Data health${tag("measured, from the listing")}</h3>`;
  if (!d || d.loading) return `<div class="card wide" id="card-data">${head}<div class="empty"><span class="spinner"></span>Checking the layout…</div></div>`;
  if (d.error) return `<div class="card wide" id="card-data">${head}<p>${esc(d.error)}</p></div>`;
  const is = diagIssues(d), link = (x, label) => `<a class="dlink" data-go="${esc(x.cont)}|${esc(x.path)}">${esc(label || full({ cont: x.cont, path: x.path }) || x.cont)}</a>`;
  const sec = (title, rows, empty) => `<div class="dsec"><h4 class="minihead">${title}</h4>${rows.length ? `<div class="drows">${rows.join("")}</div>` : `<p class="faint">${empty}</p>`}</div>`;
  const feeds = is.feeds.slice(0, 8).map(x => `<div>${ic(x.kind === "series" ? "file" : "folder")}<span class="tx">${link(x)}${x.kind === "series" ? ` <span class="faint">${esc(x.pattern)}</span>` : x.key ? ` <span class="faint">by ${esc(x.key)}</span>` : ""}</span><span class="dwhy">${feedIssues(x).join(" · ")}</span><span class="muted">${x.last ? `${x.cadence ? esc(x.cadence) + ", " : ""}last ${esc(x.last)}` : `${fmtInt(x.parts)} partitions`}</span></div>`);
  const healthy = (d.partitions || []).length + (d.series || []).filter(s => !s.backup).length - is.feeds.length;
  const small = (d.small || []).slice(0, 6).map(x => `<div>${ic("folder")}<span class="tx">${link(x)}</span><span class="dwhy">${fmtInt(x.files)} files${x.ext ? `, mostly .${esc(x.ext)},` : ""} averaging ${fmtBytes(x.bytes / x.files)}</span><span class="muted">${fmtBytes(x.bytes)}</span></div>`);
  const backups = is.backups.slice(0, 6).map(x => `<div>${ic("layers")}<span class="tx">${link(x)} <span class="faint">${esc(x.pattern)}</span></span><span class="dwhy">${fmtInt(x.files)} ${x.cadence ? x.cadence + " " : ""}copies since ${esc(x.first)}</span><span class="muted">${fmtBytes(x.bytes)}</span></div>`);
  const empty = (d.empty || []).slice(0, 6).map(x => `<div>${ic("alert")}<span class="tx">${link(x)}</span><span class="dwhy">${fmtInt(x.files)} ${x.why === "empty" ? "empty" : x.why === "invalid parquet" ? "invalid Parquet" : "empty or invalid"} ${x.files === 1 ? "file" : "files"}: ${esc(x.sample.join(", "))}${x.files > x.sample.length ? "…" : ""}</span></div>`);
  const czKey = x => x.cont + "|" + x.path, czOf = x => (S.cz || {})[czKey(x)];
  const czText = x => {
    const r = czOf(x);
    if (!r) return LIVE ? ` <button class="btn ghost sm" data-cz="${esc(czKey(x))}" title="Gzip a sample of these files to measure what compression saves (reads up to 32 MiB)">Measure</button>` : "";
    if (r.loading) return ` <span class="spinner"></span>`;
    if (r.error) return ` <span class="faint" title="${esc(r.error)}">not measured</span>`;
    return ` · gzip: ${fmtPct(r.ratio * 100)} of the size, saves ≈ <b>${fmtBytes(r.savedBytes)}</b>${rates() ? ` (${money((r.savedBytes / 2 ** 30) * avgRate(), S.prices.prices.currency)}/mo)` : ""} <span class="faint" title="${fmtBytes(r.readBytes)} read from ${fmtInt(r.files)} of ${fmtInt(r.textFiles)} files, spread across the folder">from ${fmtInt(r.files)} files</span>`;
  };
  const text = (d.uncompressed || []).slice(0, 6).map(x => `<div>${ic("file")}<span class="tx">${link(x)}</span><span class="dwhy">${fmtBytes(x.bytes)} of text, mostly .${esc(x.ext)}${x.oldBytes ? `, ${fmtPct(pct(x.oldBytes, x.bytes))} unchanged for 30+ days` : ""}${czText(x)}</span><span class="muted">${fmtInt(x.files)} files</span></div>`);
  return `<div class="card wide" id="card-data">${head}
    <p>${is.count ? `${fmtInt(is.count)} ${is.count === 1 ? "thing" : "things"} to look at` : "Nothing looks wrong"}, as of ${esc(d.day)}.${d.complete ? "" : " Only blobs kept by name were checked: scan again for every blob."}</p>
    <div class="dgrid">
      ${sec("Feeds and partitions", feeds, (d.partitions || []).length + (d.series || []).length ? `${fmtInt(healthy)} dated ${healthy === 1 ? "dataset looks" : "datasets look"} complete and current.` : "No date-partitioned folders or dated file series found.")}
      ${sec("Small files", small, "No folders full of tiny files.")}
      ${sec(`Backups piling up${is.backups.length && is.noRules ? ' <span class="pill bad">no lifecycle rule</span>' : ""}${is.backups.length && LIVE && S.conn && S.conn.info ? ` <button class="btn ghost sm" data-lc="backups" data-lcp="${esc(is.backups.slice(0, 10).map(x => `${x.cont}/${x.path ? x.path + "/" : ""}${x.pattern.split("{")[0]}`).join("|"))}" title="A rule that deletes copies older than you choose, for these files only">${ic("layers")}Expire with a rule…</button>` : ""}`, backups, "No long series of backup files.")}
      ${sec("Empty or invalid files", empty, "No empty data files.")}
      ${sec("Uncompressed text", text, d.textBytes ? `${fmtBytes(d.textBytes)} of text files in all, none of it in a large block.` : "No large blocks of uncompressed text.")}
    </div></div>`;
}




// Schema drift: Parquet footers across a folder, oldest to newest.
async function driftDialog(n) {
  const r0 = ref(n);
  dialog({ title: "Schema drift: " + (full(r0) || r0.cont), wide: true, body: `<div id="driftBody" class="ddetail"><div class="empty"><span class="spinner"></span>Reading Parquet footers…</div></div>`, actions: [{ label: "Close" }] });
  let r;
  try { r = await api(`/api/drift?cont=${encodeURIComponent(r0.cont)}&path=${encodeURIComponent(r0.path)}`); }
  catch (e) { if ($("#driftBody")) $("#driftBody").innerHTML = `<div class="empty">${ic("alert")}${esc(e.message)}</div>`; return; }
  const el = $("#driftBody");
  if (!el) return;
  const last = r.schemas[r.changes.length ? r.changes[r.changes.length - 1].to : 0];
  const what = c => [c.added.length && "added " + c.added.join(", "), c.removed.length && "removed " + c.removed.join(", "), c.changed.length && "changed " + c.changed.join(", ")].filter(Boolean).join("; ") || "the column order changed";
  el.innerHTML = `<p style="margin:0">${fmtInt(r.total)} Parquet ${r.total === 1 ? "file" : "files"}: the footers of ${fmtInt(r.sampled)} read, spread from the oldest to the newest (${fmtBytes(r.readBytes)} read, ${fmtInt(r.millis)} ms)${r.failed ? `; ${fmtInt(r.failed)} couldn't be read` : ""}.</p>
    <div class="lead">${r.schemas.length === 1 ? "One schema throughout" : `${fmtInt(r.schemas.length)} schemas, ${fmtInt(r.changes.length)} ${r.changes.length === 1 ? "change" : "changes"}`}</div>
    ${r.changes.map(c => `<div class="callout">${ic("info")}<span><b>${esc(fmtDay(c.when))}</b>, schema ${c.to + 1}: ${esc(what(c))}</span></div>`).join("")}
    ${r.alternating ? `<div class="callout danger">${ic("alert")}<span>Files with different schemas were written over the same period: more than one writer, or rewrites with different columns. Readers that merge schemas see nulls; others fail on the mismatch.</span></div>` : ""}
    ${r.delta ? `<p class="faint" style="margin:0">This folder is a Delta table: its schema is in the log. These are its files on storage, including ones the table no longer uses.</p>` : ""}
    <h4 class="minihead">Columns in the newest files <span class="faint">${fmtInt(last.columns.length)}</span></h4>
    <div class="minilist">${last.columns.map(c => `<div><span class="tx">${esc(c.name)}</span><span class="muted">${esc(c.type)}</span></div>`).join("")}</div>
    ${r.schemas.length > 1 ? `<p class="faint">${r.schemas.map((s, i) => `Schema ${i + 1}: ${fmtInt(s.files)} sampled ${s.files === 1 ? "file" : "files"}, ${esc(fmtDay(s.first))} to ${esc(fmtDay(s.last))}`).join(" · ")}</p>` : ""}`;
}

// ---------- Delta Lake tables: from the listing; each table's log on demand ----------
const DELTA_ISSUES = {
  optimize: ["Small files", "Most data files are under 32 MiB. OPTIMIZE compacts them, so reads open far fewer files."],
  checkpoint: ["No recent checkpoint", "Over 100 commits since the last checkpoint: every reader replays them all."],
  logs: ["Long log", "The log keeps more than 90 days of commits. Log cleanup runs at checkpoints, after delta.logRetentionDuration."],
  stale: ["Unchanged", "No commit in 90+ days."],
  empty: ["Empty log", "_delta_log holds no commits: a leftover or temporary folder, not a table. None of its files are in use."],
};

// The log, on demand: per table, or every table a few at a time.
const dkey = t => t.cont + "|" + t.path;
function deltaLogs() { if (!S.deltaLogs || S.deltaLogs.rev !== (S.meta && S.meta.rev)) S.deltaLogs = { rev: S.meta && S.meta.rev, m: {} }; return S.deltaLogs.m; }
let deltaPaint = 0;
function repaintDelta() {
  if (deltaPaint) return;
  deltaPaint = requestAnimationFrame(() => {
    deltaPaint = 0;
    if (S.tab === "insights") renderInsights();
    const dd = $("#deltaDetail");
    if (dd && dd.dataset.k) dd.innerHTML = deltaDetailHTML(dd.dataset.k);
  });
}
async function loadDeltaLog(t, fresh, history = 25) {
  const m = deltaLogs(), k = dkey(t);
  m[k] = { loading: true };
  repaintDelta();
  try { m[k] = await api(`/api/delta/log?cont=${encodeURIComponent(t.cont)}&path=${encodeURIComponent(t.path)}&history=${history}${fresh ? "&fresh=1" : ""}`); }
  catch (e) { m[k] = { error: e.message }; }
  repaintDelta();
}
async function loadAllDeltaLogs() {
  const ts = (S.diag && S.diag.delta) || [], m = deltaLogs();
  const todo = ts.filter(t => !m[dkey(t)] || m[dkey(t)].error);
  S.deltaRun = { done: 0, total: todo.length, stop: false };
  repaintDelta();
  let i = 0;
  const worker = async () => { while (i < todo.length && !S.deltaRun.stop) { const t = todo[i++]; await loadDeltaLog(t, false, 0); S.deltaRun.done++; repaintDelta(); } };
  await Promise.all(Array.from({ length: Math.min(6, todo.length) }, worker));
  S.deltaRun = null;
  repaintDelta();
}
// deltaTotals adds up what the logs read so far say.
function deltaTotals() {
  const m = deltaLogs(), out = { read: 0, now: 0, nowFiles: 0, later: 0, missing: 0, current: 0, rows: 0, leftover: 0, leftoverN: 0 };
  for (const k in m) { const r = m[k]; if (!r || r.loading || r.error) continue; out.read++; if (r.noCommits) { out.leftover += r.listed.bytes; out.leftoverN++; continue; } out.now += r.vacuumNow.bytes; out.nowFiles += r.vacuumNow.files; out.later += r.vacuumLater.bytes; out.missing += r.missing; out.current += r.current.bytes; out.rows += r.rows; }
  return out;
}
function deltaDetailHTML(k) {
  const r = deltaLogs()[k];
  if (!r || r.loading) return `<div class="empty"><span class="spinner"></span>Reading the log…</div>`;
  if (r.error) return `<div class="empty">${ic("alert")}${esc(r.error)}</div>`;
  const day = ms => (ms ? new Date(ms).toLocaleString() : "—");
  const unused = r.vacuumNow.bytes + r.vacuumLater.bytes;
  const fact = (l, v, s) => `<div class="fact"><small>${l}</small><b>${v}</b>${s ? `<small>${s}</small>` : ""}</div>`;
  const ret = h => (h % 24 ? fmtInt(h) + " hours" : fmtInt(h / 24) + " days");
  return `<div class="facts tfacts">
      ${fact("Version", fmtInt(r.version), r.checkpoint >= 0 ? `checkpoint ${fmtInt(r.checkpoint)}${r.checkpointKind !== "classic" ? ", " + esc(r.checkpointKind) : ""}` : "no checkpoint")}
      ${fact("Rows", r.rowsKnown ? fmtInt(r.rows) : "—", r.rowsKnown < r.current.files ? `known for ${fmtInt(r.rowsKnown)} of ${fmtInt(r.current.files)} files` : "from file statistics")}
      ${fact("In use", fmtBytes(r.current.bytes), `${fmtInt(r.current.files)} files, avg ${fmtBytes(r.current.files ? r.current.bytes / r.current.files : 0)}`)}
      ${fact("Small files", fmtInt(r.small.files), `under 32 MiB, ${fmtBytes(r.small.bytes)}`)}
      ${fact("Last OPTIMIZE", r.lastOptimize ? ago(r.lastOptimize / 1000) : "—", r.lastOptimize ? "" : `not in the last ${fmtInt(r.history.length)} commits`)}
      ${fact("Last VACUUM", r.lastVacuum ? ago(r.lastVacuum / 1000) : "—", r.lastVacuum ? "" : `not in the last ${fmtInt(r.history.length)} commits`)}
    </div>
    ${r.missing ? `<div class="callout danger">${ic("alert")}<span><b>${fmtInt(r.missing)} ${r.missing === 1 ? "file the table uses is" : "files the table uses are"} missing from storage.</b> Reading the table will fail. For example: ${esc(r.missingEx.join(", "))}</span></div>` : ""}
    <h4 class="minihead">Storage</h4>
    <table class="recon"><tbody>
      <tr><td>Files the current version uses</td><td class="num">${fmtInt(r.current.files)}</td><td class="num" title="${exact(r.current.bytes)}">${fmtBytes(r.current.bytes)}</td></tr>
      ${r.iceberg.files ? `<tr><td>Iceberg metadata, kept beside the log so Iceberg engines can read the table</td><td class="num">${fmtInt(r.iceberg.files)}</td><td class="num">${fmtBytes(r.iceberg.bytes)}</td></tr>` : ""}
      ${r.dv.files ? `<tr><td>Deletion vectors in use</td><td class="num">${fmtInt(r.dv.files)}</td><td class="num">${fmtBytes(r.dv.bytes)}</td></tr>` : ""}
      <tr><td><b>Unused, VACUUM can remove now</b></td><td class="num">${fmtInt(r.vacuumNow.files)}</td><td class="num" title="${exact(r.vacuumNow.bytes)}"><b>${fmtBytes(r.vacuumNow.bytes)}</b></td></tr>
      <tr><td>Unused, still within the retention of ${ret(r.retentionHours)}${r.vacuumNext ? ` (from ${new Date(r.vacuumNext * 1000).toLocaleDateString()})` : ""}</td><td class="num">${fmtInt(r.vacuumLater.files)}</td><td class="num">${fmtBytes(r.vacuumLater.bytes)}</td></tr>
      ${unused ? `<tr class="sub"><td>of the unused: removed by later versions</td><td class="num">${fmtInt(r.removed.files)}</td><td class="num">${fmtBytes(r.removed.bytes)}</td></tr>
      <tr class="sub"><td>of the unused: not in the log (failed writes, or removed long ago)</td><td class="num">${fmtInt(r.untracked.files)}</td><td class="num">${fmtBytes(r.untracked.bytes)}</td></tr>` : ""}
      <tr class="total"><td>Data files in the folder</td><td class="num">${fmtInt(r.listed.files)}</td><td class="num" title="${exact(r.listed.bytes)}">${fmtBytes(r.listed.bytes)}</td></tr>
    </tbody></table>
    ${r.vacuumNow.files ? `<p class="muted">VACUUM removes unused files older than the retention. After it, time travel to versions older than ${ret(r.retentionHours)} stops working.</p>` : ""}
    ${r.external ? `<p class="muted">${fmtInt(r.external)} files are outside this folder (a shallow clone or absolute paths) and aren't counted.</p>` : ""}
    <div class="pgrid">
      <div><h4 class="minihead">Columns <span class="faint">${fmtInt(r.schema.length)}</span></h4><div class="minilist">${r.schema.map(f => `<div><span class="tx">${esc(f.name)}${r.partitionColumns.includes(f.name) ? ` <span class="tag">partition</span>` : ""}</span><span class="muted">${esc(f.type)}${f.nullable ? "" : " not null"}</span></div>`).join("")}</div></div>
      <div><h4 class="minihead">Table</h4><div class="minilist">
        ${r.name ? `<div><span class="tx">Name</span><span class="muted">${esc(r.name)}</span></div>` : ""}
        <div><span class="tx">Created</span><span class="muted">${day(r.created)}</span></div>
        <div><span class="tx">Protocol</span><span class="muted">reader ${r.minReader}, writer ${r.minWriter}</span></div>
        ${r.features.length ? `<div><span class="tx">Features</span><span class="muted">${esc(r.features.join(", "))}</span></div>` : ""}
        <div><span class="tx">Log kept</span><span class="muted">${ret(r.logRetentionHours)}</span></div>
        ${Object.entries(r.config).sort().map(([k, v]) => `<div><span class="tx">${esc(k)}</span><span class="muted">${esc(v)}</span></div>`).join("")}
      </div></div>
    </div>
    <h4 class="minihead">Recent commits</h4>
    <div class="tscroll"><table class="recon dtab"><thead><tr><th class="num">Version</th><th>When</th><th>Operation</th><th class="num">Files added</th><th class="num">Removed</th><th class="num">Rows</th><th>Details</th></tr></thead><tbody>
      ${r.history.map(h => `<tr><td class="num">${fmtInt(h.version)}</td><td title="${esc(day(h.time))}">${ago(h.time / 1000)}</td><td>${esc(h.op || "—")}</td><td class="num" title="${fmtBytes(h.addedBytes)}">${fmtInt(h.added)}</td><td class="num" title="${fmtBytes(h.removedBytes)}">${fmtInt(h.removed)}</td><td class="num">${h.rows ? fmtInt(h.rows) : ""}</td><td class="faint" title="${esc(h.engine)}">${esc(h.params)}</td></tr>`).join("")}
    </tbody></table></div>
    ${r.notes.map(n => `<p class="faint">${esc(n)}</p>`).join("")}
    <p class="faint">Read ${r.checkpoint >= 0 ? "the checkpoint and " : ""}${fmtInt(r.commitsRead)} commits: ${fmtInt(r.reads)} requests, ${fmtBytes(r.readBytes)}, ${fmtInt(r.millis)} ms. The log is replayed to the last commit the scan listed.</p>`;
}
function deltaDetail(t) {
  const k = dkey(t), have = deltaLogs()[k];
  if (!have || have.error || (!have.loading && !have.historyRead)) loadDeltaLog(t); // bulk reads skip the history
  dialog({ title: "Delta table: " + (full({ cont: t.cont, path: t.path }) || t.cont), size: "full", body: `<div id="deltaDetail" data-k="${esc(k)}" class="ddetail">${deltaDetailHTML(k)}</div>`,
    actions: [{ label: "Read again", id: "dReload" }, { label: "Open folder", id: "dOpen" }, { label: "Close" }],
    onOpen: d => {
      $("#dReload", d).onclick = () => loadDeltaLog(t, true);
      $("#dOpen", d).onclick = () => { closeDialog(); const n = findNode(t.cont, t.path, t.path ? "folder" : "container"); if (n) { setTab("explorer"); select(n, true); } };
    } });
}
function deltaCard(tag) {
  const d = S.diag;
  if (!d || d.loading || d.error || !(d.delta || []).length) return "";
  const ts = d.delta, total = S.root ? S.root.s : 0;
  const sum = k => ts.reduce((a, t) => a + t[k], 0), count = k => ts.filter(t => t.issues.includes(k)).length;
  const data = sum("bytes"), logSize = sum("logBytes");
  const chips = Object.keys(DELTA_ISSUES).map(k => [k, count(k)]).filter(x => x[1]).map(([k, n]) => `<span class="pill ${k === "stale" ? "" : "bad"}" title="${esc(DELTA_ISSUES[k][1])}">${fmtInt(n)} ${esc(DELTA_ISSUES[k][0].toLowerCase())}</span>`).join(" ");
  const all = S.deltaAll, rows = all ? ts : ts.slice(0, 12), logs = deltaLogs(), tot = deltaTotals(), run = S.deltaRun;
  const logCell = t => {
    const r = logs[dkey(t)];
    if (!r) return LIVE ? `<td class="num" colspan="2"><button class="btn ghost sm" data-dlog="${esc(dkey(t))}">Read log</button></td>` : `<td class="num faint" colspan="2" title="Reading a table's log needs the app">—</td>`;
    if (r.loading) return `<td class="num" colspan="2"><span class="spinner"></span></td>`;
    if (r.error) return `<td class="num" colspan="2" title="${esc(r.error)}"><span class="tag warn">Not read</span></td>`;
    if (r.noCommits) return `<td class="num"><span class="faint">none</span></td><td class="num" title="No commits: none of these files are in use. VACUUM can't run here; the folder can be deleted.">${fmtBytes(r.listed.bytes)} <span class="tag">leftover</span></td>`;
    return `<td class="num" title="${fmtInt(r.current.files)} files the table uses${r.rowsKnown ? ", " + fmtInt(r.rows) + " rows" : ""}">${fmtBytes(r.current.bytes)}</td><td class="num" title="${fmtInt(r.vacuumNow.files)} unused files past retention; ${fmtBytes(r.vacuumLater.bytes)} more within it">${r.vacuumNow.bytes ? `<b>${fmtBytes(r.vacuumNow.bytes)}</b>` : `<span class="faint">0</span>`}${r.missing ? ` <span class="tag warn" title="Files the table uses are missing">${fmtInt(r.missing)} missing</span>` : ""}</td>`;
  };
  // Names relative to what was scanned: "Tables/demo/orders" inside a Lakehouse.
  const pre = S.conn && S.conn.container ? S.conn.container + "/" + (S.conn.prefix || "") : "";
  const rel = t => { const f = full({ cont: t.cont, path: t.path }) || t.cont; return pre && f.startsWith(pre) && f.length > pre.length ? f.slice(pre.length) : f; };
  const link = t => `<a class="dlink" data-go="${esc(t.cont)}|${esc(t.path)}" title="${esc(full({ cont: t.cont, path: t.path }))}">${esc(rel(t))}</a>`;
  return `<div class="card wide" id="card-delta"><h3>${ic("layers")}Delta tables${tag("measured, from the listing")}</h3>
    <p>${fmtInt(ts.length)} ${ts.length === 1 ? "table" : "tables"} · ${fmtBytes(data)} of data${total ? ` (${fmtPct(pct(data, total))} of ${S.root.kind === 0 ? "the account" : "this scan"})` : ""} · ${fmtBytes(logSize)} of transaction logs. ${chips}</p>
    <div class="drun">${!LIVE ? "" : run ? `<span class="spinner"></span><span>Reading logs: ${fmtInt(run.done)} of ${fmtInt(run.total)}</span><button class="btn ghost sm" id="deltaStop">Stop</button>`
      : tot.read < ts.length ? `<button class="btn sm" id="deltaReadAll">${ic("layers")}Read ${tot.read ? "the other " + fmtInt(ts.length - tot.read) : "all " + fmtInt(ts.length)} logs</button><span class="faint">Finds what VACUUM can remove and files that are missing. A few small reads per table.</span>` : ""}
      ${tot.read ? `<span>${fmtInt(tot.read)} read: <b>${fmtBytes(tot.now)}</b> VACUUM can remove now${tot.later ? `, ${fmtBytes(tot.later)} more after retention` : ""}${tot.leftoverN ? ` · ${tot.leftover ? fmtBytes(tot.leftover) + " in " : ""}${fmtInt(tot.leftoverN)} ${tot.leftoverN === 1 ? "folder" : "folders"} with an empty log` : ""}${tot.missing ? ` · <span class="pill bad">${fmtInt(tot.missing)} files missing</span>` : ""}</span>` : ""}</div>
    <div class="tscroll"><table class="recon dtab"><thead><tr><th>Table</th><th class="num" title="Everything in the table's folder but its log: data files, deletion vectors and the engine's own small files">Size</th><th class="num">Data files</th><th class="num">Small</th><th>Partitioned by</th><th class="num">Version</th><th class="num">Last commit</th><th class="num">Log</th><th class="num">In use</th><th class="num">VACUUM frees</th><th></th></tr></thead><tbody>
    ${rows.map((t, i) => `<tr><td>${link(t)}</td><td class="num" title="${exact(t.bytes)}">${fmtBytes(t.bytes)}</td>
      <td class="num" title="Average ${fmtBytes(t.dataFiles ? t.dataBytes / t.dataFiles : 0)}">${fmtInt(t.dataFiles)}</td>
      <td class="num" title="${fmtInt(t.smallFiles)} files under 32 MiB, ${fmtBytes(t.smallBytes)}">${t.dataFiles ? fmtPct(pct(t.smallFiles, t.dataFiles)) : "—"}</td>
      <td>${t.partKeys.length ? esc(t.partKeys.join(", ")) + ` <span class="faint">${fmtInt(t.parts)}</span>` : `<span class="faint">—</span>`}</td>
      <td class="num" title="${t.checkpoint >= 0 ? "Last checkpoint: version " + fmtInt(t.checkpoint) : "No checkpoint"}; ${fmtInt(t.commits)} commits kept">${t.version >= 0 ? fmtInt(t.version) : "—"}</td>
      <td class="num" title="${t.lastCommit ? new Date(t.lastCommit * 1000).toLocaleString() : ""}">${ago(t.lastCommit)}</td>
      <td class="num" title="${fmtInt(t.logFiles)} files">${fmtBytes(t.logBytes)}</td>
      ${logCell(t)}
      <td class="dtags">${LIVE ? `<button class="btn ghost sm iconbtn" data-dinfo="${esc(dkey(t))}" title="Table details">${ic("info")}</button>` : ""}${t.icebergFiles ? `<span class="tag" title="Iceberg metadata beside the log (${fmtInt(t.icebergFiles)} files, ${fmtBytes(t.icebergBytes)}): Iceberg engines can read this table. Not counted as data.">Iceberg</span>` : ""}${t.issues.map(k => `<span class="tag ${k === "stale" ? "" : "warn"}" title="${esc(DELTA_ISSUES[k][1])}">${esc(DELTA_ISSUES[k][0])}</span>`).join("")}</td></tr>`).join("")}
    </tbody></table></div>
    ${ts.length > 12 ? `<button class="btn ghost sm" id="deltaAll">${all ? "Show the largest 12" : `Show all ${fmtInt(ts.length)} tables`}</button>` : ""}
    <p class="faint">Data sizes count every file in the table's folder, including files the table no longer uses until VACUUM removes them. What VACUUM can remove is what a full VACUUM removes (Spark's default, and Fabric's): every file no version within the retention period uses, logged or not. VACUUM LITE, and delta-rs by default, remove only files the log still lists as removed, which can be much less.</p></div>`;
}

// ---------- what changed: growth (Azure Monitor) and the previous saved scan ----------
async function loadChanges() {
  if (!LIVE || !S.root) return;
  const key = S.meta.rev;
  if (!S.cmp || S.cmp.key !== key) {
    S.cmp = { key, loading: true };
    api("/api/compare").then(c => { S.cmp = { ...c, key }; }, e => { S.cmp = { key, error: e.message }; }).then(() => { if (S.tab === "insights") renderInsights(); });
  }
  const id = S.conn && S.conn.info && S.conn.info.id;
  if (id && (!S.hist || S.hist.id !== id)) {
    S.hist = { id, loading: true };
    api("/api/capacity/history?id=" + encodeURIComponent(id)).then(h => { S.hist = { ...h, id }; }, () => { S.hist = { id, error: true }; }).then(() => { if (S.tab === "insights") renderInsights(); });
  }
}
// sparkline draws daily capacity: one series, its ends labelled, every day hoverable.
function sparkline(points) {
  const W = 640, Hh = 56, pad = 4, vals = points.map(p => p.b), lo = Math.min(...vals), hi = Math.max(...vals), span = hi - lo || 1;
  const x = i => pad + (i * (W - 2 * pad)) / Math.max(1, points.length - 1), y = v => Hh - pad - ((v - lo) / span) * (Hh - 2 * pad);
  const d = points.map((p, i) => `${i ? "L" : "M"}${x(i).toFixed(1)} ${y(p.b).toFixed(1)}`).join("");
  const hit = points.map((p, i) => `<rect x="${(x(i) - (W - 2 * pad) / points.length / 2).toFixed(1)}" y="0" width="${((W - 2 * pad) / points.length).toFixed(1)}" height="${Hh}" fill="transparent"><title>${esc(fmtDay(Date.parse(p.t) / 1000))}: ${esc(fmtBytes(p.b))}</title></rect>`).join("");
  return `<svg class="spark" viewBox="0 0 ${W} ${Hh}" preserveAspectRatio="none" role="img" aria-label="Capacity over 30 days"><path d="${d}" fill="none" stroke="var(--s1)" stroke-width="2" vector-effect="non-scaling-stroke"/>
    <circle cx="${x(points.length - 1).toFixed(1)}" cy="${y(vals[vals.length - 1]).toFixed(1)}" r="3" fill="var(--s1)"/>${hit}</svg>`;
}
function changesCard(tag) {
  if (!LIVE) return "";
  const c = S.cmp, h = S.hist;
  let growth = "";
  if (h && h.points && h.points.length >= 2) {
    const p = h.points, first = p[0].b, last = p[p.length - 1].b, days = Math.max(1, (Date.parse(p[p.length - 1].t) - Date.parse(p[0].t)) / 86400000);
    growth = `<div class="growth"><div><b>${fmtBytes(first)} → ${fmtBytes(last)}</b> <span class="muted">billed capacity of ${S.root && S.root.kind !== 0 ? "the whole account" : "the account"} over ${fmtInt(Math.round(days))} days (Azure Monitor): ${fmtDelta(last - first)}, about ${fmtDelta((last - first) / days)} a day</span></div>${sparkline(p)}</div>`;
  }
  let body;
  if (!c || c.loading) body = `<div class="empty"><span class="spinner"></span>Comparing with the previous scan…</div>`;
  else if (c.error) body = `<p>${esc(c.error)}</p>`;
  else if (c.incomplete) body = `<p class="muted">${esc(c.incomplete)}</p>`;
  else if (c.none) body = `<p class="muted">${(S.st && S.st.settings && S.st.settings.keepScans === false) ? `Saving scans is off in settings, so there's nothing to compare ${esc(S.meta.scope)} with.` : `No earlier complete scan of ${esc(S.meta.scope)} saved yet. Complete scans are saved on this PC, so the next one is compared with this.`}</p>`;
  else {
    for (const k of ["growing", "shrinking", "topAdded", "topDeleted", "topModified"]) c[k] = c[k] || [];
    const since = Date.parse(c.from) / 1000, cb = (x, label) => `<div class="fact"><small>${label}</small><b>${fmtInt(x.count)}</b><small>${fmtBytes(x.bytes)}</small></div>`;
    const flist = (list, sign) => list.slice(0, 8).map((f, i) => `<div data-cf="${sign}${i}">${ic("folder")}<span class="tx">${esc(full({ cont: f.cont, path: f.path }))}</span><span class="muted">${fmtDelta(f.new - f.old)}</span></div>`).join("");
    const blist = list => list.slice(0, 10).map(b => `<div>${ic("file")}<span class="tx" title="${esc(b.cont + "/" + b.path)}">${esc(b.cont + "/" + b.path)}</span><span class="muted">${b.old ? fmtBytes(b.old) + " → " : ""}${fmtBytes(b.size)}</span></div>`).join("");
    c.tierMoves = c.tierMoves || []; c.tierMoved = c.tierMoved || { count: 0, bytes: 0 };
    const nothing = c.complete && !c.added.count && !c.deleted.count && !c.modified.count && !c.tierMoved.count && c.newHidden === c.oldHidden;
    body = `<p>${nothing ? `Nothing changed since the scan of <b>${esc(fmtDate(since))}</b> (${esc(ago(since))}): every blob is the same.` : `Since the scan of <b>${esc(fmtDate(since))}</b> (${esc(ago(since))}): ${fmtDelta(c.newBytes - c.oldBytes)} and ${signedInt(c.newBlobs - c.oldBlobs)} blobs${c.newHidden >= 0 && c.oldHidden >= 0 && (c.newHidden || c.oldHidden) ? `, hidden data ${fmtDelta(c.newHidden - c.oldHidden)}` : ""}.`}${c.complete ? "" : " Folder totals only: one of the scans has no blob index."}</p>
      ${c.complete ? `<div class="facts cfacts">${cb(c.added, "Added")}${cb(c.deleted, "Deleted")}<div class="fact"><small>Modified</small><b>${fmtInt(c.modified.count)}</b><small>${fmtDelta(c.modDelta)} net</small></div>${cb(c.tierMoved, "Changed tier")}</div>` : ""}
      ${c.complete && c.tierMoves.length ? `<p class="muted tmoves" style="margin:0">Tier changes: ${c.tierMoves.slice(0, 6).map(m => `<b>${esc(m.from)} → ${esc(m.to)}</b> ${fmtBytes(m.bytes)} (${fmtInt(m.count)} ${m.count === 1 ? "blob" : "blobs"})`).join(" · ")}. A tier change leaves a blob's modified date alone, so these aren't counted as modified.</p>` : ""}
      <div class="dgrid">
        <div class="dsec"><h4 class="minihead">Grew most</h4>${c.growing.length ? `<div class="minilist">${flist(c.growing, "g")}</div>` : `<p class="faint">Nothing grew.</p>`}</div>
        <div class="dsec"><h4 class="minihead">Shrank most</h4>${c.shrinking.length ? `<div class="minilist">${flist(c.shrinking, "s")}</div>` : `<p class="faint">Nothing shrank.</p>`}</div>
      </div>
      ${c.complete && (c.topAdded.length || c.topDeleted.length || c.topModified.length) ? `<details class="sec"><summary>${ic("right", "chev")}Largest added, deleted and modified blobs</summary>
        <div class="dgrid"><div class="dsec"><h4 class="minihead">Added</h4><div class="minilist">${blist(c.topAdded) || `<p class="faint">None.</p>`}</div></div>
        <div class="dsec"><h4 class="minihead">Deleted</h4><div class="minilist">${blist(c.topDeleted) || `<p class="faint">None.</p>`}</div></div>
        <div class="dsec"><h4 class="minihead">Modified</h4><div class="minilist">${blist(c.topModified) || `<p class="faint">None.</p>`}</div></div></div></details>` : ""}`;
  }
  return `<div class="card wide" id="card-changes"><h3>${ic("clock")}What changed${tag("measured")}</h3>${growth}${body}</div>`;
}

let hidPicks = [];
// hiddenCard reconciles the listing with Azure Monitor. Measured, it shows each
// hidden category, the total listed, Monitor's total and the difference, by
// tier too; otherwise the gap and how to measure it.
function hiddenCard(h, rt, approx, tag) {
  const r = S.root, m = S.meta, L = m.hidLabels || [], mon = h.mon;
  const at = monTime(mon) ? fmtDate(monTime(mon)) : "";
  const head = `<h3>${ic("alert")}Hidden data${tag(h.measured ? "measured" : "gap measured · cause inferred")}</h3>`;
  const lead = `<div class="lead">${fmtBytes(h.gap)}${rt ? `<span class="muted" style="font-size:14px;font-weight:500"> · ${approx(hiddenCost(h))}</span>` : ""}</div>`;
  if (!h.measured) {
    return `<div class="card" id="card-hidden">${head}${lead}<p>${hiddenText(h)}</p>
      ${LIVE ? `<div><button class="btn" data-measure="1">${ic("search")}Measure hidden data</button></div><p class="faint">Lists versions, snapshots and soft-deleted blobs too, so each part is measured, priced by its own tier and placed in its folders.</p>` : ""}</div>`;
  }
  const row = (label, bytes, count, cls = "") => `<tr class="${cls}"><td>${label}</td><td class="num">${count == null ? "" : fmtInt(count)}</td><td class="num" title="${exact(bytes)}">${fmtBytes(bytes)}</td></tr>`;
  const res = h.residual, tol = Math.max(mon.bytes * 0.005, 64 << 20);
  const shared = r.v[0] + r.v[1] + r.v[2] > 0, hns = S.conn && S.conn.hns, delDirs = hns && m.hiddenMeasured ? m.dirEntries || 0 : 0;
  const why = Math.abs(res) <= tol ? `The listing and Azure Monitor agree to within ${fmtBytes(Math.abs(res))}.`
    : res < 0 ? `The listing adds up to more than Azure Monitor counts.${shared ? " Versions and snapshots that share unchanged blocks with their blob are billed once, so they cost less than their listed size." : ""} Data written after Azure Monitor took its daily figure shows here too.`
    : `Azure Monitor counts more than any listing shows: ${[hns && (delDirs ? `the contents of ${fmtInt(delDirs)} soft-deleted Data Lake folder${delDirs === 1 ? "" : "s"}, which listings can't show` : "the contents of soft-deleted Data Lake folders, which listings can't show"), "uncommitted blocks", "soft-deleted containers and the $logs container", "data deleted after Azure Monitor took its daily figure"].filter(Boolean).join(", ")}.`;
  // Blobs without a tier (page and append blobs, accounts without tiers) are in
  // Azure Monitor's untiered bucket, as listings show them: compared row to row.
  const tierItems = t => (r.tc[t] || 0) + (r.vtc[t] || 0);
  const listedTier = t => (r.tb[t] || 0) + (r.vt[t] || 0) + ITEM_OVERHEAD * tierItems(t);
  const tiers = [1, 2, 3, 4, 0, 5].filter(t => listedTier(t) + ((mon.tiers || Z6)[t] || 0) > 0);
  const tierTable = mon.tiers && tiers.length ? `<table class="recon"><thead><tr><th>Tier</th><th class="num">Listed</th><th class="num">Azure Monitor</th><th class="num">Difference</th></tr></thead><tbody>${tiers.map(t => { const lst = listedTier(t); return `<tr><td>${TIERS[t]}${t === 0 ? `<br><small class="faint">page and append blobs</small>` : ""}</td><td class="num" title="${exact(lst)}">${fmtBytes(lst)}</td><td class="num" title="${exact(mon.tiers[t])}">${fmtBytes(mon.tiers[t])}</td><td class="num">${fmtDelta(mon.tiers[t] - lst)}</td></tr>`; }).join("")}</tbody></table>` : "";
  // What changed after Azure Monitor's data point and during the scan, exactly.
  const since = S.since && S.since.key === S.monitor.key ? S.since : null, moved = m.moved || { blobs: 0, bytes: 0 };
  const timing = `<p class="faint">Azure Monitor publishes capacity about once a day; ${mon.steady ? "this account's figure hasn't changed in 3 days" : `this figure came out around ${esc(at)}, measured some time before`}. The scan listed each folder between ${esc(fmtDate(m.now))} and ${esc(fmtDate(m.now + m.seconds))}.${since ? ` Since the figure came out, ${blobs(since.created.blobs)} (${fmtBytes(since.created.bytes)}) were created and ${blobs(since.modified.blobs)} (${fmtBytes(since.modified.bytes)}) written; deletions don't show in a listing.` : ""}${moved.blobs ? ` ${blobs(moved.blobs)} (${fmtBytes(moved.bytes)}) changed while the scan ran.` : ""}</p>`;
  hidPicks = picksBy(n => sum(n.v));
  return `<div class="card wide" id="card-hidden">${head}${lead}
    <div class="recon-grid"><div><table class="recon"><thead><tr><th></th><th class="num">Items</th><th class="num">Size</th></tr></thead><tbody>
      ${row("Current blobs", r.s, r.c)}
      ${[0, 1, 2, 3].map(i => i < 2 && m.versionsUnsupported ? `<tr><td>${esc(L[i])}</td><td class="num faint" colspan="2">${S.conn && S.conn.hns ? "not available in Data Lake accounts" : "this account doesn't list versions"}</td></tr>` : row(esc(L[i]), r.v[i], r.vc[i])).join("")}
      ${row(`Per-item overhead<br><small class="faint">about ${ITEM_OVERHEAD} bytes per blob, as measured against Azure Monitor</small>`, h.overhead, h.items)}
      ${row("<b>Listed in total</b>", h.listed, null, "total")}
      ${row(`Azure Monitor<br><small class="faint">${mon.steady ? "unchanged for 3 days" : "published around " + esc(at)}</small>`, mon.bytes, null)}
      <tr class="${Math.abs(res) <= tol ? "" : "warn"}"><td>Difference</td><td></td><td class="num" title="${fmtInt(res)} bytes">${fmtDelta(res)}</td></tr>
    </tbody></table>${tierTable}<p>${why}</p>${timing}</div>
    <div>${hidPicks.length ? `<h4 class="minihead">Where it is</h4><div class="minilist">${hidPicks.map(([n, b], i) => `<div data-hp="${i}">${ic("folder")}<span class="tx">${esc(full(ref(n)))}</span><span class="muted">${fmtBytes(b)}</span></div>`).join("")}</div>` : ""}
      ${S.conn.svc && S.conn.svc.softDelete && r.v[3] > 0 ? `<p>Soft-deleted data goes by itself after ${S.conn.svc.softDeleteDays} days.</p>` : ""}
      ${r.v[0] + r.v[1] > 0 ? `<p>Previous versions stay until something deletes them. A lifecycle rule can delete versions older than a set number of days.</p>${LIVE && S.conn && S.conn.info ? `<div><button class="btn sm" data-lc="versions">${ic("layers")}Clean up old versions…</button></div>` : ""}` : ""}</div></div>
  </div>`;
}
function renderInsights() {
  const v = $("#v-insights"), r = S.root, m = S.meta;
  loadDiagnostics();
  loadChanges();
  loadLifecycle();
  if (LIVE && !S.prices) loadPrices();
  const pr = S.prices && S.prices.prices, rt = rates();
  const cur = pr && pr.currency;
  const th = S.coolTh ?? 2, target = tierOffered(S.coolTo ?? 2) ? S.coolTo ?? 2 : 2;
  const hotOld = r.hb.slice(th).reduce((a, b) => a + b, 0);
  if (!m.access && hotOld > 0) loadReads();
  const cc = coolCalc(hotOld, target);
  const save = cc ? (cc.net ?? cc.storage) : 0;
  const picks = coolPicks(th);
  // cost card
  let cost;
  const hg = hiddenGap(), billedBytes = hg ? hg.mon.bytes : r.s;
  if (pr) cost = `<div class="lead">${money(monthlyCost(r.tb) + (hg ? hiddenCost(hg) : 0), cur)}<span class="muted" style="font-size:14px;font-weight:500"> / month</span></div>
      <p>List price for ${fmtBytes(billedBytes)} ${hg ? "as Azure Monitor counts it, hidden data included," : "stored"} in ${esc(pr.region)} (${esc([pr.redundancy, pr.product].filter(Boolean).join(", "))}). Excludes transactions and data transfer.</p>
      ${[1, 2, 3, 4, 0].filter(t => r.tb[t] > 0).map(t => `<div class="hbar"><span title="${t === 0 ? (pr.pageGB > 0 ? `Page blobs at the page blob rate (${unitPrice(pr.pageGB, cur)} per GiB / month), as many as Azure Monitor counts; other blobs without a tier at the Hot rate` : "Blobs without a tier (such as page blobs) are priced at the Hot rate") : ""}">${TIERS[t]}${t === 0 ? "*" : ""}</span><span class="track"><i style="width:${pct(r.tb[t], billedBytes)}%;background:${tierBg(t)}"></i></span><span class="v">${money(tierCost(t, r.tb[t], rt), cur)}</span></div>`).join("")}
      ${hg ? `<div class="hbar"><span title="Billed but not in listings, priced at the scanned data's average rate">Hidden</span><span class="track"><i style="width:${pct(hg.gap, billedBytes)}%;background:var(--warning)"></i></span><span class="v">${money(hiddenCost(hg), cur)}</span></div>` : ""}`;
  else if (S.prices && S.prices.needRegion || S.prices && S.prices.error) cost = `<p>${S.prices.error ? esc(S.prices.error) : "Pick the account's region to estimate costs."}</p><select class="input" id="prRegion" style="width:auto"><option value="">Region…</option>${(S.prices.regions || []).map(x => `<option>${esc(x)}</option>`).join("")}</select>`;
  else cost = LIVE ? `<div class="empty"><span class="spinner"></span>Fetching list prices…</div>` : `<p>Open this account in Wastegate to estimate costs.</p>`;
  const settings = (S.st && S.st.settings) || {};
  const curSel = LIVE ? `<select class="input" id="prCur" style="width:auto;margin-left:auto">${["USD", "EUR", "GBP", "ZAR", "AUD", "CAD", "CHF", "INR", "JPY", "SEK", "NOK", "DKK", "BRL"].map(c => `<option ${c === (settings.currency || "USD") ? "selected" : ""}>${c}</option>`).join("")}</select>` : "";
  // duplicates
  // Totals over every group; the list holds the largest 2,000.
  const dups = S.data.dups || [], dt = m.dupTotals;
  const wasted = dt ? dt.wasted : dups.reduce((a, g) => a + g.size * (g.count - 1), 0), dupGroups = dt ? dt.groups : dups.length;
  // health
  const info = (S.conn && S.conn.info) || null, svc = (S.conn && S.conn.svc) || null;
  const chk = (ok, label, detail) => `<div class="${ok === null ? "na" : ok ? "ok" : "bad"}">${ic(ok === null ? "info" : ok ? "check" : "alert")}<span><b>${esc(label)}</b>${detail ? `<br><span class="muted">${esc(detail)}</span>` : ""}</span></div>`;
  let health = "";
  if (svc && svc.source === "data") {
    health = chk(svc.softDelete, svc.softDelete ? `Blob soft delete: ${svc.softDeleteDays} days` : "Blob soft delete is off", svc.softDelete ? "Deleted blobs can be restored." : "Deleted blobs are gone at once.")
      + chk(null, "Other settings need Azure sign-in", "Sign in with Microsoft Entra ID to check versioning, lifecycle rules, public access and network rules.");
  } else if (svc || info) {
    health = (svc ? chk(svc.softDelete, svc.softDelete ? `Blob soft delete: ${svc.softDeleteDays} days` : "Blob soft delete is off", svc.softDelete ? "Deleted blobs can be restored." : "Deleted blobs are gone at once. Consider turning it on.")
      + chk(svc.containerSoftDelete, svc.containerSoftDelete ? `Container soft delete: ${svc.containerSoftDeleteDays} days` : "Container soft delete is off", "")
      + chk(svc.versioning ? null : true, svc.versioning ? "Versioning is on" : "Versioning is off", svc.versioning ? "Every overwrite keeps the old version, which is billed. Check for a lifecycle rule that removes old versions." : "")
      + chk(svc.lifecycleRules > 0 ? true : svc.lifecycleRules === 0 ? false : null, svc.lifecycleRules > 0 ? `${svc.lifecycleRules} lifecycle rule${svc.lifecycleRules === 1 ? "" : "s"}` : svc.lifecycleRules === 0 ? "No lifecycle rules" : "Lifecycle rules unknown", svc.lifecycleRules === 0 ? "Rules can move old data to cooler tiers and delete it automatically." : "")
      + chk(svc.lastAccessTracking ? true : null, svc.lastAccessTracking ? "Last access tracking is on" : "Last access tracking is off", svc.lastAccessTracking ? "" : "With it on, lifecycle rules can act on when data was last read, not only written.") : "")
      + (info ? chk(info.publicAccess === false, info.publicAccess === false ? "Anonymous access is blocked" : "Anonymous access is allowed", info.publicAccess === false ? "" : "Containers can be made public. Block it unless you host public files.")
        + chk(info.sharedKey === false ? true : null, info.sharedKey === false ? "Shared key access is off" : "Shared key access is on", info.sharedKey === false ? "Only Entra ID can sign in." : "Account keys and SAS work. Turning it off forces Entra ID sign-in.")
        + chk(info.minTls === "TLS1_2" || info.minTls === "TLS1_3", "Minimum TLS: " + (info.minTls || "unknown"), "")
        + chk(info.networkDefault === "Deny" ? true : null, info.networkDefault === "Deny" ? "Network access is restricted" : "Reachable from all networks", "") : "");
  }
  // Findings come first, ranked by what they cost per month (by size without
  // prices); account settings that need a look follow. Each card says whether
  // its number is measured or estimated.
  const tag = t => `<span class="tag">${t}</span>`;
  const h = hiddenGap(), avg = avgRate();
  const approx = x => (x > 0 && x < 0.01 ? "" : "≈ ") + money(x, cur) + " / month";
  const issues = (health.match(/class="bad"/g) || []).length;
  const ageLabel = ["", "30+ days", "90+ days", "180+ days", "a year or more"][th];
  const finds = [];
  if (h && h.measured && h.gap > 0) finds.push({ id: "hidden", icon: "alert", usd: rt ? hiddenCost(h) : 0, bytes: h.gap, title: `${fmtBytes(h.gap)} of hidden data`, sub: hiddenParts(h), val: rt ? approx(hiddenCost(h)) : "", note: "billed now" });
  else if (h && !h.measured) finds.push({ id: "hidden", icon: "alert", usd: rt ? hiddenCost(h) : 0, bytes: h.gap, title: `${fmtBytes(h.gap)} billed but not in listings`, sub: "Most likely " + hiddenCauses().slice(0, 2).join(" or ") + ". Not measured yet.", val: rt ? approx(hiddenCost(h)) : "", note: "billed now" });
  // OneLake: Wastegate only reads it, tiers aren't set here, and its files carry no MD5.
  const oneLake = !!(S.conn && S.conn.fabric);
  const unclear = cc && cc.net != null && cc.net < 0.01;
  if (hotOld > 0 && !oneLake) finds.push({ id: "cool", icon: "layers", usd: unclear ? 0 : save, bytes: hotOld, title: `${fmtBytes(hotOld)} of Hot data ${m.access ? "not used" : "unchanged"} for ${ageLabel}`,
    sub: unclear ? `Reads could cost more in ${TIERS[target]} than moving saves` : `Moving it to ${TIERS[target]} lowers its cost${cc && cc.net == null && !cc.byAccess ? ", before reads" : ""}`, val: rt && !unclear ? approx(save) : "", note: unclear ? "" : "could save" });
  if (wasted > 0) finds.push({ id: "dups", icon: "dup", usd: rt ? (wasted / 2 ** 30) * avg : 0, bytes: wasted, title: `${fmtBytes(wasted)} in duplicate copies`, sub: `${fmtInt(dupGroups)} groups of identical blobs`, val: rt ? approx((wasted / 2 ** 30) * avg) : "", note: "could save" });
  // What the account is billed for, by group: the big non-storage lines are findings too.
  const lmc = S.costs && S.costs.lastMonth;
  if (lmc && lmc.total > 0) for (const g of costGroups(lmc)) if (g.name !== "Storage" && g.cost >= 0.15 * lmc.total) finds.push({ id: "cost", icon: "coins", usd: rt && lmc.currency === cur ? g.cost : 0, bytes: 0, title: `${g.name}: ${money(g.cost, lmc.currency)} in ${monthName(lmc.from)}`, sub: `${fmtPct(pct(g.cost, lmc.total))} of this account's bill${g.rows.filter(r => r.cost >= 0.005).sort((a, b) => b.cost - a.cost).slice(0, 3).map(r => ` · ${qty(r)} ${r.meter}`).join("")}`, val: money(g.cost, lmc.currency) + " / month", note: "billed" });
  const dts = (S.diag && S.diag.delta) || [], dIss = dts.filter(t => t.issues.some(k => k !== "stale")), dTot = dts.length ? deltaTotals() : null;
  if (dTot && dTot.now > 0) finds.push({ id: "delta", icon: "trash", usd: rt ? (dTot.now / 2 ** 30) * avg : 0, bytes: dTot.now, title: `${fmtBytes(dTot.now)} of Delta files no table uses`, sub: `VACUUM can remove ${fmtInt(dTot.nowFiles)} files (${fmtInt(dTot.read)} of ${fmtInt(dts.length)} logs read)`, val: rt ? approx((dTot.now / 2 ** 30) * avg) : "", note: rt ? "could save" : "" });
  finds.sort((a, b) => (rt ? b.usd - a.usd : b.bytes - a.bytes));
  if (S.diag && !S.diag.loading && !S.diag.error) { const di = diagIssues(S.diag); if (di.count) finds.push({ id: "data", icon: "pulse", title: `${fmtInt(di.count)} data layout ${di.count === 1 ? "issue" : "issues"}`, sub: [di.feeds.length && `${di.feeds.length} late or gappy feeds`, S.diag.small.length && `${S.diag.small.length} folders of small files`, di.backups.length && `${di.backups.length} backup series`, S.diag.empty.length && `${S.diag.empty.length} folders with empty files`].filter(Boolean).join(" · "), val: "", note: "" }); }
  if (dIss.length && !(dTot && dTot.now > 0)) finds.push({ id: "delta", icon: "layers", title: `${fmtInt(dIss.length)} Delta ${dIss.length === 1 ? "table needs" : "tables need"} maintenance`, sub: Object.keys(DELTA_ISSUES).filter(k => k !== "stale").map(k => [k, dts.filter(t => t.issues.includes(k)).length]).filter(x => x[1]).map(([k, n]) => `${fmtInt(n)} ${DELTA_ISSUES[k][0].toLowerCase()}`).join(" · "), val: "", note: "" });
  if (issues) finds.push({ id: "health", icon: "shield", title: `${issues} account setting${issues === 1 ? "" : "s"} to review`, sub: "Recovery, security and lifecycle settings", val: "", note: "" });
  const findRows = finds.map((f, i) => `<button class="frow" data-card="${f.id}"><span class="rank">${i + 1}</span>${ic(f.icon)}<span class="ft"><b>${f.title}</b><small>${esc(f.sub)}</small></span><span class="fv">${f.val ? `<b>${f.val}</b><small>${f.note}</small>` : ""}</span>${ic("right")}</button>`).join("");
  const cards = {
    hidden: h ? hiddenCard(h, rt, approx, tag) : "",
    cool: `<div class="card" id="card-cool"><h3>${ic("layers")}Cool-down opportunities${tag("estimate")}</h3>
      <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center"><span class="muted">Hot data ${m.access ? "not used" : "not changed"} in</span>
        <select class="input" id="coolTh" style="width:auto"><option value="1">30+ days</option><option value="2">90+ days</option><option value="3">180+ days</option><option value="4">1+ year</option></select>
        <span class="muted">moved to</span><select class="input" id="coolTo" style="width:auto">${[2, 3, 4].filter(tierOffered).map(t => `<option value="${t}">${TIERS[t]}</option>`).join("")}</select></div>
      <div class="lead">${fmtBytes(hotOld)}${cc ? `<span class="muted" style="font-size:14px;font-weight:500"> · ${cc.byAccess ? `saves ${approx(cc.net)}` : cc.net == null ? `saves up to ${approx(cc.storage)}` : cc.net >= 0.01 ? `saves ${money(cc.net, cur)} / month at the last 30 days' reads` : "may cost more than it saves"}</span>` : ""}</div>
      ${coolCalcHTML(cc, target, cur)}
      <p>${m.access ? "By last read or change: none of it was read in that time." : `By last change. ${svc && svc.lastAccessTracking ? "Last access tracking is on: scan again to see which data is read." : "Last access tracking is off, so which data is read isn't known."}`} Data leaving ${TIERS[target]} within ${[0, 0, 30, 90, 180][target]} days is charged as if it stayed.${LIVE && S.conn && S.conn.info ? ` <button class="btn sm" data-lc="cool">${ic("layers")}Make it a rule…</button>` : ""}</p>
      ${picks.length ? `<div class="minilist">${picks.map(([n, b], i) => `<div data-cp="${i}">${ic("folder")}<span class="tx">${esc(full(ref(n)))}</span><span class="muted">${fmtBytes(b)}</span>${WR() ? `<button class="btn sm" data-cpt="${i}">Change tier</button>` : ""}</div>`).join("")}</div>` : `<p class="faint">Nothing in Hot is that old.</p>`}
    </div>`,
    dups: oneLake ? `<div class="card" id="card-dups"><h3>${ic("dup")}Duplicates${tag("not measured")}</h3><p>OneLake files carry no Content-MD5, so identical files can't be found from a listing.</p></div>`
      : `<div class="card" id="card-dups"><h3>${ic("dup")}Duplicates${tag("measured")}</h3>
      ${dups.length ? `<div class="lead">${fmtBytes(wasted)}<span class="muted" style="font-size:14px;font-weight:500"> in extra copies</span></div><p>${fmtInt(dupGroups)} groups of identical blobs (same size and Content-MD5, 1 MiB and up)${dupGroups > dups.length ? `; the largest ${fmtInt(dups.length)} are listed` : ""}. Blobs uploaded in blocks often have no MD5, so this can miss some.${m.dupsStale ? " Changed since the scan: scan again to refresh." : ""}${svc && svc.versioning ? " Versioning is on: a deleted copy becomes a previous version and stays billed until that's deleted too." : svc && svc.softDelete ? ` Soft delete keeps a deleted copy, billed, for ${svc.softDeleteDays} days before the saving starts.` : ""}</p>
        <div class="minilist">${dups.slice(0, 8).map((g, i) => `<div data-dup="${i}">${ic("dup")}<span class="tx">${esc(g.paths[0])}</span><span class="muted">${g.count}× ${fmtBytes(g.size)}</span></div>`).join("")}</div>`
      : `<p>No identical blobs of 1 MiB or more found (by Content-MD5).</p>`}</div>`,
    health: health ? `<div class="card" id="card-health"><h3>${ic("shield")}Account health${tag("Azure settings")}</h3><div class="checks">${health}</div></div>` : "",
  };
  const order = finds.map(f => f.id);
  for (const id of ["cool", "dups", "health", "hidden"]) if (!order.includes(id) && !(id === "cool" && oneLake)) order.push(id); // the reconciliation shows even with nothing hidden
  v.innerHTML = `<div class="cards">
    ${finds.length ? `<div class="card wide findings"><h3>${ic("sparkle")}Top findings<span class="muted" style="font-weight:400;font-size:12.5px">${rt ? "ranked by monthly cost" : "ranked by size"}</span></h3><div class="frows">${findRows}</div></div>` : ""}
    ${billedCard(tag)}
    ${changesCard(tag)}
    ${lifecycleCard(tag)}
    ${healthCard(tag)}
    ${deltaCard(tag)}
    ${order.map(id => cards[id]).join("")}
    <div class="card" id="card-storage"><h3>${ic("coins")}Storage cost${tag("estimate, list price")}${curSel}</h3>${cost}</div>
    <div class="card"><h3>${ic("clock")}Data age${tag("measured")}</h3><p>Bytes by last-modified date.</p>${ageBars(r.ab, r.s)}</div>
    <div class="card"><h3>${ic("info")}This scan${LIVE ? `<button class="btn ghost sm" id="forgetSaved" style="margin-left:auto">Forget saved scans</button>` : ""}</h3>${kv([["Scope", m.scope], ["Signed in with", m.auth], ["Scanned", fmtDate(m.now)], ["Duration", dur(m.seconds)], ["Requests", fmtInt(m.requests)], ["Hidden data", m.hiddenMeasured ? "Measured" + (m.versionsUnsupported ? " (no versions in Data Lake accounts)" : "") : "Not measured"], ["Azure throttling", m.throttles ? `${fmtInt(m.throttles)} busy answers: the scan slowed down and retried` : "None"], ["Changed during the scan", m.moved && m.moved.blobs ? `${blobs(m.moved.blobs)} · ${fmtBytes(m.moved.bytes)}` : "Nothing"], ["Search covers", m.indexed ? "Every blob" : "Largest " + fmtInt(m.topFiles) + " per folder"], ["Saved on this PC", m.fromDisk ? "Opened from a saved scan" : m.saved ? "Yes" : m.partial ? "No: the scan stopped early" : S.st && S.st.settings && S.st.settings.keepScans === false ? "No: saving is off in settings" : "Saving…"]])}</div>
  </div>`;
  $$(".frow", v).forEach(b => (b.onclick = () => showCard(b.dataset.card)));
  $$("[data-measure]", v).forEach(b => (b.onclick = measureHidden));
  $("#deltaAll", v) && ($("#deltaAll", v).onclick = () => { S.deltaAll = !S.deltaAll; renderInsights(); });
  $$("[data-cz]", v).forEach(b => (b.onclick = async () => {
    const k = b.dataset.cz, i = k.indexOf("|");
    S.cz = S.cz || {};
    S.cz[k] = { loading: true };
    renderInsights();
    try { S.cz[k] = await api(`/api/compress?cont=${encodeURIComponent(k.slice(0, i))}&path=${encodeURIComponent(k.slice(i + 1))}`); }
    catch (e) { S.cz[k] = { error: e.message }; }
    renderInsights();
  }));
  $("#deltaReadAll", v) && ($("#deltaReadAll", v).onclick = loadAllDeltaLogs);
  $("#deltaStop", v) && ($("#deltaStop", v).onclick = () => { if (S.deltaRun) S.deltaRun.stop = true; });
  const dtab = k => ((S.diag && S.diag.delta) || []).find(t => dkey(t) === k);
  $$("[data-dlog]", v).forEach(b => (b.onclick = () => loadDeltaLog(dtab(b.dataset.dlog), false, 0)));
  $$("[data-dinfo]", v).forEach(b => (b.onclick = () => deltaDetail(dtab(b.dataset.dinfo))));
  $$("[data-lc]", v).forEach(b => (b.onclick = e => {
    e.stopPropagation();
    const over = b.dataset.lc === "cool" ? { cool: 0, [["", "", "cool", "cold", "archive"][target]]: [0, 30, 90, 180, 365][th], by: accessRules() ? "access" : "modified" } : null;
    lifecycleBuilder(b.dataset.lc, b.dataset.lcp ? b.dataset.lcp.split("|") : [], over);
  }));
  $$("[data-hp]", v).forEach(d => (d.onclick = () => { setTab("explorer"); select(hidPicks[+d.dataset.hp][0], true); }));
  $$("[data-cf]", v).forEach(d => (d.onclick = () => { const k = d.dataset.cf, f = (k[0] === "g" ? S.cmp.growing : S.cmp.shrinking)[+k.slice(1)]; const n = findNode(f.cont, f.path, f.path ? "folder" : "container"); if (n) { setTab("explorer"); select(n, true); } else toast("That folder is gone, or summed into a parent in the tree", "info"); }));
  $("#forgetSaved") && ($("#forgetSaved").onclick = async () => { const ok = await dialog({ title: "Forget saved scans", body: `<p style="margin:0">Delete the saved scans of <b>${esc(m.scope)}</b> from this PC? Comparisons start again from the next scan. Nothing in Azure changes.</p>`, actions: [{ label: "Cancel" }, { label: "Forget them", kind: "danger", value: true }] }); if (ok) { await api("/api/saved/forget", { scope: m.scope }); S.cmp = null; toast("Saved scans forgotten", "check"); renderInsights(); } });
  $$("[data-go]", v).forEach(a => (a.onclick = () => { const g = a.dataset.go, i = g.indexOf("|"), c = g.slice(0, i), p = g.slice(i + 1); const n = findNode(c, p, p ? "folder" : "container"); if (n) { setTab("explorer"); select(n, true); } else toast("That folder isn't in the tree view (it may be summed into a parent)", "info"); }));
  $("#coolTh").value = th; $("#coolTo").value = target;
  $("#coolTh").onchange = e => { S.coolTh = +e.target.value; renderInsights(); };
  $("#coolTo").onchange = e => { S.coolTo = +e.target.value; renderInsights(); };
  if ($("#prRegion")) $("#prRegion").onchange = async e => { if (!e.target.value) return; await api("/api/settings", { ...settings, region: e.target.value }); S.prices = null; loadPrices({ region: e.target.value }); };
  if ($("#prCur")) $("#prCur").onchange = async e => { await api("/api/settings", { ...settings, currency: e.target.value }); S.st.settings = { ...settings, currency: e.target.value }; S.prices = null; loadPrices(true); };
  $$("[data-cp]", v).forEach(d => (d.onclick = e => { const [n, b] = picks[+d.dataset.cp]; if (e.target.closest("[data-cpt]")) { coolTierDialog(n, th, target, b); return; } setTab("explorer"); select(n, true); }));
  $$("[data-dup]", v).forEach(d => (d.onclick = () => dupDialog(dups[+d.dataset.dup])));
}
function dupDialog(g) {
  dialog({
    title: `${g.count} identical blobs · ${fmtBytes(g.size)} each`, wide: true,
    body: `<p class="muted" style="margin:0">Same size and Content-MD5. Keeping one copy frees ${fmtBytes(g.size * (g.count - 1))}.${g.count > g.paths.length ? ` Showing the first ${g.paths.length}.` : ""}</p>
      <div class="itemlist" style="max-height:320px">${g.paths.map((p, i) => `<div>${ic("file")}<span class="tx">${esc(p)}</span>${LIVE ? `<a class="pill accent" style="cursor:pointer" data-dp="${i}">Show</a>` : ""}</div>`).join("")}</div>`,
    actions: [{ label: "Close" }],
    onOpen: d => $$("[data-dp]", d).forEach(a => (a.onclick = () => {
      const p = g.paths[+a.dataset.dp], i = p.indexOf("/");
      const n = findNode(p.slice(0, i), p.slice(i + 1), "file");
      closeDialog();
      if (n) { setTab("explorer"); select(n, true); } else { S.sel = hitNode({ cont: p.slice(0, i), path: p.slice(i + 1), size: g.size }); renderDetails(); }
    })),
  });
}

// ============================================================ activity
function onJob(j) {
  if (!S.st) return;
  const list = S.st.jobs || (S.st.jobs = []);
  const i = list.findIndex(x => x.id === j.id);
  const prev = i >= 0 ? list[i] : null;
  if (i >= 0) list[i] = j; else list.unshift(j);
  if (prev && prev.status === "running" && j.status !== "running") {
    const ok = j.status === "done";
    toast(`${j.title}: ${ok ? "done" : j.status}${j.failed ? ` (${j.failed} failed)` : ""}`, ok ? "check" : "alert", j.kind === "download" && j.dest ? "Show folder" : "Details", j.kind === "download" && j.dest ? () => api("/api/open", { path: j.dest }) : () => setTab("activity"));
  }
  renderJobCount();
  if (S.tab === "activity") renderActivity();
}
function renderJobCount() {
  const el = $("#jobCount");
  if (!el || !S.st) return;
  const n = (S.st.jobs || []).filter(j => j.status === "running").length;
  el.textContent = n ? `${n} running` : "";
}
const JOB_ICONS = { delete: "trash", tier: "layers", refresh: "refresh", upload: "upload", edit: "pen", lifecycle: "clock", undo: "undo" };
function renderActivity() {
  const v = $("#v-activity"), jobs = (S.st && S.st.jobs) || [];
  v.innerHTML = `<div class="act-scroll"><div class="act-head"><h2>This session</h2><span class="muted">Downloads, deletes, tier changes, uploads and edits</span><div class="grow"></div>${jobs.some(j => j.status !== "running") ? `<button class="btn sm" id="jClear">Clear finished</button>` : ""}</div>
    <div class="jobs">${jobs.length ? jobs.map(j => {
      const p = j.totalBytes > 0 ? pct(j.bytes, j.totalBytes) : j.total > 0 ? pct(j.done, j.total) : 0;
      const indet = j.status === "running" && !p;
      return `<div class="job ${esc(j.status)}"><div class="job-top">${ic(JOB_ICONS[j.kind] || "download")}<b>${esc(j.title)}</b>
        <span class="pill ${j.status === "done" ? "good" : j.status === "failed" ? "bad" : ""}">${esc(j.status)}</span>
        ${j.status === "running" && j.kind !== "zip" ? `<button class="btn sm" data-cancel="${esc(j.id)}">Cancel</button>` : ""}
        ${j.dest && j.status !== "running" ? `<button class="btn sm" data-open="${esc(j.dest)}">${ic("folderOpen")}Show folder</button>` : ""}
        ${j.action && j.status !== "running" ? `<button class="btn sm" data-hist="${esc(j.action)}">Details</button>` : ""}</div>
        <div class="prog ${indet ? "indet" : ""}"><i style="width:${j.status === "done" ? 100 : p}%"></i></div>
        <div class="muted">${j.kind === "refresh" ? (j.status === "running" ? "Listing again" : "Listed again") : j.kind === "lifecycle" ? "Lifecycle policy written" : `${fmtInt(j.done)}${j.total ? " of " + fmtInt(j.total) : ""} ${j.kind === "upload" || j.kind === "edit" ? "files" : "blobs"}${j.totalBytes ? ` · ${fmtBytes(j.bytes)} of ${fmtBytes(j.totalBytes)}` : j.bytes ? " · " + fmtBytes(j.bytes) : ""}`}${j.skipped ? ` · ${fmtInt(j.skipped)} skipped` : ""}${j.failed ? ` · <span class="warn">${fmtInt(j.failed)} failed</span>` : ""} · started ${esc(ago(Date.parse(j.started) / 1000))}${j.dest ? ` · to ${esc(j.dest)}` : ""}</div>
        ${j.message ? `<div class="muted">${esc(j.message)}</div>` : ""}
        ${j.errors && j.errors.length ? `<ul>${j.errors.map(e => `<li>${esc(e)}</li>`).join("")}</ul>` : ""}</div>`;
    }).join("") : `<div class="empty">${ic("pulse")}Nothing yet in this session.</div>`}</div>
    <div class="act-head"><h2>History</h2><span class="muted">Every change Wastegate made to Azure from this PC, blob by blob</span><div class="grow"></div>
      <select class="input sm" id="hScope"><option value="acct">This account</option><option value="all">All accounts</option></select></div>
    <div id="hist"></div></div>`;
  $$("[data-cancel]", v).forEach(b => (b.onclick = () => api("/api/jobs/cancel", { id: b.dataset.cancel })));
  $$("[data-open]", v).forEach(b => (b.onclick = () => api("/api/open", { path: b.dataset.open }).catch(e => toast(e.message, "alert"))));
  $$("[data-hist]", v).forEach(b => (b.onclick = () => historyDialog(b.dataset.hist)));
  if ($("#jClear")) $("#jClear").onclick = async () => { await api("/api/jobs/clear", {}); S.st.jobs = S.st.jobs.filter(j => j.status === "running"); renderActivity(); };
  $("#hScope").value = S.actsScope || (S.conn ? "acct" : "all");
  $("#hScope").onchange = e => { S.actsScope = e.target.value; renderHistory(); };
  renderHistory();
  loadHistory();
}
async function loadHistory() {
  try { const r = await api("/api/actions"); S.acts = r.actions || []; S.actsDir = r.dir || ""; } catch (e) { S.acts = null; S.actsErr = e.message; }
  if (S.tab === "activity") renderHistory();
}
const outcome = a => a.status === "done" ? "done" : a.status === "running" ? "running" : a.status;
function renderHistory() {
  const el = $("#hist");
  if (!el) return;
  if (!S.acts) { el.innerHTML = `<p class="faint">${S.actsErr ? esc(S.actsErr) : "Loading…"}</p>`; return; }
  const acct = S.conn && S.conn.account, scope = ($("#hScope") && $("#hScope").value) || "all";
  const list = S.acts.filter(a => scope === "all" || a.account === acct);
  const shown = list.slice(0, S.actsMore ? 2000 : 100);
  el.innerHTML = list.length ? `<div class="hist">${shown.map(a => `<div class="hrow ${a.undoneBy ? "undone" : ""}" data-h="${esc(a.id)}">
      ${ic(JOB_ICONS[a.kind] || "pulse")}<div class="hmain"><b>${esc(a.title)}</b><span class="muted">${esc(a.account)} · ${esc(a.who)} · ${esc(fmtDate(Date.parse(a.started) / 1000))}${a.changes ? ` · ${fmtInt(a.changes)} ${a.kind === "lifecycle" ? "policy" : a.changes === 1 ? "change" : "changes"}` : ""}${a.undoneBy ? " · undone" : ""}</span></div>
      <span class="pill ${a.status === "done" ? "good" : a.status === "running" ? "" : "bad"}">${esc(outcome(a))}</span>
      ${a.undo && a.undo.ok && WR() ? `<button class="btn sm" data-undo="${esc(a.id)}" ${a.account !== acct ? `disabled title="Open ${esc(a.account)} to undo this"` : ""}>${ic("undo")}Undo</button>` : ""}</div>`).join("")}</div>
      ${list.length > shown.length ? `<button class="btn sm" id="hMore">Show all ${fmtInt(list.length)}</button>` : ""}
      ${S.actsDir ? `<p class="faint" style="margin:0">Kept in ${esc(S.actsDir)}</p>` : ""}`
    : `<div class="empty">${ic("pulse")}${scope === "all" ? "No changes made from this PC yet." : "No changes made to this account from this PC yet."}</div>`;
  $$("[data-h]", el).forEach(r => (r.onclick = e => { if (!e.target.closest("[data-undo]")) historyDialog(r.dataset.h); }));
  $$("[data-undo]", el).forEach(b => (b.onclick = () => undoDialog(S.acts.find(a => a.id === b.dataset.undo))));
  if ($("#hMore")) $("#hMore").onclick = () => { S.actsMore = true; renderHistory(); };
}
function protectText(p) {
  if (!p) return "";
  const parts = [p.softDelete ? `soft delete ${p.days} days` : "no soft delete"];
  if (!p.hns) parts.push(p.versioning ? "versioning on" : p.known ? "no versioning" : "versioning unknown");
  if (p.containerSoftDelete) parts.push(`container soft delete ${p.containerDays} days`);
  return (p.hns ? "Data Lake: " : "") + parts.join(", ");
}
async function historyDialog(id) {
  let r;
  try { r = await api("/api/actions/changes?id=" + encodeURIComponent(id)); } catch (e) { toast(e.message, "alert"); return; }
  const a = r.action, ch = r.changes || [], u = a.undo || {};
  const row = c => {
    const what = c.k === "container" ? c.c : c.k === "policy" ? "Lifecycle policy" : `${c.c}/${c.n}`;
    const note = c.from || c.to ? `${esc(c.from || "?")} → ${esc(c.to || "?")}` : c.replaced ? "replaced a file" : c.k === "dir" ? "folder" : c.k === "container" ? "container" : c.k === "policy" ? (c.noPolicy ? "there was none before" : "") : "";
    return `<tr><td class="mono">${esc(what)}</td><td class="num">${c.s ? fmtBytes(c.s) : ""}</td><td>${note}</td></tr>`;
  };
  const ok = await dialog({
    title: a.title, wide: true,
    body: `${kv([["Account", a.account], ["By", a.who], ["Started", fmtDate(Date.parse(a.started) / 1000)], ["Ended", a.ended ? fmtDate(Date.parse(a.ended) / 1000) : ""],
      ["Result", `${outcome(a)} · ${fmtInt(a.done)} done${a.skipped ? `, ${fmtInt(a.skipped)} skipped` : ""}${a.failed ? `, ${fmtInt(a.failed)} failed` : ""}`],
      ["Protection then", protectText(a.protect)],
      ["Undo", a.undoneBy ? "Undone" : u.ok ? u.label + (u.until ? ` (until ${fmtDate(Date.parse(u.until) / 1000)})` : "") : u.why]])}
      ${a.message ? `<p class="muted" style="margin:0">${esc(a.message)}</p>` : ""}
      ${a.baseline ? `<div class="act-result" id="actResult"><span class="spinner"></span> Comparing with Azure Monitor…</div>` : ""}
      ${a.logError ? `<div class="callout warn">${ic("alert")}<span>Not every change could be written down: ${esc(a.logError)}</span></div>` : ""}
      ${ch.length ? `<div class="hist-changes"><table class="mini"><tr><th>What</th><th class="num">Size</th><th></th></tr>${ch.map(row).join("")}</table></div>${a.changes > ch.length ? `<p class="faint" style="margin:0">The first ${fmtInt(ch.length)} of ${fmtInt(a.changes)}: the CSV has them all.</p>` : ""}` : `<p class="faint" style="margin:0">No changes were made.</p>`}`,
    actions: [{ label: "Download CSV", id: "hCsv" }, { label: "Close" }, ...(u.ok && !a.undoneBy && WR() ? [{ label: "Undo…", kind: "primary", value: true }] : [])],
    onOpen: bd => {
      $("#hCsv", bd).onclick = e => { e.preventDefault(); download("/api/actions/changes?format=csv&id=" + encodeURIComponent(a.id)); };
      if (a.baseline) api("/api/actions/result?id=" + encodeURIComponent(a.id)).then(r => { const el = $("#actResult", bd); if (el) el.innerHTML = resultHTML(r); }, e => { const el = $("#actResult", bd); if (el) el.textContent = e.message; });
    },
  });
  if (ok) undoDialog(a);
}
// resultHTML says what a change did, from the account's figures just before it
// and Azure Monitor's latest: list price and bytes by tier.
function resultHTML(r) {
  if (r.none) return "";
  if (r.error) return `<p class="faint" style="margin:0">What it did can't be read now: ${esc(r.error)}</p>`;
  const b = r.before, n = r.now, d = n.monthly - b.monthly;
  const when = t => (t ? fmtDate(Date.parse(t) / 1000) : "?");
  if (r.pending) return `<p class="muted" style="margin:0">${ic("clock")} Azure Monitor hasn't published a figure since this (it does about daily, and lifecycle rules act within a day or two). Look again tomorrow.</p>`;
  const tiers = [1, 2, 3, 4, 0].map(t => [t, n.tiers[t] - b.tiers[t]]).filter(([, x]) => Math.abs(x) >= 2 ** 20).map(([t, x]) => `${TIERS[t] || "No tier"} ${fmtDelta(x)}`).join(" · ");
  return `<div class="callout ${d < 0 ? "ok" : ""}">${ic(d < 0 ? "check" : "info")}<span><b>${d < 0 ? `${money(-d, n.currency)} / month less` : d > 0 ? `${money(d, n.currency)} / month more` : "No change in price"}</b> at list prices: ${money(b.monthly, b.currency)} → ${money(n.monthly, n.currency)}, from Azure Monitor's figures of ${esc(when(b.at))} and ${esc(when(n.at))}.${tiers ? ` ${esc(tiers)}.` : ""} This is the whole account, so anything else added or removed meanwhile counts too.</span></div>`;
}
async function undoDialog(a) {
  if (!a) return;
  if (!S.conn || S.conn.account !== a.account) { toast(`Open ${a.account} to undo this`, "info"); return; }
  const n = fmtInt(a.changes), u = a.undo || {};
  const what = {
    delete: `Restores the ${n} deleted ${a.changes === 1 ? "item" : "items"} from soft delete${a.protect && a.protect.versioning && !a.protect.hns ? " or their previous versions" : ""}${u.until ? `, possible until ${esc(fmtDate(Date.parse(u.until) / 1000))}` : ""}. Restored data is billed again. Anything of the same name created since is left alone.`,
    tier: `Moves the ${n} ${a.changes === 1 ? "blob" : "blobs"} back to the tier each had. Blobs that changed tier since are left alone. Leaving Cool, Cold or Archive before their minimum days is charged as if they had stayed.`,
    upload: `Deletes the files this upload created, if nobody changed them since. Files it replaced keep their new content.`,
    edit: `Writes back the text the file had before this edit, if nobody changed it since.`,
    lifecycle: `Puts the account's lifecycle policy back as it was before (or removes it, if there was none), if it hasn't changed since.`,
  }[a.kind] || "";
  const ok = await dialog({
    title: "Undo: " + a.title,
    body: `<p style="margin:0">${what}</p>
      ${u.why ? `<div class="callout">${ic("info")}<span>${esc(u.why)}</span></div>` : ""}
      ${u.archive ? `<div class="callout warn">${ic("alert")}<span>These blobs are in Archive now: going back means rehydrating them, which takes hours and is charged.</span></div><label class="field">Rehydration priority<select class="input" id="dPri"><option>Standard</option><option>High</option></select></label>` : ""}
      <p class="muted" style="margin:0">The undo is itself recorded in History.</p>`,
    actions: [{ label: "Cancel" }, { label: "Undo", kind: "primary", value: true }],
  });
  if (!ok) return;
  try { await api("/api/actions/undo", { id: a.id, priority: ok.form.dPri || "" }); toast("Undoing: see Activity", "info"); }
  catch (e) { toast("Not undone: " + e.message, "alert"); }
  loadHistory();
}

// ============================================================ about
// aboutDialog shows what Wastegate is, who made it and the terms it comes under.
// A saved report carries the basics; the running app adds its build, its folders
// and the licence texts.
async function aboutDialog() {
  let a = {};
  if (LIVE) { try { a = await api("/api/about"); } catch {} }
  const base = (BOOT && BOOT.about) || (S.meta && S.meta.about) || {};
  const ver = a.version || (S.st && S.st.version) || (BOOT && BOOT.version) || (S.meta && S.meta.version) || "";
  const src = a.source || base.source || "", lic = a.license || base.license || "MIT";
  const link = (u, t) => ({ html: `<a href="${esc(u)}" target="_blank" rel="noopener">${esc(t)}</a>` });
  const parts = (a.notices || "").split(/\n={78}\n/).slice(1).map(s => s.split("\n")[0]);
  const body = `<div class="about-top">${logo}<div><b>Wastegate ${esc(ver)}</b><span class="muted">Explore, manage and clean up Azure Storage, and look inside Microsoft Fabric OneLake</span></div></div>
    ${kv([
      ["Report made with", !LIVE && ver ? "Wastegate " + ver : ""],
      ["Author", a.author || base.author],
      ["Licence", `${lic}: free to use, copy, change and share, commercially too, as long as the licence notice stays with it. No warranty.`],
      ["Source", src ? link(src, src.replace(/^https:\/\//, "")) : ""],
      ["Build", a.go ? `${a.go} · ${a.os}/${a.arch}` : ""],
      ["Settings", a.settings, true],
      ["Saved scans", a.scans, true],
    ])}
    <p class="muted" style="margin:0">Wastegate runs on this PC. It connects only to the Microsoft services you use it with (Entra ID, Azure, Fabric) and any storage address you give it, and sends no usage data anywhere.</p>
    ${a.licenseText ? sec(`${lic} licence`, "file", `<pre class="about-text">${esc(a.licenseText.trim())}</pre>`, false) : ""}
    ${parts.length ? sec(`Third-party software (${parts.length})`, "box", `<p class="muted" style="margin:0">Wastegate is built with these, each under its own licence:</p>
      <ul class="about-parts">${parts.map(p => { const m = p.match(/^(.*) \(([^)]*)\)$/); return `<li><span class="mono">${esc(m ? m[1] : p)}</span><span class="muted">${esc(m ? m[2] : "")}</span></li>`; }).join("")}</ul>
      <details class="about-full"><summary>Full licence texts</summary><pre class="about-text">${esc(a.notices.trim())}</pre></details>`, false) : ""}
    ${!LIVE && src ? `<p class="faint" style="margin:0">The licence texts are in the app and at the source link.</p>` : ""}`;
  dialog({ title: "About Wastegate", body, actions: [{ label: "Close", kind: "primary" }], size: "about" });
}

// ============================================================ dialogs, menus, toasts
let closeDialog = () => {};
function dialog({ title, body, actions, onOpen, wide, size, beforeClose }) {
  return new Promise(resolve => {
    const bd = document.createElement("div");
    bd.className = "backdrop";
    bd.innerHTML = `<form class="dialog ${wide ? "wide" : ""} ${size || ""}" role="dialog" aria-modal="true" aria-label="${esc(title)}"><header><h3>${esc(title)}</h3><button type="button" class="btn ghost iconbtn" data-x title="Close">${ic("x")}</button></header>
      <div class="dbody">${body}</div><footer>${actions.map((a, i) => `<button type="${a.value ? "submit" : "button"}" class="btn ${a.kind || ""}" data-i="${i}" ${a.id ? `id="${a.id}"` : ""}>${esc(a.label)}</button>`).join("")}</footer></form>`;
    layer.appendChild(bd);
    const form = bd.querySelector("form");
    const done = v => { bd.remove(); document.removeEventListener("keydown", onKey, true); closeDialog = () => {}; resolve(v); };
    const tryClose = v => { if (!beforeClose || beforeClose()) done(v); };
    const onKey = e => { if (e.key === "Escape" && layer.lastElementChild === bd) { e.stopPropagation(); tryClose(null); } };
    document.addEventListener("keydown", onKey, true);
    closeDialog = () => tryClose(null);
    bd.addEventListener("mousedown", e => { if (e.target === bd) tryClose(null); });
    bd.querySelector("[data-x]").onclick = () => tryClose(null);
    $$("footer button", bd).forEach(b => { if (b.type === "button") b.onclick = () => tryClose(actions[+b.dataset.i].value ?? null); });
    form.onsubmit = e => {
      e.preventDefault();
      if (!e.submitter || e.submitter.type !== "submit") return; // Enter in an editor doesn't submit
      const values = {};
      for (const el of form.elements) {
        if (!el.name && !el.id) continue;
        if (el.type === "radio") { if (el.checked) values[el.name] = el.value; }
        else if (el.type === "checkbox") values[el.id || el.name] = el.checked;
        else if (el.id) values[el.id] = el.value.trim();
      }
      done({ form: values });
    };
    if (onOpen) onOpen(bd);
    const first = bd.querySelector("input:not([type=radio]):not([type=checkbox]), select, textarea");
    const danger = bd.querySelector("footer .danger");
    (first || (danger ? null : bd.querySelector("footer .primary")) || bd.querySelector("footer button")).focus();
  });
}
function menu(anchor, items) {
  closeMenu();
  const m = document.createElement("div");
  m.className = "menu";
  m.innerHTML = items.filter(Boolean).map((it, i) => it === "-" ? "<hr>" : `<button data-i="${i}" class="${it.danger ? "danger" : ""}" ${it.disabled ? "disabled" : ""}>${it.icon ? ic(it.icon) : ""}<span>${esc(it.label)}</span>${it.key ? `<span class="k">${esc(it.key)}</span>` : ""}</button>`).join("");
  layer.appendChild(m);
  const list = items.filter(Boolean);
  $$("button", m).forEach(b => (b.onclick = () => { closeMenu(); const it = list[+b.dataset.i]; if (it.action) it.action(); }));
  let x, y;
  if (anchor instanceof Element) { const r = anchor.getBoundingClientRect(); x = r.right - m.offsetWidth; y = r.bottom + 6; } else { x = anchor.x; y = anchor.y; }
  m.style.left = Math.max(8, Math.min(x, innerWidth - m.offsetWidth - 8)) + "px";
  m.style.top = Math.max(8, Math.min(y, innerHeight - m.offsetHeight - 8)) + "px";
  setTimeout(() => document.addEventListener("mousedown", outside, true), 0);
  function outside(e) { if (!m.contains(e.target)) closeMenu(); }
  closeMenu = () => { m.remove(); document.removeEventListener("mousedown", outside, true); closeMenu = () => {}; };
}
let closeMenu = () => {};
let toastBox = null;
function toast(msg, iconName = "info", actionLabel, action) {
  if (!toastBox) { toastBox = document.createElement("div"); toastBox.className = "toasts"; layer.appendChild(toastBox); }
  const t = document.createElement("div");
  t.className = "toast";
  t.setAttribute("role", "status");
  t.innerHTML = `${ic(iconName)}<span>${esc(msg)}</span>${actionLabel ? `<button>${esc(actionLabel)}</button>` : ""}`;
  if (actionLabel) t.querySelector("button").onclick = () => { t.remove(); action(); };
  toastBox.appendChild(t);
  setTimeout(() => t.remove(), 6500);
}
function copy(text) { navigator.clipboard.writeText(text).then(() => toast("Copied", "copy"), () => toast("Couldn't copy", "alert")); }

// ============================================================ keyboard
document.addEventListener("keydown", e => {
  const typing = !!(e.target && e.target.matches && e.target.matches("input, textarea, select"));
  if ((e.key === "/" && !typing) || (e.key === "f" && (e.ctrlKey || e.metaKey) && S.screen === "main")) { const q = $("#gq"); if (q) { e.preventDefault(); q.focus(); q.select(); } return; }
  if (typing || layer.querySelector(".backdrop")) return;
  if (e.key === "Escape") { closeMenu(); if (S.tab === "explorer" && S.focus && S.focus.p) setFocus(S.focus.p); return; }
  if (e.key === "Delete" && WR() && S.sel && S.sel.kind !== 0 && !S.sel.agg) { e.preventDefault(); act("delete", [S.sel]); }
  if (e.key === " " && !typing && LIVE && S.screen === "main" && S.sel && S.sel.kind === 3 && !S.sel.agg && !document.querySelector(".backdrop")) { e.preventDefault(); previewDialog(S.sel); }
});
// A theme change repaints everything that holds colours: the treemap, the strip,
// the list, the details, and the tab showing.
matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
  readColors(); inkCache.clear();
  if (S.screen !== "main") return;
  draw(); drawOverlay(); renderTree(); renderCrumbs(); renderStrip(); renderDetails();
  if (S.tab === "files") renderFiles();
  if (S.tab === "insights") renderInsights();
});

// ============================================================ boot
if (LIVE) {
  connectEvents();
  refreshState().catch(e => { app.innerHTML = `<div class="screen"><div class="screen-in"><div class="err">${esc(e.message)}</div></div></div>`; });
  setInterval(() => { if (S.screen === "main" && S.st && S.st.scan.running) refreshState(); }, 5000);
} else if (BOOT && BOOT.tree) {
  S.st = { auth: {}, scan: { running: false }, jobs: [] };
  S.screen = "main";
  setData(BOOT);
  if (BOOT.diag) S.diag = { ...BOOT.diag, key: S.meta.rev }; // data health and Delta, from the listing
} else app.innerHTML = `<div class="screen"><div class="empty">No scan data in this file.</div></div>`;
}

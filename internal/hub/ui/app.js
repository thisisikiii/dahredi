// Dahredi hub console: plain JS, talks to /api with the admin token.
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const fmtBytes = (n) => { if (n == null) return "–"; const u = ["B", "KB", "MB", "GB", "TB", "PB"]; let i = 0; while (n >= 1024 && i < 5) { n /= 1024; i++; } return n.toFixed(i && n < 100 ? 1 : 0) + " " + u[i]; };
const ago = (t) => { if (!t) return "never"; const s = (Date.now() - new Date(t)) / 1000; return s < 45 ? "just now" : s < 3600 ? Math.round(s / 60) + "m ago" : s < 86400 ? Math.round(s / 3600) + "h ago" : Math.round(s / 86400) + "d ago"; };
const icon = (id) => `<svg><use href="#i-${id}"/></svg>`;
const plural = (n, w) => `${Number(n).toLocaleString()} ${w}${n === 1 ? "" : "s"}`;

let token = localStorage.getItem("dahredi.token") || "";
let servers = [], shares = [], loadedAt = null, current = null, cwd = "", filter = "all";
let listing = [], clip = null, editing = null; // clip: {share, path, type, cut}; editing: {path, mode, saved, blob, ro}
const inDir = (dir, n) => (dir ? dir + "/" : "") + n;

/* ---------- theme ---------- */
function applyTheme(t) {
  document.documentElement.dataset.theme = t;
  $$(".theme-toggle").forEach((b) => { b.innerHTML = icon(t === "dark" ? "sun" : "moon"); b.setAttribute("aria-label", t === "dark" ? "Switch to light theme" : "Switch to dark theme"); b.title = b.getAttribute("aria-label"); });
}
$$(".theme-toggle").forEach((b) => b.onclick = () => { const t = document.documentElement.dataset.theme === "dark" ? "light" : "dark"; localStorage.setItem("dahredi.theme", t); applyTheme(t); });
applyTheme(document.documentElement.dataset.theme);

/* ---------- api ---------- */
// With an admin token the console sends it; after SSO sign-in the browser's session cookie
// rides along and the console header proves the request came from this page.
const authHeaders = () => (token ? { Authorization: "Bearer " + token } : { "X-Dahredi-Console": "1" });
async function api(method, path, body) {
  const r = await fetch(path, { method, headers: { ...authHeaders(), ...(body !== undefined && { "Content-Type": "application/json" }) }, body: body !== undefined ? JSON.stringify(body) : undefined });
  if (r.status === 401) { signOut(true); throw new Error("Your session ended. Sign in again."); }
  if (!r.ok) { let m = r.statusText; try { m = (await r.json()).error || m; } catch {} throw new Error(m); }
  return r.status === 204 ? null : r.headers.get("Content-Type")?.includes("json") ? r.json() : r.text();
}
function toast(msg, bad) {
  const t = document.createElement("div");
  t.className = "toast" + (bad ? " bad" : ""); t.setAttribute("role", bad ? "alert" : "status"); t.textContent = msg;
  $("#toasts").append(t); setTimeout(() => t.remove(), bad ? 7000 : 3500);
}
const guard = (fn) => async (...a) => { try { await fn(...a); } catch (e) { toast(e.message, true); } };
async function busy(btn, label, fn) {
  const html = btn.innerHTML; btn.disabled = true; btn.innerHTML = `<svg class="spin"><use href="#i-reload"/></svg>${label}`;
  try { return await fn(); } finally { btn.disabled = false; btn.innerHTML = html; }
}

/* ---------- confirm dialog ---------- */
// ask resolves true/false, or with choices the chosen value (false on cancel).
// With field ({label, value}) it shows a text box and resolves with its trimmed value.
function ask({ title, body, ok = "Confirm", typed, choices, field }) {
  const d = $("#confirmDlg"), input = $("[data-confirm-typed] input", d), ch = $("[data-confirm-choice]", d), sel = $("select", ch);
  ch.hidden = !choices;
  if (choices) { $("[data-confirm-choice-label]", d).textContent = choices.label; sel.innerHTML = choices.options.map((o) => `<option value="${esc(o.value)}">${esc(o.text)}</option>`).join(""); }
  $("[data-confirm-title]", d).textContent = title; $("[data-confirm-body]", d).textContent = body;
  const okBtn = $("[data-confirm-ok]", d); okBtn.textContent = ok; okBtn.classList.toggle("danger", !field); okBtn.classList.toggle("primary", !!field);
  $("[data-confirm-typed]", d).hidden = !typed && !field; input.value = field?.value ?? "";
  if (typed) $("[data-confirm-label]", d).textContent = `Type ${typed} to confirm`;
  if (field) $("[data-confirm-label]", d).textContent = field.label;
  input.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); d.close("ok"); } };
  d.returnValue = ""; d.showModal(); if (typed || field) input.focus();
  return new Promise((res) => d.addEventListener("close", () => {
    const yes = d.returnValue === "ok" && (!typed || input.value === typed);
    res(field ? (yes && input.value.trim()) || false : yes && choices ? sel.value : yes);
  }, { once: true }));
}

/* ---------- auth ---------- */
function showLogin() {
  $("#app").hidden = true; $("#login").hidden = false;
  fetch("/auth/config").then((r) => r.json()).then((c) => {
    $("#ssoBtn").hidden = !c.sso;
    if (c.sso) $("#ssoBtn span").textContent = `Sign in with ${c.provider || "SSO"}`;
    else $("#tokenBox").open = true;
  }).catch(() => { $("#tokenBox").open = true; });
}
function signOut(expired) {
  localStorage.removeItem("dahredi.token"); token = "";
  if (!expired) fetch("/auth/logout", { method: "POST" }).catch(() => {});
  showLogin();
}
$("#logout").onclick = () => signOut();
$("#loginForm").onsubmit = async (e) => {
  e.preventDefault(); const err = $("#loginErr"), btn = e.submitter;
  token = $("#token").value.trim(); err.hidden = true;
  if (!token) { $("#tokenBox").open = true; $("#token").focus(); return; }
  try { await busy(btn, "Signing in", () => api("GET", "/api/servers")); localStorage.setItem("dahredi.token", token); $("#token").value = ""; start(); }
  catch (x) { err.textContent = x.message === "unauthorized" || /session ended/.test(x.message) ? "The hub rejected that token. Check admin.token in the hub's data directory." : x.message; err.hidden = false; $("#login").hidden = false; }
};

/* ---------- navigation ---------- */
function go(tab) {
  $$("[data-tab]").forEach((b) => { b.classList.toggle("on", b.dataset.tab === tab); b.toggleAttribute("aria-current", b.dataset.tab === tab); });
  $$(".tab").forEach((s) => s.hidden = s.id !== "tab-" + tab);
  $("#main").scrollTop = 0;
  if (location.hash !== "#" + tab) history.replaceState(null, "", "#" + tab);
}
$$("[data-tab]").forEach((b) => b.onclick = () => go(b.dataset.tab));

/* ---------- data ---------- */
async function load() {
  [servers, shares] = await Promise.all([api("GET", "/api/servers"), api("GET", "/api/shares")]);
  loadedAt = Date.now(); render();
}
function render() { renderChrome(); renderOverview(); renderShares(); renderNodes(); if (current && !shares.some((s) => s.name === current)) closeDetail(true); }

function totals() {
  const online = servers.filter((s) => s.online);
  const total = online.reduce((a, s) => a + (s.health.total || 0), 0), avail = online.reduce((a, s) => a + (s.health.avail || 0), 0);
  const sites = [...new Set(servers.map((s) => s.site))];
  return { online, total, avail, used: total - avail, sites };
}

function renderChrome() {
  const t = totals(), off = servers.length - t.online.length;
  const pill = $("[data-status]");
  pill.classList.toggle("bad", off > 0 || !servers.length);
  pill.lastElementChild.textContent = !servers.length ? "No nodes yet" : off ? `${off} node${off > 1 ? "s" : ""} offline` : "All nodes online";
  $$("[data-host]").forEach((e) => e.textContent = location.host);
  const v = t.online[0]?.health.version; $("[data-version]").textContent = v || "";
  $("[data-count=shares]").textContent = shares.length; $("[data-count=nodes]").textContent = servers.length;
  const pct = t.total ? (t.used / t.total) * 100 : 0;
  $("[data-pool-pct]").textContent = pct.toFixed(1) + "%";
  $("[data-pool-bar]").style.width = pct + "%";
  $("[data-pool-bar]").parentElement.classList.toggle("hot", pct > 90);
  $("[data-pool-used]").textContent = fmtBytes(t.used) + " used";
  $("[data-pool-total]").textContent = fmtBytes(t.total);
  $("#siteList").innerHTML = t.sites.map((s) => `<option value="${esc(s)}">`).join("");
}

function renderOverview() {
  const t = totals(), rep = shares.filter((s) => s.replica), off = servers.filter((s) => !s.online);
  const healthy = rep.filter((s) => s.sync.ok && !s.sync.err), running = rep.filter((s) => s.sync.running);
  const lastSync = rep.map((s) => s.sync.at).filter(Boolean).sort().pop();
  $("[data-summary]").innerHTML = servers.length
    ? `Serving <b>${plural(shares.length, "share")}</b> from <b>${plural(t.online.length, "online node")}</b> across <b>${plural(t.sites.length, "site")}</b>. ${rep.length ? `${rep.length} of them keep async replicas on other nodes.` : "No share has a replica yet, so each one has a single copy."}`
    : `No storage nodes yet. Add one under <b>Storage nodes</b>, run its installer, then create a share.`;
  $("[data-sites]").textContent = t.sites.length;
  $("[data-refreshed]").textContent = loadedAt ? new Date(loadedAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "–";

  $("[data-kpi-online]").textContent = t.online.length; $("[data-kpi-nodes]").textContent = servers.length;
  $("[data-kpi-sites]").textContent = plural(t.sites.length, "site");
  const offEl = $("[data-kpi-offline]");
  offEl.className = off.length ? "bad" : ""; offEl.textContent = !servers.length ? "Add a node to begin" : off.length ? `Offline: ${off.map((s) => s.name).join(", ")}` : "All nodes answering";

  $("[data-kpi-free]").textContent = fmtBytes(t.avail); $("[data-kpi-total]").textContent = fmtBytes(t.total);
  $("[data-kpi-seg]").innerHTML = t.total ? t.online.map((s) => `<i style="flex:${(s.health.total - s.health.avail) / t.total}" title="${esc(s.name)}: ${fmtBytes(s.health.total - s.health.avail)} used"></i>`).join("") + `<i class="free" title="Free: ${fmtBytes(t.avail)}"></i>` : `<i class="free"></i>`;

  $("[data-kpi-shares]").textContent = shares.length;
  $("[data-kpi-bytes]").textContent = fmtBytes(shares.reduce((a, s) => a + (s.bytes || 0), 0));
  $("[data-kpi-files]").textContent = plural(shares.reduce((a, s) => a + (s.files || 0), 0), "file");
  $("[data-kpi-rep]").textContent = rep.length; $("[data-kpi-single]").textContent = shares.length - rep.length;

  $("[data-kpi-sync-ok]").textContent = healthy.length; $("[data-kpi-sync-n]").textContent = rep.length;
  const chip = $("[data-kpi-sync-chip]");
  chip.textContent = running.length ? "syncing" : rep.length && healthy.length < rep.length ? "attention" : "idle";
  chip.className = "chip mono" + (rep.length && healthy.length < rep.length && !running.length ? " bad" : "");
  $("[data-kpi-sync-last]").textContent = rep.length ? (lastSync ? `Last sync ${ago(lastSync)}` : "First sync pending") : "No replicas yet";

  // Sites map
  const bySite = t.sites.map((site) => ({ site, nodes: servers.filter((s) => s.site === site) }));
  $("[data-sites-map]").innerHTML = bySite.length ? bySite.map(({ site, nodes }) => `<div class="site">
      <div class="site-head"><span>${esc(site)}</span><span class="chip plain mono">${plural(nodes.length, "node")}</span></div>
      ${nodes.map((n) => { const pct = n.online && n.health.total ? ((n.health.total - n.health.avail) / n.health.total) * 100 : 0; return `<div class="node">
        <div class="node-top"><span class="dot ${n.online ? "" : "bad"}"></span>${esc(n.name)}<span class="mono">${esc(n.addr)}</span></div>
        ${n.online ? `<div class="meter ${pct > 90 ? "hot" : ""}"><i style="width:${pct}%"></i></div><div class="node-foot"><span>${fmtBytes(n.health.avail)} free</span><span>${plural(n.health.shares, "share")}</span></div>` : `<div class="node-err">Offline${n.error ? ": " + esc(n.error) : ""}</div>`}
      </div>`; }).join("")}</div>`).join("")
    : `<div class="empty"><b>No storage nodes yet</b>Add a node with its site and tailnet IP, then run the installer it prints.<button class="btn primary" type="button" data-goto="nodes">${icon("plus")}Add a node</button></div>`;

  // Top shares
  $("[data-top-shares]").innerHTML = shares.length ? shares.slice().sort((a, b) => (b.bytes || 0) - (a.bytes || 0)).slice(0, 6).map((s) => `<button class="mini" type="button" data-open="${esc(s.name)}">
      <span class="mini-top"><span class="dot ${shareDot(s)}"></span>${esc(s.name)}${s.replica ? `<span class="chip mono">${reps(s).length + 1} copies</span>` : `<span class="chip plain mono">1 copy</span>`}</span>
      <span class="mini-sub">${esc(s.primary)} · ${esc(s.site)}${s.replica ? ` → ${reps(s).map((r) => esc(r.name)).join(", ")}` : ""} · ${fmtBytes(s.bytes)}</span></button>`).join("")
    : `<div class="empty"><b>No shares yet</b>A share is a directory on one node that apps mount over NFS.<button class="btn primary" type="button" data-new-share>${icon("plus")}New share</button></div>`;
}

// reps lists a share's replicas with their site and last sync.
const reps = (s) => (s.replicas || []).map((r, i) => ({ name: r, site: (s.replicaSites || [])[i] || "", sync: (s.syncs || {})[r] }));
const shareDot = (s) => (s.replica && (s.sync.err || (s.sync.at && !s.sync.ok)) ? "bad" : s.sync.running ? "pulse" : "");
function syncCell(s) {
  if (!s.replica) return `<span class="dim">–</span>`;
  if (s.sync.running) return `<span class="chip"><span class="dot pulse"></span>syncing</span>`;
  const bad = s.sync.err || (s.sync.at && !s.sync.ok);
  return `<span class="chip ${bad ? "bad" : ""}">${s.sync.at ? ago(s.sync.at) : "pending"}</span>${s.sync.err ? `<div class="cell-sub" style="color:var(--danger)">${esc(s.sync.err)}</div>` : ""}`;
}
function shareActions(s) {
  const n = esc(s.name);
  return `<button class="btn sm" type="button" data-mount="${n}">Mount</button>
    ${s.replica ? `<button class="btn sm" type="button" data-sync="${n}">${icon("reload")}Sync now</button><button class="btn sm" type="button" data-promote="${n}">Promote…</button>` : ""}
    <button class="btn sm danger" type="button" data-del="${n}">Delete</button>`;
}
function visibleShares() {
  const q = $("#shareFilter").value.trim().toLowerCase();
  return shares.filter((s) => (filter === "all" || (filter === "rep") === !!s.replica) && (!q || [s.name, s.primary, s.site, ...(s.replicas || []), ...(s.replicaSites || [])].some((v) => v && v.toLowerCase().includes(q))));
}
function renderShares() {
  const list = visibleShares();
  const none = shares.length ? `No share matches this filter.` : `No shares yet. Create one with <b>New share</b>.`;
  $("#sharesBody").innerHTML = list.map((s) => `<tr class="${current === s.name ? "sel" : ""}">
      <td><div class="cell-main"><span class="dot ${shareDot(s)}"></span><button class="share-name" type="button" data-open="${esc(s.name)}">${esc(s.name)}</button></div><div class="cell-sub">/${esc(s.name)}</div></td>
      <td><div class="cell-main">${esc(s.primary)}</div><div class="cell-sub">${esc(s.site)}</div></td>
      <td>${replicaCell(s)}</td>
      <td class="num mono">${fmtBytes(s.bytes)}<div class="cell-sub">${plural(s.files || 0, "file")}</div></td>
      <td>${syncCell(s)}</td>
      <td><div class="actions">${shareActions(s)}</div></td></tr>`).join("") || `<tr><td colspan="6"><div class="empty">${none}</div></td></tr>`;
  $("#sharesCards").innerHTML = list.map((s) => `<div class="card rcard">
      <div class="row-between"><span class="cell-main"><span class="dot ${shareDot(s)}"></span><button class="share-name" type="button" data-open="${esc(s.name)}">${esc(s.name)}</button></span>${syncCell(s)}</div>
      <dl><dt>Stored on</dt><dd>${esc(s.primary)} · ${esc(s.site)}</dd><dt>Replicas</dt><dd>${replicaCell(s)}</dd><dt>Used</dt><dd>${fmtBytes(s.bytes)} · ${plural(s.files || 0, "file")}</dd></dl>
      <div class="actions">${shareActions(s)}</div></div>`).join("") || `<div class="empty">${none}</div>`;
}
function replicaCell(s) {
  const list = reps(s).map((r) => {
    const bad = r.sync && (r.sync.err || (r.sync.at && !r.sync.ok));
    return `<li class="rep-item"><div><div class="cell-main">${esc(r.name)}</div><div class="cell-sub${bad ? " bad" : ""}">${esc(r.site)} · ${r.sync?.at ? ago(r.sync.at) : "first sync pending"}${bad && r.sync.err ? ` · ${esc(r.sync.err)}` : ""}</div></div>`
      + `<button class="icon-btn rep-x" type="button" data-rmrep="${esc(r.name)}" data-share="${esc(s.name)}" title="Stop replicating to ${esc(r.name)}" aria-label="Stop replicating ${esc(s.name)} to ${esc(r.name)}">${icon("x")}</button></li>`;
  }).join("");
  return (list ? `<ul class="rep-list">${list}</ul>` : "") + replicaPicker(s, !!list);
}
function replicaPicker(s, has) {
  const others = servers.filter((x) => x.online && x.name !== s.primary && !(s.replicas || []).includes(x.name));
  if (!others.length) return has ? "" : `<span class="dim">–</span>`;
  return `<select class="mono" data-set-replica="${esc(s.name)}" aria-label="Add a replica for ${esc(s.name)}" style="height:30px;font-size:12px;max-width:200px${has ? ";margin-top:6px" : ""}"><option value="">+ Add replica…</option>${others.map((x) => `<option value="${esc(x.name)}">${esc(x.name)} · ${esc(x.site)}${x.site === s.site ? " (same site)" : ""}</option>`).join("")}</select>`;
}

function renderNodes() {
  const rows = servers.map((s) => {
    const pct = s.online && s.health.total ? ((s.health.total - s.health.avail) / s.health.total) * 100 : 0;
    return { s, pct, status: s.online ? `<span class="chip"><span class="dot"></span>online</span> <span class="cell-sub">${esc(s.health.version)}</span>` : `<span class="chip bad"><span class="dot bad"></span>offline</span>${s.error ? `<div class="cell-sub" style="color:var(--danger)">${esc(s.error)}</div>` : ""}`,
      cap: s.online ? `<div class="cap"><div class="meter ${pct > 90 ? "hot" : ""}"><i style="width:${pct}%"></i></div><span>${fmtBytes(s.health.avail)} free of ${fmtBytes(s.health.total)}</span></div>` : `<span class="dim">–</span>`,
      acts: `<button class="btn sm" type="button" data-install="${esc(s.name)}">Install command</button><button class="btn sm danger" type="button" data-rm="${esc(s.name)}">Remove</button>` };
  });
  $("#nodesBody").innerHTML = rows.map(({ s, status, cap, acts }) => `<tr>
      <td><div class="cell-main">${esc(s.name)}</div></td><td>${esc(s.site)}</td><td class="mono">${esc(s.addr)}</td>
      <td>${status}</td><td>${cap}</td><td class="num mono">${s.online ? s.health.shares : "–"}</td>
      <td><div class="actions">${acts}</div></td></tr>`).join("") || `<tr><td colspan="7"><div class="empty">No nodes yet. Add one above.</div></td></tr>`;
  $("#nodesCards").innerHTML = rows.map(({ s, status, cap, acts }) => `<div class="card rcard">
      <div class="row-between"><span class="cell-main">${esc(s.name)}</span>${status}</div>
      <dl><dt>Site</dt><dd>${esc(s.site)}</dd><dt>Address</dt><dd>${esc(s.addr)}</dd><dt>Shares</dt><dd>${s.online ? s.health.shares : "–"}</dd></dl>
      ${cap}<div class="actions">${acts}</div></div>`).join("") || `<div class="empty">No nodes yet. Add one above.</div>`;
}

/* ---------- shares: filter, create ---------- */
$("#shareFilter").oninput = renderShares;
$$("[data-filter]").forEach((b) => b.onclick = () => { filter = b.dataset.filter; $$("[data-filter]").forEach((x) => x.classList.toggle("on", x === b)); renderShares(); });

const dlg = $("#newShareDlg"), form = $("#newShare");
const repRows = $("[data-rep-rows]", form);
function fillShareSelects() {
  const online = servers.filter((s) => s.online), srv = form.server;
  const keep = srv.value;
  srv.innerHTML = online.map((s) => `<option value="${esc(s.name)}">${esc(s.name)} · ${esc(s.site)} · ${fmtBytes(s.health.avail)} free</option>`).join("") || `<option value="">No node is online</option>`;
  if (online.some((s) => s.name === keep)) srv.value = keep;
  refreshRepRows(); preview();
}
// One select per replica row; a node picked in one row is left out of the others.
function refreshRepRows() {
  const online = servers.filter((s) => s.online), p = online.find((s) => s.name === form.server.value);
  const others = online.filter((s) => s.name !== form.server.value), rows = [...repRows.children];
  const chosen = rows.map((r) => r.firstChild.value);
  for (const _ of [1, 2]) rows.forEach((r, i) => { // second pass drops picks made later in the first
    const sel = r.firstChild, taken = chosen.filter((_, j) => j !== i), opts = others.filter((s) => !taken.includes(s.name));
    const v = opts.some((s) => s.name === chosen[i]) ? chosen[i] : (opts.find((s) => s.site !== p?.site) || opts[0])?.name || "";
    sel.innerHTML = opts.map((s) => `<option value="${esc(s.name)}">${esc(s.name)} · ${esc(s.site)}${s.site === p?.site ? " (same site)" : ""}</option>`).join("") || `<option value="">No other node online</option>`;
    sel.value = chosen[i] = v;
  });
  $("[data-rep-add]", form).disabled = rows.length >= others.length;
}
function addRepRow() {
  const row = document.createElement("div"); row.className = "rep-row";
  row.innerHTML = `<select class="mono" aria-label="Replica ${repRows.children.length + 1}"></select><button class="icon-btn rep-x" type="button" aria-label="Remove this replica">${icon("x")}</button>`;
  row.firstChild.onchange = refreshRepRows;
  row.lastChild.onclick = () => { row.remove(); refreshRepRows(); };
  repRows.append(row); refreshRepRows();
}
$("[data-rep-add]", form).onclick = () => { addRepRow(); repRows.lastChild.firstChild.focus(); };
function preview() {
  const p = servers.find((s) => s.name === form.server.value), n = form.name.value || "app-data";
  $("[data-preview]", form).textContent = p ? `sudo mount -t nfs4 -o vers=4.2,port=2049,addr=${p.addr} ${p.addr}:/${n} /mnt/${n}` : "Start a node first.";
}
form.server.onchange = fillShareSelects; form.name.oninput = preview;
document.addEventListener("click", (e) => {
  if (e.target.closest("[data-new-share]")) {
    form.reset(); $(".form-err", form).hidden = true; repRows.innerHTML = ""; fillShareSelects();
    const p = servers.find((s) => s.name === form.server.value);
    if (servers.some((s) => s.online && s.name !== p?.name && s.site !== p?.site)) addRepRow(); // default: one copy in another site
    dlg.showModal(); form.name.focus();
  }
  const g = e.target.closest("[data-goto]"); if (g) go(g.dataset.goto);
  const c = e.target.closest("[data-close]"); if (c) c.closest("dialog").close();
});
form.onsubmit = async (e) => {
  if (e.submitter?.value !== "create") return;
  e.preventDefault(); const err = $(".form-err", form); err.hidden = true;
  try {
    await busy(e.submitter, "Creating", () => api("POST", "/api/shares", { name: form.name.value, server: form.server.value, replicas: [...repRows.children].map((r) => r.firstChild.value).filter(Boolean) }));
    toast(`Share ${form.name.value} created on ${form.server.value}`); dlg.close(); await load(); go("shares");
  } catch (x) { err.textContent = x.message; err.hidden = false; }
};
$$("dialog").forEach((d) => d.addEventListener("click", (e) => { if (e.target === d) d.close(); }));

/* ---------- mount helper ---------- */
const snipTitles = { command: "Mount on a Linux host (over the tailnet)", fstab: "Add to /etc/fstab", docker: "Create a Docker volume", compose: "docker compose / stack volume" };
let mountShare = null;
function showSnip(k) {
  $$("[data-snip]").forEach((b) => { b.classList.toggle("on", b.dataset.snip === k); b.setAttribute("aria-selected", b.dataset.snip === k); });
  $("[data-snip-title]").textContent = snipTitles[k]; $("#snipCode").textContent = mountShare.mount[k];
}
$$("[data-snip]").forEach((b) => b.onclick = () => showSnip(b.dataset.snip));

/* ---------- nodes ---------- */
$("#newServer").onsubmit = guard(async (e) => {
  e.preventDefault(); const f = new FormData(e.target);
  const r = await busy(e.submitter, "Adding", () => api("POST", "/api/servers", { name: f.get("name"), site: f.get("site"), addr: f.get("addr") }));
  showInstall(r.server.name, r.install); e.target.reset(); toast(`Node ${r.server.name} added. Run the installer on it.`); await load();
});
function showInstall(name, cmd) {
  const o = $("#installOut"); o.hidden = false;
  o.innerHTML = `<div class="code-head"><span>Run on <code>${esc(name)}</code> as root. The token in it is shown once here; keep it out of chats and tickets.</span><button class="btn sm primary" type="button" data-copy="#installCmd">${icon("copy")}Copy</button></div><pre id="installCmd"></pre>`;
  $("#installCmd").textContent = cmd; o.scrollIntoView({ behavior: "smooth", block: "nearest" });
}

/* ---------- delegated actions ---------- */
document.body.addEventListener("click", guard(async (e) => {
  const el = e.target.closest("[data-copy],[data-mount],[data-sync],[data-promote],[data-rmrep],[data-del],[data-install],[data-rm],[data-open],[data-dir],[data-view],[data-rmfile],[data-fnew],[data-fpaste],[data-fclear],[data-fcopy],[data-fcut],[data-fren],[data-fdelsel],[data-ed]");
  if (!el) return; const d = el.dataset;
  if (d.copy) { await navigator.clipboard.writeText($(d.copy).textContent); toast("Copied"); }
  else if (d.mount) { mountShare = shares.find((s) => s.name === d.mount); $("[data-mount-title]").textContent = "/" + mountShare.name; $("[data-mount-sub]").textContent = `Served by ${mountShare.primary} (${mountShare.site}) at ${servers.find((s) => s.name === mountShare.primary)?.addr || "?"}:2049`; showSnip("command"); $("#mountDlg").showModal(); }
  else if (d.sync) { const r = await busy(el, "Syncing", () => api("POST", `/api/shares/${d.sync}/sync`)); toast(`Synced ${d.sync}${r?.result ? `: ${r.result.copied} copied, ${r.result.deleted ?? 0} deleted` : ""}`); await load(); }
  else if (d.promote) {
    const s = shares.find((x) => x.name === d.promote), rs = reps(s), one = rs.length === 1;
    const to = await ask({ title: one ? `Promote ${s.replica} for ${s.name}?` : `Promote a replica of ${s.name}?`,
      body: `${one ? `${s.replica} (${s.replicaSite})` : "The replica you pick"} becomes the primary and ${s.primary} becomes a replica. If ${s.primary} still answers, the hub runs a final sync first. Apps must remount from the new primary.`,
      ok: "Promote replica", choices: one ? undefined : { label: "New primary", options: rs.map((r) => ({ value: r.name, text: `${r.name} · ${r.site}${r.sync?.at ? ` · synced ${ago(r.sync.at)}` : ""}` })) } });
    if (to) {
      const name = one ? s.replica : to;
      await busy(el, "Promoting", () => api("POST", `/api/shares/${d.promote}/promote?replica=${encodeURIComponent(name)}`)); toast(`${name} is now the primary for ${s.name}`); await load();
    }
  }
  else if (d.rmrep) {
    const s = shares.find((x) => x.name === d.share);
    if (await ask({ title: `Stop replicating ${s.name} to ${d.rmrep}?`, body: `The copy on ${d.rmrep} stays on disk, but the hub stops updating it and it can no longer be promoted.${s.replicas.length === 1 ? ` ${s.name} is left with a single copy on ${s.primary}.` : ""}`, ok: "Stop replicating" })) {
      await busy(el, "Removing", () => api("PATCH", `/api/shares/${s.name}`, { replicas: s.replicas.filter((r) => r !== d.rmrep) })); toast(`${d.rmrep} is no longer a replica of ${s.name}`); await load();
    }
  }
  else if (d.del) {
    if (await ask({ title: `Delete share ${d.del}?`, body: "This deletes the share and every file in it, on the primary and on every replica. It cannot be undone.", ok: "Delete share", typed: d.del })) {
      await api("DELETE", `/api/shares/${d.del}?confirm=${encodeURIComponent(d.del)}`); if (current === d.del) closeDetail(true); toast(`Share ${d.del} deleted`); await load();
    }
  }
  else if (d.install) { const r = await api("GET", `/api/servers/${d.install}/install`); showInstall(d.install, r.install); }
  else if (d.rm) {
    if (await ask({ title: `Remove node ${d.rm}?`, body: "The hub forgets this node. Its data stays on the machine and its service keeps running until you stop it.", ok: "Remove node" })) {
      await api("DELETE", `/api/servers/${d.rm}`); toast(`Node ${d.rm} removed`); await load();
    }
  }
  else if (d.open) { go("shares"); await openShare(d.open, ""); $("#detail").scrollIntoView({ behavior: "smooth", block: "start" }); }
  else if (d.dir !== undefined) await openShare(current, d.dir);
  else if (d.view !== undefined) await openFile(d.view, d.mode);
  else if (d.rmfile !== undefined) {
    if (await ask({ title: `Delete ${d.rmfile}?`, body: "Folders are deleted with everything inside. The replicas drop it a few seconds later.", ok: "Delete" })) {
      await api("DELETE", `/api/shares/${current}/file?path=${encodeURIComponent(d.rmfile)}&recursive=1`); toast(`Deleted ${d.rmfile}`);
      if (editing && under(editing.path, d.rmfile)) closeEditor(true);
      await openShare(current, cwd);
    }
  }
  else if (d.fdelsel !== undefined) {
    const ps = $$("[data-fsel]:checked").map((c) => c.dataset.fsel); if (!ps.length) return;
    if (await ask({ title: `Delete ${ps.length} item${ps.length > 1 ? "s" : ""}?`, body: `${ps.slice(0, 8).join(", ")}${ps.length > 8 ? ` and ${ps.length - 8} more` : ""}. Folders are deleted with everything inside. The replicas drop them a few seconds later.`, ok: `Delete ${ps.length}` })) {
      let done = 0;
      try {
        await busy(el, "Deleting", async () => { for (const p of ps) { await api("DELETE", `/api/shares/${current}/file?path=${encodeURIComponent(p)}&recursive=1`); done++; if (editing && under(editing.path, p)) closeEditor(true); } });
        toast(`Deleted ${done} item${done > 1 ? "s" : ""}`);
      } finally { await openShare(current, cwd); }
    }
  }
  else if (d.fnew) {
    const dir = d.fnew === "dir", n = await ask({ title: dir ? "New folder" : "New file", body: `Created in /${current}${cwd ? "/" + cwd : ""}.`, ok: "Create", field: { label: "Name", value: "" } });
    if (!n) return;
    if (listing.some((x) => x.name === n)) throw new Error(`${n} already exists here`);
    const p = inDir(cwd, n.replace(/^\/+|\/+$/g, ""));
    if (dir) await api("POST", `/api/shares/${current}/fs`, { op: "mkdir", to: p }); else await rawFile(p, { method: "PUT", body: "" });
    toast(`Created ${p}`); await openShare(current, cwd); if (!dir) await openFile(p, "");
  }
  else if (d.fcopy || d.fcut) {
    const p = d.fcopy || d.fcut;
    clip = { share: current, path: p, type: listing.find((x) => inDir(cwd, x.name) === p)?.type, cut: !!d.fcut };
    toast(`${clip.cut ? "Cut" : "Copied"} ${p}. Open the target folder and press Paste.`); await openShare(current, cwd);
  }
  else if (d.fclear !== undefined) { clip = null; await openShare(current, cwd); }
  else if (d.fpaste !== undefined) {
    const base = clip.path.split("/").pop();
    if (clip.cut && inDir(cwd, base) === clip.path) { clip = null; await openShare(current, cwd); return; }
    const to = inDir(cwd, freeName(base, clip.type === "dir")), cut = clip.cut;
    await busy(el, "Pasting", () => api("POST", `/api/shares/${current}/fs`, { op: cut ? "move" : "copy", from: clip.path, to }));
    if (cut) { moved(clip.path, to); clip = null; }
    toast(`${cut ? "Moved" : "Copied"} to ${to}`); await openShare(current, cwd);
  }
  else if (d.fren) {
    const to = (await ask({ title: `Rename or move ${d.fren}`, body: "Type the new path inside the share. Missing folders are created.", ok: "Rename", field: { label: `Path in /${current}`, value: d.fren } }) || "").replace(/^\/+|\/+$/g, "");
    if (!to || to === d.fren) return;
    await api("POST", `/api/shares/${current}/fs`, { op: "move", from: d.fren, to }); moved(d.fren, to); toast(`Renamed to ${to}`); await openShare(current, cwd);
  }
  else if (d.ed === "save") await saveFile();
  else if (d.ed === "close") await closeEditor();
  else if (d.ed === "wrap") { const s = $("[data-ed-src]"); s.wrap = s.wrap === "off" ? "soft" : "off"; el.textContent = s.wrap === "off" ? "Wrap" : "No wrap"; }
  else if (d.ed === "copyall") { await navigator.clipboard.writeText($("[data-ed-src]").value); toast("Copied the whole file"); }
  else if (d.ed === "download") { const a = document.createElement("a"); a.href = URL.createObjectURL(editing.blob); a.download = editing.path.split("/").pop(); a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 1000); }
}));
document.body.addEventListener("change", guard(async (e) => {
  if (e.target.matches("[data-fall]")) $$("[data-fsel]").forEach((c) => { c.checked = e.target.checked; });
  if (e.target.matches("[data-fall],[data-fsel]")) { const n = $$("[data-fsel]:checked").length, b = $("[data-fdelsel]"); b.hidden = !n; b.textContent = `Delete selected (${n})`; return; }
  const name = e.target.dataset?.setReplica; if (!name || !e.target.value) return;
  await api("PATCH", `/api/shares/${name}`, { replica: e.target.value }); toast(`Replica added on ${e.target.value}. First sync started.`); await load();
}));

/* ---------- share detail ---------- */
async function closeDetail(force) { if (!(await closeEditor(force))) return; current = null; $("#detail").hidden = true; renderShares(); }
async function openShare(name, path) {
  const s = shares.find((x) => x.name === name); if (!s) return;
  if (current && name !== current && !(await closeEditor())) return;
  current = name; cwd = path; renderShares();
  const box = $("#detail"); box.hidden = false;
  if (!box.dataset.share || box.dataset.share !== name) box.innerHTML = `<div class="skel" style="width:40%"></div>`;
  box.dataset.share = name;
  const ents = (await api("GET", `/api/shares/${name}/ls?path=${encodeURIComponent(path)}`)) || [];
  const join = (n) => (path ? path + "/" : "") + n, parts = path ? path.split("/") : [];
  ents.sort((a, b) => (a.type === "dir") === (b.type === "dir") ? a.name.localeCompare(b.name) : a.type === "dir" ? -1 : 1);
  listing = ents;
  const pasteHere = clip && clip.share === name;
  box.innerHTML = `<div class="detail-head">
      <div><h2 class="mono">${esc(name)}</h2><p class="dim" style="font-size:12px">Stored on ${esc(s.primary)} (${esc(s.site)})${s.replica ? `, replicas on ${reps(s).map((r) => `${esc(r.name)} (${esc(r.site)})`).join(", ")}` : ", single copy"}</p></div>
      <div class="actions"><button class="btn sm" type="button" data-mount="${esc(name)}">Mount commands</button><button class="icon-btn" type="button" id="closeDetail" aria-label="Close files">${icon("x")}</button></div></div>
    <div class="files-bar">
      <nav class="crumbs" aria-label="Path"><button type="button" data-dir="">/${esc(name)}</button>${parts.map((p, i) => `/<button type="button" data-dir="${esc(parts.slice(0, i + 1).join("/"))}">${esc(p)}</button>`).join("")}</nav>
      <div class="files-tools">
        <button class="btn sm danger" type="button" data-fdelsel hidden>Delete selected</button>
        <button class="btn sm" type="button" data-fnew="file">${icon("plus")}File</button>
        <button class="btn sm" type="button" data-fnew="dir">${icon("plus")}Folder</button>
        ${pasteHere ? `<button class="btn sm primary" type="button" data-fpaste title="${clip.cut ? "Move" : "Copy"} ${esc(clip.path)} here">Paste ${esc(clip.path.split("/").pop())}</button><button class="icon-btn" type="button" data-fclear aria-label="Clear the clipboard">${icon("x")}</button>` : ""}
        <form id="upload" class="upload"><input type="file" name="f" multiple required aria-label="Files to upload"><button class="btn sm primary">Upload here</button></form>
      </div>
    </div>
    <div class="files" title="Drop files here to upload them to this folder"><table class="tbl"><thead><tr><th class="sel">${ents.length ? `<input type="checkbox" data-fall aria-label="Select all">` : ""}</th><th>Name</th><th class="num">Size</th><th>Modified</th><th></th></tr></thead><tbody>
      ${path ? `<tr><td></td><td colspan="4"><button class="fname" type="button" data-dir="${esc(parts.slice(0, -1).join("/"))}">${icon("up")}..</button></td></tr>` : ""}
      ${ents.map((e) => `<tr>
        <td class="sel"><input type="checkbox" data-fsel="${esc(join(e.name))}" aria-label="Select ${esc(e.name)}"></td>
        <td>${e.type === "dir" ? `<button class="fname" type="button" data-dir="${esc(join(e.name))}">${icon("folder")}${esc(e.name)}/</button>` : `<button class="fname" type="button" data-view="${esc(join(e.name))}" data-mode="${esc(e.mode)}" title="Open in the editor">${icon("file")}${esc(e.name)}</button>`}</td>
        <td class="num mono dim">${e.type === "dir" ? "" : fmtBytes(e.size)}</td>
        <td class="mono dim" style="font-size:12px">${new Date(e.mtime * 1000).toLocaleString()}</td>
        <td><div class="actions"><button class="btn sm" type="button" data-fcopy="${esc(join(e.name))}">Copy</button><button class="btn sm" type="button" data-fcut="${esc(join(e.name))}">Cut</button><button class="btn sm" type="button" data-fren="${esc(join(e.name))}">Rename</button><button class="btn sm danger" type="button" data-rmfile="${esc(join(e.name))}">Delete</button></div></td></tr>`).join("")}
      ${!ents.length ? `<tr><td colspan="5"><div class="empty">This folder is empty. Drop files here, upload them, or mount the share and write to it.</div></td></tr>` : ""}
    </tbody></table></div>`;
  $("#closeDetail").onclick = guard(() => closeDetail());
  // Uploads one file at a time; an existing file with the same name is replaced, as before.
  const upload = async (files, btn) => {
    if (!files.length) return;
    let done = 0;
    try {
      await busy(btn, "Uploading", async () => {
        for (const f of files) { btn.lastChild.textContent = `Uploading ${done + 1}/${files.length}`; await rawFile(join(f.name), { method: "PUT", body: f }); done++; }
      });
      toast(files.length === 1 ? `Uploaded ${files[0].name}` : `Uploaded ${done} files`);
    } finally { if (done) await openShare(name, path); }
  };
  $("#upload").onsubmit = guard(async (ev) => { ev.preventDefault(); await upload([...ev.target.f.files], ev.submitter); });
  const zone = $(".files", box);
  zone.ondragover = (ev) => { if (![...ev.dataTransfer.types].includes("Files")) return; ev.preventDefault(); ev.dataTransfer.dropEffect = "copy"; zone.classList.add("drop"); };
  zone.ondragleave = (ev) => { if (!zone.contains(ev.relatedTarget)) zone.classList.remove("drop"); };
  zone.ondrop = guard(async (ev) => {
    ev.preventDefault(); zone.classList.remove("drop");
    // Folders arrive as entries that cannot be read as files; skip them.
    const items = [...ev.dataTransfer.items].filter((i) => i.kind === "file"), dirs = items.filter((i) => i.webkitGetAsEntry?.()?.isDirectory).length;
    const files = items.filter((i) => !i.webkitGetAsEntry?.()?.isDirectory).map((i) => i.getAsFile()).filter(Boolean);
    if (dirs) toast(`Skipped ${dirs} folder${dirs > 1 ? "s" : ""}: drop files, not folders`);
    await upload(files, $("#upload button"));
  });
}

/* ---------- file editor ---------- */
const under = (p, dir) => p === dir || p.startsWith(dir + "/");
const edSrc = () => $("[data-ed-src]");
const dirty = () => !!editing && !editing.ro && edSrc().value !== editing.saved;
// rawFile reads or writes one file of the open share, as bytes rather than parsed JSON.
async function rawFile(path, { q = "", ...init } = {}) {
  const r = await fetch(`/api/shares/${current}/file?path=${encodeURIComponent(path)}${q}`, { ...init, headers: authHeaders() });
  if (r.status === 401) { signOut(true); throw new Error("Your session ended. Sign in again."); }
  if (!r.ok) { const t = await r.text(); let m = t || r.statusText; try { m = JSON.parse(t).error || m; } catch {} throw new Error(m); }
  return r;
}
function edState() {
  $("[data-ed-path]").textContent = `/${current}/${editing.path}${dirty() ? " •" : ""}`;
  $("[data-ed-meta]").textContent = `${fmtBytes(editing.blob.size)}${editing.mode ? " · " + editing.mode : ""}`;
  $('[data-ed="save"]').disabled = !dirty();
}
async function openFile(path, mode) {
  if (editing?.path === path) { $("#editor").scrollIntoView({ behavior: "smooth", block: "nearest" }); return; }
  if (!(await closeEditor())) return;
  const blob = await (await rawFile(path)).blob();
  const bin = new Uint8Array(await blob.slice(0, 8192).arrayBuffer()).includes(0), big = blob.size > 2 << 20;
  const text = bin || big ? "" : await blob.text(), src = edSrc(), note = $("[data-ed-note]");
  editing = { path, mode, saved: text, blob, ro: bin || big };
  src.value = text; src.hidden = editing.ro; src.scrollTop = 0;
  note.hidden = !editing.ro; note.textContent = bin ? "Binary file, not shown. Use Download to get it." : "This file is larger than 2 MB. Use Download to get it.";
  $$('[data-ed="wrap"],[data-ed="copyall"]').forEach((b) => (b.hidden = editing.ro));
  const ed = $("#editor"); ed.hidden = false; edState();
  ed.scrollIntoView({ behavior: "smooth", block: "nearest" }); if (!editing.ro) src.focus({ preventScroll: true });
}
async function saveFile() {
  if (!dirty()) return;
  const v = edSrc().value, p = editing.path;
  await rawFile(p, { method: "PUT", body: v, q: editing.mode ? `&mode=${editing.mode}` : "" });
  if (editing?.path !== p) return;
  editing.saved = v; editing.blob = new Blob([v]); edState(); toast(`Saved ${p}`);
  if (current) await openShare(current, cwd);
}
// closeEditor resolves false when the user keeps unsaved changes.
async function closeEditor(force) {
  if (!editing) return true;
  if (!force && dirty() && !(await ask({ title: "Discard unsaved changes?", body: `${editing.path} has changes that are not saved.`, ok: "Discard" }))) return false;
  editing = null; $("#editor").hidden = true; return true;
}
function moved(from, to) { if (editing && under(editing.path, from)) { editing.path = to + editing.path.slice(from.length); edState(); } }
// freeName picks "name copy.ext", "name copy 2.ext", ... when name is taken in the open folder.
function freeName(name, dir) {
  const taken = new Set(listing.map((x) => x.name)); if (!taken.has(name)) return name;
  const [, stem, ext = ""] = dir ? [, name] : name.match(/^(.+?)(\.[^.]+)?$/);
  for (let i = 1; ; i++) { const n = `${stem} copy${i > 1 ? " " + i : ""}${ext}`; if (!taken.has(n)) return n; }
}
// Phones wrap long lines by default, so the text fits without sideways scrolling.
if (innerWidth < 800) { edSrc().wrap = "soft"; $('[data-ed="wrap"]').textContent = "No wrap"; }
edSrc().addEventListener("input", () => edState());
edSrc().addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key === "s") { e.preventDefault(); saveFile().catch((er) => toast(er.message, true)); }
  if (e.key === "Tab" && !e.shiftKey) { e.preventDefault(); e.target.setRangeText("  ", e.target.selectionStart, e.target.selectionEnd, "end"); edState(); }
});
addEventListener("beforeunload", (e) => { if (dirty()) e.preventDefault(); });

/* ---------- refresh, start ---------- */
$("#reloadBtn").onclick = guard(async (e) => { await busy(e.currentTarget, "Refreshing", load); toast("Status refreshed"); });
function start() {
  $("#login").hidden = true; $("#app").hidden = false;
  $("#mcpUrl").textContent = location.origin + "/mcp";
  $("#mcpUrlTok").textContent = location.origin + "/mcp/<admin-token>";
  go(["overview", "shares", "nodes", "mcp"].includes(location.hash.slice(1)) ? location.hash.slice(1) : "overview");
  $("[data-sites-map]").innerHTML = `<div class="skel"></div><div class="skel" style="width:70%"></div>`;
  load().catch((e) => toast(e.message, true));
}
// SSO errors come back as ?sso_error=...; show them on the sign-in card and clean the URL.
const ssoErr = new URLSearchParams(location.search).get("sso_error");
if (ssoErr) { $("#loginErr").textContent = ssoErr; $("#loginErr").hidden = false; history.replaceState(null, "", location.pathname + location.hash); }
if (token) start();
else fetch("/auth/me").then((r) => (r.ok ? r.json() : Promise.reject())).then((me) => { $("#logout").title = `Sign out ${me.email}`; start(); }).catch(showLogin);
setInterval(() => { if (!$("#app").hidden && !document.hidden && !$("dialog[open]")) load().catch(() => {}); }, 15000);

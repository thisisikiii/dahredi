// Dahredi hub UI: plain JS, talks to /api with the admin token.
const $ = (s, el = document) => el.querySelector(s);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const fmtBytes = (n) => { if (n == null) return "-"; const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0; while (n >= 1024 && i < 4) { n /= 1024; i++; } return n.toFixed(i ? 1 : 0) + " " + u[i]; };
const ago = (t) => { if (!t) return "never"; const s = (Date.now() - new Date(t)) / 1000; return s < 60 ? Math.round(s) + "s ago" : s < 3600 ? Math.round(s / 60) + "m ago" : Math.round(s / 3600) + "h ago"; };

let token = localStorage.getItem("dahredi.token") || "";
let servers = [], shares = [], current = null, cwd = "";

async function api(method, path, body) {
  const r = await fetch(path, { method, headers: { Authorization: "Bearer " + token, ...(body !== undefined && { "Content-Type": "application/json" }) }, body: body !== undefined ? JSON.stringify(body) : undefined });
  if (r.status === 401) { signOut(); throw new Error("unauthorized"); }
  if (!r.ok) { let m = r.statusText; try { m = (await r.json()).error || m; } catch {} throw new Error(m); }
  return r.status === 204 ? null : r.headers.get("Content-Type")?.includes("json") ? r.json() : r.text();
}
const guard = (fn) => async (...a) => { try { await fn(...a); } catch (e) { alert(e.message); } };

function signOut() { localStorage.removeItem("dahredi.token"); token = ""; $("#app").hidden = true; $("#login").hidden = false; }
$("#logout").onclick = signOut;
$("#loginForm").onsubmit = guard(async (e) => {
  e.preventDefault(); token = $("#token").value.trim();
  await api("GET", "/api/servers"); localStorage.setItem("dahredi.token", token); start();
});

document.querySelectorAll("nav button").forEach((b) => b.onclick = () => {
  document.querySelectorAll("nav button").forEach((x) => x.classList.toggle("on", x === b));
  for (const t of ["shares", "servers", "mcp"]) $("#tab-" + t).hidden = t !== b.dataset.tab;
});

async function load() {
  [servers, shares] = await Promise.all([api("GET", "/api/servers"), api("GET", "/api/shares")]);
  renderServers(); renderShares();
}

function serverOptions(sel, withNone, avoidSite) {
  const opts = servers.map((s) => {
    const free = s.online ? fmtBytes(s.health.avail) + " free" : "offline";
    return `<option value="${esc(s.name)}" ${!s.online ? "disabled" : ""}>${esc(s.name)} (${esc(s.site)}, ${free})</option>`;
  });
  sel.innerHTML = (withNone ? `<option value="">none</option>` : "") + opts.join("");
  if (avoidSite !== undefined) { // prefer a server in another site
    const other = servers.find((s) => s.online && s.site !== avoidSite);
    sel.value = other ? other.name : "";
  }
}

function renderServers() {
  serverOptions($("#newShare [name=server]"));
  const p = servers.find((s) => s.name === $("#newShare [name=server]").value);
  serverOptions($("#newShare [name=replica]"), true, p?.site);
  $("#servers tbody").innerHTML = servers.map((s) => `<tr>
    <td>${esc(s.name)}</td><td>${esc(s.site)}</td><td>${esc(s.addr)}</td>
    <td>${s.online ? `<span class="ok">online</span> <span class="muted">${esc(s.health.version)}</span>` : `<span class="bad">offline</span><div class="muted">${esc(s.error)}</div>`}</td>
    <td>${s.online ? fmtBytes(s.health.avail) + " / " + fmtBytes(s.health.total) : "-"}</td>
    <td>${s.online ? s.health.shares : "-"}</td>
    <td class="actions"><button class="small ghost" data-install="${esc(s.name)}">Install command</button><button class="small danger" data-rm="${esc(s.name)}">Remove</button></td></tr>`).join("");
}
$("#newShare [name=server]").onchange = () => {
  const p = servers.find((s) => s.name === $("#newShare [name=server]").value);
  serverOptions($("#newShare [name=replica]"), true, p?.site);
};

function renderShares() {
  $("#shares tbody").innerHTML = shares.map((s) => {
    const sync = !s.replica ? "-" : s.sync.running ? "running" : `<span class="${s.sync.ok ? "ok" : "bad"}">${ago(s.sync.at)}</span>${s.sync.err ? `<div class="muted">${esc(s.sync.err)}</div>` : ""}`;
    return `<tr><td><a data-open="${esc(s.name)}">${esc(s.name)}</a></td>
      <td>${esc(s.primary)} <span class="muted">${esc(s.site)}</span></td>
      <td>${s.replica ? esc(s.replica) + ` <span class="muted">${esc(s.replicaSite)}</span>` : "-"}</td>
      <td>${fmtBytes(s.bytes)} <span class="muted">${s.files} files</span></td><td>${sync}</td>
      <td class="actions">${s.replica ? `<button class="small" data-sync="${esc(s.name)}">Sync now</button><button class="small ghost" data-promote="${esc(s.name)}">Promote replica</button>` : ""}
        <button class="small danger" data-del="${esc(s.name)}">Delete</button></td></tr>`;
  }).join("") || `<tr><td colspan="6" class="muted">No shares yet. Create one above.</td></tr>`;
}

$("#newShare").onsubmit = guard(async (e) => {
  e.preventDefault(); const f = new FormData(e.target);
  await api("POST", "/api/shares", { name: f.get("name"), server: f.get("server"), replica: f.get("replica") });
  e.target.reset(); await load();
});

$("#newServer").onsubmit = guard(async (e) => {
  e.preventDefault(); const f = new FormData(e.target);
  const r = await api("POST", "/api/servers", { name: f.get("name"), site: f.get("site"), addr: f.get("addr") });
  showInstall(r.server.name, r.install); e.target.reset(); await load();
});
function showInstall(name, cmd) {
  $("#installOut").hidden = false;
  $("#installOut").textContent = `Run this on ${name} as root:\n\n${cmd}`;
}

document.body.addEventListener("click", guard(async (e) => {
  const d = e.target.dataset;
  if (d.install) { const r = await api("GET", `/api/servers/${d.install}/install`); showInstall(d.install, r.install); }
  else if (d.rm) { if (confirm(`Remove server ${d.rm} from Dahredi? Its data stays on the machine.`)) { await api("DELETE", `/api/servers/${d.rm}`); await load(); } }
  else if (d.sync) { e.target.disabled = true; e.target.textContent = "Syncing..."; await api("POST", `/api/shares/${d.sync}/sync`); await load(); }
  else if (d.promote) { if (confirm(`Make ${d.promote}'s replica the primary? Clients must remount from the new server.`)) { await api("POST", `/api/shares/${d.promote}/promote`); await load(); } }
  else if (d.del) { const n = prompt(`This deletes share ${d.del} and all its data on both servers. Type the share name to confirm.`); if (n === d.del) { await api("DELETE", `/api/shares/${d.del}?confirm=${encodeURIComponent(n)}`); if (current === d.del) { current = null; $("#detail").hidden = true; } await load(); } }
  else if (d.open) { await openShare(d.open, ""); }
  else if (d.dir !== undefined) { await openShare(current, d.dir); }
  else if (d.view !== undefined) { const t = await api("GET", `/api/shares/${current}/file?path=${encodeURIComponent(d.view)}`); $("#viewer").textContent = typeof t === "string" ? t : JSON.stringify(t, null, 2); }
  else if (d.rmfile !== undefined) { if (confirm(`Delete ${d.rmfile}?`)) { await api("DELETE", `/api/shares/${current}/file?path=${encodeURIComponent(d.rmfile)}&recursive=1`); await openShare(current, cwd); } }
}));

async function openShare(name, path) {
  const s = shares.find((x) => x.name === name); if (!s) return;
  current = name; cwd = path;
  const ents = await api("GET", `/api/shares/${name}/ls?path=${encodeURIComponent(path)}`) || [];
  const join = (n) => (path ? path + "/" : "") + n;
  const up = path ? `<tr><td><a data-dir="${esc(path.split("/").slice(0, -1).join("/"))}">..</a></td><td></td><td></td><td></td></tr>` : "";
  $("#detail").hidden = false;
  $("#detail").innerHTML = `<h2>${esc(name)} <span class="muted">on ${esc(s.primary)} (${esc(s.site)})</span></h2>
    <p class="muted">Mount on a Linux host:</p><pre>${esc(s.mount.command)}</pre>
    <p class="muted">/etc/fstab:</p><pre>${esc(s.mount.fstab)}</pre>
    <p class="muted">Docker volume:</p><pre>${esc(s.mount.docker)}</pre>
    <p class="muted">docker compose:</p><pre>${esc(s.mount.compose)}</pre>
    <h2>Files: /${esc(path)}</h2>
    <form id="upload" class="row"><input type="file" name="f" required><button class="small">Upload here</button></form>
    <table class="files"><tbody>${up}${ents.map((e) => `<tr>
      <td>${e.type === "dir" ? `<a data-dir="${esc(join(e.name))}">${esc(e.name)}/</a>` : `<a data-view="${esc(join(e.name))}">${esc(e.name)}</a>`}</td>
      <td class="muted">${e.type === "dir" ? "" : fmtBytes(e.size)}</td><td class="muted">${new Date(e.mtime * 1000).toLocaleString()}</td>
      <td><button class="small danger" data-rmfile="${esc(join(e.name))}">Delete</button></td></tr>`).join("")}</tbody></table>
    <pre id="viewer"></pre>`;
  $("#upload").onsubmit = guard(async (ev) => {
    ev.preventDefault(); const file = ev.target.f.files[0];
    const r = await fetch(`/api/shares/${name}/file?path=${encodeURIComponent(join(file.name))}`, { method: "PUT", headers: { Authorization: "Bearer " + token }, body: file });
    if (!r.ok) throw new Error(await r.text());
    await openShare(name, path);
  });
}

function start() {
  $("#login").hidden = true; $("#app").hidden = false;
  $("#mcpUrl").textContent = location.origin + "/mcp";
  $("#mcpUrlTok").textContent = location.origin + "/mcp/<admin-token>";
  load().catch((e) => alert(e.message));
}
token ? start() : signOut();
setInterval(() => { if (token && !document.hidden) load().catch(() => {}); }, 15000);

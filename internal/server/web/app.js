'use strict';
/* RMM console — dependency-free SPA. All server data is escaped with esc(). */

const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const state = { me: null, company: '', cleanup: [], clients: [], users: [] };

async function api(method, path, body) {
  const opt = { method, headers: { 'X-RMM-CSRF': '1' }, credentials: 'same-origin' };
  if (body !== undefined) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
  const r = await fetch(path, opt);
  if (r.status === 401 && !path.startsWith('/api/login')) { location.hash = '#/login'; throw new Error('Please sign in'); }
  const ct = r.headers.get('content-type') || '';
  const data = ct.includes('json') ? await r.json() : await r.text();
  if (!r.ok) throw new Error((data && data.error) || r.statusText);
  return data;
}
const GET = p => api('GET', p), POST = (p, b) => api('POST', p, b ?? {}), PUT = (p, b) => api('PUT', p, b), DEL = p => api('DELETE', p);

function toast(msg, err) {
  const t = document.createElement('div');
  t.className = 'toast' + (err ? ' err' : '');
  t.textContent = msg;
  $('#toasts').appendChild(t);
  setTimeout(() => t.remove(), err ? 7000 : 3500);
}
const fail = e => toast(e.message || String(e), true);

function ago(ts) {
  if (!ts) return 'never';
  const d = Date.now() / 1000 - ts;
  if (d < 60) return 'just now';
  if (d < 3600) return Math.floor(d / 60) + 'm ago';
  if (d < 86400) return Math.floor(d / 3600) + 'h ago';
  return Math.floor(d / 86400) + 'd ago';
}
const dt = ts => ts ? new Date(ts * 1000).toLocaleString() : '—';
const d1 = n => (n ?? 0).toFixed ? (+n).toFixed(1) : n;
const money = n => (+n || 0).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });
function bar(pct) {
  pct = Math.max(0, Math.min(100, +pct || 0));
  const cls = pct >= 90 ? 'c' : pct >= 75 ? 'w' : '';
  return `<div class="row" style="gap:6px;flex-wrap:nowrap"><div class="bar ${cls}" style="flex:1"><i style="width:${pct}%"></i></div><span class="small mono" style="width:38px;text-align:right">${pct.toFixed(0)}%</span></div>`;
}
const sevBadge = s => `<span class="badge ${s === 'critical' ? 'crit' : s === 'warning' ? 'warn' : s === 'ok' ? 'ok' : 'info'}">${esc(s)}</span>`;
const statusTxt = s => `<span class="status-${esc(s)}">${esc(String(s).replace('_', ' '))}</span>`;
const secDot = s => `<span class="dotst ${s === 'critical' ? 'crit' : s === 'warning' ? 'warn' : s === 'ok' ? 'ok' : ''}" title="security: ${esc(s)}"></span>`;
const can = role => ({ readonly: 1, tech: 2, admin: 3 }[state.me?.role] || 0) >= ({ readonly: 1, tech: 2, admin: 3 }[role]);
const maxDisk = m => Math.max(0, ...((m && m.disks) || []).map(d => d.percent));
const clientOpts = (sel, allLabel) => (allLabel ? `<option value="0">${esc(allLabel)}</option>` : '') +
  state.clients.map(c => `<option value="${c.id}" ${+sel === c.id ? 'selected' : ''}>${esc(c.name)}</option>`).join('');

function modal(title, bodyHTML, { wide, okText = 'Save', onOk, noCancel } = {}) {
  const root = $('#modal-root');
  root.innerHTML = `<div class="modal-bg"><div class="modal ${wide ? 'wide' : ''}"><h2>${esc(title)}</h2>
    <div class="mbody">${bodyHTML}</div><div class="actions">${noCancel ? '' : '<button data-x>Cancel</button>'}
    ${onOk ? `<button class="primary" data-ok>${esc(okText)}</button>` : '<button data-x>Close</button>'}</div></div></div>`;
  const close = () => (root.innerHTML = '');
  $$('[data-x]', root).forEach(b => (b.onclick = close));
  $('.modal-bg', root).onclick = e => { if (e.target.classList.contains('modal-bg')) close(); };
  if (onOk) $('[data-ok]', root).onclick = async () => {
    const b = $('[data-ok]', root); b.disabled = true;
    try { if ((await onOk(root)) !== false) close(); } catch (e) { fail(e); } finally { b.disabled = false; }
  };
  return root;
}
function formVals(root) {
  const o = {};
  $$('[name]', root).forEach(el => {
    if (el.type === 'checkbox') o[el.name] = el.checked;
    else if (el.type === 'number' || el.dataset.num !== undefined) o[el.name] = el.value === '' ? 0 : +el.value;
    else o[el.name] = el.value;
  });
  return o;
}
const confirmDo = (msg, fn) => modal('Confirm', `<p>${esc(msg)}</p>`, { okText: 'Yes, continue', onOk: fn });

/* ---------------- SVG line chart ---------------- */
function lineChart(points, series, { max = 100, height = 220 } = {}) {
  if (!points.length) return '<div class="empty">No data in this range yet.</div>';
  const W = 900, H = height, L = 34, R = 8, T = 8, B = 22;
  const t0 = points[0][0], t1 = points[points.length - 1][0] || t0 + 1;
  const x = t => L + ((t - t0) / Math.max(1, t1 - t0)) * (W - L - R);
  const y = v => T + (1 - Math.min(v, max) / max) * (H - T - B);
  let g = '<g class="grid">';
  for (let v = 0; v <= max; v += max / 4) g += `<line x1="${L}" x2="${W - R}" y1="${y(v)}" y2="${y(v)}"/><text x="2" y="${y(v) + 3}">${v}%</text>`;
  g += '</g>';
  const span = t1 - t0, fmt = span > 172800 ? { month: 'short', day: 'numeric' } : { hour: '2-digit', minute: '2-digit' };
  for (let i = 0; i <= (span ? 4 : 0); i++) { const t = t0 + (span * i) / 4; g += `<text x="${Math.min(x(t) - 14, W - 50)}" y="${H - 6}">${new Date(t * 1000).toLocaleString([], fmt)}</text>`; }
  const paths = series.map(s => {
    let d = '', prev = null;
    for (const p of points) {
      const gap = prev && p[0] - prev > Math.max(600, span / 40);
      d += (d === '' || gap ? 'M' : 'L') + x(p[0]).toFixed(1) + ',' + y(p[s.i]).toFixed(1);
      prev = p[0];
    }
    const dots = points.length <= 30 ? points.map(p => `<circle cx="${x(p[0]).toFixed(1)}" cy="${y(p[s.i]).toFixed(1)}" r="2.5" fill="${s.color}"/>`).join('') : '';
    return `<path d="${d}" fill="none" stroke="${s.color}" stroke-width="1.6" vector-effect="non-scaling-stroke"/>${dots}`;
  }).join('');
  return `<svg class="chart" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none">${g}${paths}</svg>
    <div class="legend">${series.map(s => `<span><i style="background:${s.color}"></i>${esc(s.name)}</span>`).join('')}</div>`;
}

/* ---------------- installable app (PWA) ---------------- */
let installPrompt = null;
window.addEventListener('beforeinstallprompt', e => { e.preventDefault(); installPrompt = e; const a = $('#installapp'); if (!a && state.me) router(); });
async function installApp(e) {
  if (e) e.preventDefault();
  if (!installPrompt) return;
  installPrompt.prompt();
  await installPrompt.userChoice.catch(() => { });
  installPrompt = null; router();
}
const isStandalone = () => matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;

/* ---------------- layout + router ---------------- */
const NAV = [
  ['Monitor'], ['dashboard', 'Dashboard'], ['devices', 'Devices'], ['alerts', 'Alerts', 'alerts'],
  ['Service'], ['chats', 'Live chat', 'chats'], ['tickets', 'Tickets', 'tickets'], ['patches', 'Patching'], ['scripts', 'Scripts & jobs'],
  ['Business'], ['clients', 'Clients'], ['integrations', 'Integrations'], ['billing', 'Billing'], ['reports', 'Reports'],
  ['Admin'], ['settings', 'Settings'],
];
let navCounts = {};
function layout(active) {
  return `<header class="mbar"><button id="menu" aria-label="Menu">☰</button><b>${esc(state.company || 'RMM')}</b>${navCounts.chats ? `<a href="#/chats" class="badge crit">${navCounts.chats} chat</a>` : ''}${navCounts.alerts ? `<a href="#/alerts" class="badge warn">${navCounts.alerts}</a>` : ''}</header><div class="scrim" id="scrim"></div><div class="layout"><aside class="side" id="side"><div class="brand"><span class="dot"></span>${esc(state.company || 'RMM')}</div>
  <nav class="nav">${NAV.map(n => n.length === 1 ? `<div class="sec">${n[0]}</div>` :
    `<a href="#/${n[0]}" class="${active === n[0] ? 'active' : ''}" data-nav="${n[0]}">${n[1]}${n[2] && navCounts[n[2]] ? `<span class="badge ${n[2] === 'tickets' ? 'warn' : 'crit'}">${navCounts[n[2]]}</span>` : ''}</a>`).join('')}
  </nav><div style="margin-top:20px;padding:0 10px" class="small muted">${esc(state.me?.email)}<br>${esc(state.me?.role)} · <a href="#" id="logout">Sign out</a><br><span class="muted">server ${esc(state.serverVersion || '')}</span>${installPrompt ? '<br><a href="#" id="installapp">📱 Install app</a>' : ''}</div>
  </aside><main class="main" id="main"><div class="empty">Loading…</div></main></div>`;
}
async function refreshCounts() {
  try {
    const d = await GET('/api/dashboard');
    navCounts = { alerts: Object.values(d.alerts || {}).reduce((a, b) => a + b, 0), tickets: Object.values(d.tickets || {}).reduce((a, b) => a + b, 0), chats: d.chats_waiting || 0 };
    document.title = (navCounts.chats ? `(${navCounts.chats}) ` : '') + 'RMM Console';
  } catch { }
}
function every(ms, fn) { const id = setInterval(fn, ms); state.cleanup.push(() => clearInterval(id)); }

const routes = {};
async function router() {
  state.cleanup.forEach(f => { try { f(); } catch { } });
  state.cleanup = [];
  $('#modal-root').innerHTML = '';
  const parts = location.hash.replace(/^#\/?/, '').split('/');
  const name = parts[0] || 'dashboard';
  if (name === 'login' || name === 'setup') return routes[name]();
  if (!state.me) {
    try { const me = await GET('/api/me'); state.me = me.user; state.company = me.company; state.serverVersion = me.server_version; }
    catch { const s = await GET('/api/setup').catch(() => ({})); location.hash = s.needs_setup ? '#/setup' : '#/login'; return; }
    try { state.clients = await GET('/api/clients'); } catch { }
  }
  await refreshCounts();
  $('#app').innerHTML = layout(name);
  const side = $('#side'), scrim = $('#scrim'), toggle = open => { side.classList.toggle('open', open); scrim.classList.toggle('open', open); };
  $('#menu').onclick = () => toggle(!side.classList.contains('open'));
  scrim.onclick = () => toggle(false);
  $$('.nav a').forEach(a => a.addEventListener('click', () => toggle(false)));
  const inst = $('#installapp'); if (inst) inst.onclick = installApp;
  $('#logout').onclick = async e => { e.preventDefault(); await POST('/api/logout').catch(() => { }); state.me = null; location.hash = '#/login'; };
  const view = routes[name];
  if (!view) { $('#main').innerHTML = '<div class="empty">Not found</div>'; return; }
  try { await view(...parts.slice(1)); } catch (e) { $('#main').innerHTML = `<div class="empty">${esc(e.message)}</div>`; }
}
window.addEventListener('hashchange', router);
setInterval(async () => {
  if (!state.me || !$('.nav')) return;
  const before = navCounts.chats;
  await refreshCounts();
  const a = $('.nav a[data-nav="chats"]');
  if (a) a.innerHTML = 'Live chat' + (navCounts.chats ? `<span class="badge crit">${navCounts.chats}</span>` : '');
  if (navCounts.chats > before) toast('A client is waiting in Live chat');
}, 20000);
window.addEventListener('DOMContentLoaded', router);
const main = () => $('#main');
function header(title, actions = '', crumb = '') {
  return `<div class="topbar"><div>${crumb ? `<div class="crumb">${crumb}</div>` : ''}<h1>${title}</h1></div><div class="row">${actions}</div></div>`;
}

/* ---------------- login / setup ---------------- */
routes.login = () => {
  $('#app').innerHTML = `<form class="login" id="f"><h1>Sign in</h1><p class="muted">RMM management console</p>
    <label class="f"><span>Email</span><input name="email" type="email" autocomplete="username" required autofocus></label>
    <label class="f"><span>Password</span><input name="password" type="password" autocomplete="current-password" required></label>
    <button class="primary" style="width:100%;margin-top:8px">Sign in</button></form>`;
  $('#f').onsubmit = async e => {
    e.preventDefault();
    try { const r = await POST('/api/login', formVals(e.target)); state.me = r.user; state.me = null; location.hash = '#/dashboard'; }
    catch (err) { fail(err); }
  };
};
routes.setup = () => {
  $('#app').innerHTML = `<form class="login" id="f"><h1>Welcome</h1><p class="muted">Create the first administrator account.</p>
    <label class="f"><span>Company name</span><input name="company" required placeholder="Acme IT Services"></label>
    <label class="f"><span>Your name</span><input name="name" required></label>
    <label class="f"><span>Email</span><input name="email" type="email" required></label>
    <label class="f"><span>Password (10+ characters)</span><input name="password" type="password" minlength="10" required></label>
    <button class="primary" style="width:100%;margin-top:8px">Create account</button></form>`;
  $('#f').onsubmit = async e => {
    e.preventDefault();
    const v = formVals(e.target);
    try { await POST('/api/setup', v); await POST('/api/login', v); location.hash = '#/dashboard'; } catch (err) { fail(err); }
  };
};

/* ---------------- dashboard ---------------- */
routes.dashboard = async () => {
  const render = async () => {
    const [d, alerts, tickets] = await Promise.all([GET('/api/dashboard'), GET('/api/alerts?limit=8'), GET('/api/tickets?status=open')]);
    const sum = o => Object.values(o || {}).reduce((a, b) => a + b, 0);
    main().innerHTML = header('Dashboard', `<span class="muted small">auto-refreshing</span>`) + `
    <div class="grid g4">
      <div class="card kpi"><h3>Devices</h3><div class="v">${d.devices}</div><div class="s">${d.servers} servers · ${d.clients} clients</div></div>
      <div class="card kpi ${d.offline ? 'warn' : 'ok'}"><h3>Online</h3><div class="v">${d.online}<span class="muted" style="font-size:16px"> / ${d.devices}</span></div><div class="s">${d.offline} offline</div></div>
      <div class="card kpi ${d.alerts?.critical ? 'crit' : sum(d.alerts) ? 'warn' : 'ok'}"><h3>Open alerts</h3><div class="v">${sum(d.alerts)}</div><div class="s">${d.alerts?.critical || 0} critical · ${d.alerts?.warning || 0} warning</div></div>
      <div class="card kpi ${d.tickets_overdue ? 'crit' : ''}"><h3>Open tickets</h3><div class="v">${sum(d.tickets)}</div><div class="s">${d.tickets_overdue} overdue</div></div>
      <div class="card kpi ${d.security_critical ? 'crit' : d.security_warning ? 'warn' : 'ok'}"><h3>Security posture</h3><div class="v">${d.security_critical + d.security_warning}</div><div class="s">${d.security_critical} critical · ${d.security_warning} warning</div></div>
      <div class="card kpi ${d.patches_security ? 'warn' : 'ok'}"><h3>Pending updates</h3><div class="v">${d.patches_pending}</div><div class="s">${d.patches_security} security · ${d.patches_failed} failed</div></div>
      <div class="card kpi"><h3>Reboot pending</h3><div class="v">${d.reboot_pending}</div><div class="s">devices needing restart</div></div>
      <div class="card kpi ${d.integration_errors ? 'warn' : ''}"><h3>Active jobs</h3><div class="v">${d.jobs_active}</div><div class="s">${d.integration_errors} integration errors</div></div>
    </div>
    <div class="grid g2" style="margin-top:14px">
      <div class="card"><h3>Latest alerts</h3>${alerts.length ? `<table>${alerts.map(a => `<tr class="click" data-href="#/devices/${a.device_id}"><td>${sevBadge(a.severity)}</td><td>${esc(a.title)}<div class="small muted">${esc(a.hostname)} · ${esc(a.client_name)}</div></td><td class="small muted">${ago(a.created)}</td></tr>`).join('')}</table>` : '<div class="empty">All quiet 🎉</div>'}</div>
      <div class="card"><h3>Open tickets</h3>${tickets.length ? `<table>${tickets.slice(0, 8).map(t => `<tr class="click" data-href="#/tickets/${t.id}"><td class="mono">#${t.id}</td><td>${esc(t.subject)}<div class="small muted">${esc(t.client_name)} · ${esc(t.priority)}${t.overdue ? ' · <span class="sev-critical">overdue</span>' : ''}</div></td><td>${statusTxt(t.status)}</td></tr>`).join('')}</table>` : '<div class="empty">No open tickets</div>'}</div>
      <div class="card"><h3>Highest CPU now</h3><table>${(d.top_cpu || []).map(x => `<tr class="click" data-href="#/devices/${x.id}"><td>${esc(x.hostname)}<div class="small muted">${esc(x.client)}</div></td><td style="width:45%">${bar(x.value)}</td></tr>`).join('') || '<tr><td class="muted">No data</td></tr>'}</table></div>
      <div class="card"><h3>Fullest disks</h3><table>${(d.top_disk || []).map(x => `<tr class="click" data-href="#/devices/${x.id}"><td>${esc(x.hostname)}<div class="small muted">${esc(x.client)}</div></td><td style="width:45%">${bar(x.value)}</td></tr>`).join('') || '<tr><td class="muted">No data</td></tr>'}</table></div>
    </div>`;
    $$('[data-href]').forEach(r => (r.onclick = () => (location.hash = r.dataset.href)));
  };
  await render();
  every(15000, () => render().catch(() => { }));
};

/* ---------------- clients ---------------- */
routes.clients = async (id) => {
  if (id) return clientDetail(id);
  const list = state.clients = await GET('/api/clients');
  main().innerHTML = header('Clients', can('admin') ? '<button class="primary" id="add">Add client</button>' : '') +
    (list.length ? `<div class="tablewrap"><table><tr><th>Name</th><th>Devices</th><th>Online</th><th>Open alerts</th><th>Open tickets</th><th>Billing</th></tr>
    ${list.map(c => `<tr class="click" data-id="${c.id}"><td><b>${esc(c.name)}</b><div class="small muted">${esc(c.contact_name)} ${esc(c.contact_email)}</div></td>
      <td>${c.devices}</td><td>${c.online}</td><td>${c.open_alerts ? `<span class="badge crit">${c.open_alerts}</span>` : 0}</td><td>${c.open_tickets}</td><td class="small">${esc(c.billing_provider)}</td></tr>`).join('')}
    </table></div>` : '<div class="card empty">No clients yet. Add your first client to get an agent enrollment key.</div>');
  $$('tr[data-id]').forEach(r => (r.onclick = () => (location.hash = '#/clients/' + r.dataset.id)));
  const add = $('#add'); if (add) add.onclick = () => clientForm();
};
async function clientForm(c = {}) {
  const plans = await GET('/api/plans');
  modal(c.id ? 'Edit client' : 'Add client', `
    <label class="f"><span>Name</span><input name="name" value="${esc(c.name)}"></label>
    <div class="grid g2" style="gap:0 12px"><label class="f"><span>Contact name</span><input name="contact_name" value="${esc(c.contact_name)}"></label>
    <label class="f"><span>Contact email</span><input name="contact_email" value="${esc(c.contact_email)}"></label>
    <label class="f"><span>Phone</span><input name="phone" value="${esc(c.phone)}"></label>
    <label class="f"><span>Billing email</span><input name="billing_email" value="${esc(c.billing_email)}"></label>
    <label class="f"><span>Service plan</span><select name="plan_id" data-num><option value="0">— none —</option>${plans.map(p => `<option value="${p.id}" ${c.plan_id === p.id ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></label>
    <label class="f"><span>Invoice via</span><select name="billing_provider">${['manual', 'stripe', 'paypal'].map(p => `<option ${c.billing_provider === p ? 'selected' : ''}>${p}</option>`).join('')}</select></label></div>
    <label class="f"><span>Notes</span><textarea name="notes" style="min-height:70px">${esc(c.notes)}</textarea></label>`,
    { onOk: async r => { const v = formVals(r); c.id ? await PUT('/api/clients/' + c.id, v) : await POST('/api/clients', v); toast('Saved'); state.clients = await GET('/api/clients'); router(); } });
}
async function clientDetail(id) {
  const [c, devices, usage] = await Promise.all([GET('/api/clients/' + id), GET('/api/devices?client=' + id), GET('/api/usage?client=' + id)]);
  const u = usage[0] || {};
  main().innerHTML = header(esc(c.name), `${can('admin') ? '<button id="edit">Edit</button>' : ''}${can('tech') ? '<button class="primary" id="install">Deploy agent</button>' : ''}
     <a class="btn" href="/reports/client?client=${c.id}&days=30" target="_blank">Client report</a>`, '<a href="#/clients">Clients</a>') + `
    <div class="grid g4"><div class="card kpi"><h3>Devices</h3><div class="v">${devices.length}</div><div class="s">${devices.filter(d => d.online).length} online</div></div>
    <div class="card kpi"><h3>This month</h3><div class="v">${u.peak_workstations || 0}<span class="muted" style="font-size:15px"> ws</span> ${u.peak_servers || 0}<span class="muted" style="font-size:15px"> srv</span></div><div class="s">${esc(u.plan_name || 'no plan')} · est. ${money(u.estimate)}</div></div>
    <div class="card kpi"><h3>Billable hours</h3><div class="v">${u.billable_hours || 0}</div><div class="s">${u.uninvoiced_hours || 0} not yet invoiced</div></div>
    <div class="card"><h3>Client portal</h3><div class="small">Users submit tickets at:</div><div class="mono small" style="word-break:break-all"><a href="/portal/${esc(c.portal_key)}" target="_blank">${esc(location.origin)}/portal/${esc(c.portal_key)}</a></div></div></div>
    <h3 style="margin:22px 0 10px">Devices</h3>${deviceTable(devices)}`;
  bindDeviceTable();
  const e = $('#edit'); if (e) e.onclick = () => clientForm(c);
  const i = $('#install'); if (i) i.onclick = async () => {
    const cmds = await GET(`/api/clients/${id}/install`);
    modal('Deploy the agent to ' + c.name, `<p class="muted small">Run as Administrator / root on each machine. Enrollment key: <code>${esc(cmds.enrollment_key)}</code>
      ${can('admin') ? ' · <a href="#" id="rot">rotate keys</a>' : ''}</p>
      <h3 class="small muted">WINDOWS (PowerShell as admin)</h3><pre class="out">${esc(cmds.windows)}</pre>
      <h3 class="small muted" style="margin-top:12px">LINUX</h3><pre class="out">${esc(cmds.linux)}</pre>
      <h3 class="small muted" style="margin-top:12px">MACOS</h3><pre class="out">${esc(cmds.macos)}</pre>
      <p class="small muted">Agent binaries are served from the server's <code>-agents</code> directory (run <code>make agents</code>). For mass deployment push the same command via GPO/Intune/your existing tool.</p>`, { wide: true });
    const rot = $('#rot'); if (rot) rot.onclick = ev => { ev.preventDefault(); confirmDo('Rotate enrollment and portal keys? Existing agents keep working; old install commands and the old portal link stop working.', async () => { await POST(`/api/clients/${id}/rotate-keys`); toast('Keys rotated'); router(); }); };
  };
}

/* ---------------- devices ---------------- */
function deviceTable(list) {
  if (!list.length) return '<div class="card empty">No devices. Open a client and use “Deploy agent”.</div>';
  return `<div class="tablewrap"><table><tr><th><input type="checkbox" id="selall"></th><th>Device</th><th>Client</th><th>OS</th><th>CPU</th><th>RAM</th><th>Disk</th><th>Alerts</th><th>Updates</th><th>Last seen</th></tr>
  ${list.map(d => `<tr class="click" data-dev="${d.id}"><td onclick="event.stopPropagation()"><input type="checkbox" class="sel" value="${d.id}"></td>
    <td><span class="dotst ${d.online ? 'on' : ''}"></span>${secDot(d.security_state)}<b>${esc(d.display_name || d.hostname)}</b>
      ${d.maintenance ? '<span class="pill">maintenance</span>' : ''}${d.reboot_required ? '<span class="pill">reboot</span>' : ''}${d.update_available ? '<span class="pill" title="newer agent available">update</span>' : ''}
      <div class="small muted">${esc(d.role)} · ${esc(d.remote_ip)} ${(d.tags || []).map(t => `<span class="pill">${esc(t)}</span>`).join('')}</div></td>
    <td class="small">${esc(d.client_name)}</td><td class="small">${esc(d.os_version || d.os)}</td>
    <td style="width:110px">${d.online && d.metrics ? bar(d.metrics.cpu) : '<span class="muted">—</span>'}</td>
    <td style="width:110px">${d.online && d.metrics ? bar(d.metrics.mem) : '<span class="muted">—</span>'}</td>
    <td style="width:110px">${d.metrics ? bar(maxDisk(d.metrics)) : '<span class="muted">—</span>'}</td>
    <td>${d.open_alerts ? `<span class="badge crit">${d.open_alerts}</span>` : ''}</td><td>${d.pending_patches || ''}</td>
    <td class="small muted">${d.online ? 'online' : ago(d.last_seen)}</td></tr>`).join('')}</table></div>`;
}
function bindDeviceTable() {
  $$('tr[data-dev]').forEach(r => (r.onclick = () => (location.hash = '#/devices/' + r.dataset.dev)));
  const all = $('#selall'); if (all) all.onchange = () => $$('.sel').forEach(c => (c.checked = all.checked));
}
const selectedDevices = () => $$('.sel:checked').map(c => +c.value);

routes.devices = async (id, tab) => {
  if (id) return deviceDetail(+id, tab || 'overview');
  const q = new URLSearchParams(location.hash.split('?')[1] || '');
  const render = async () => {
    const client = $('#fclient')?.value || q.get('client') || 0, search = $('#fq')?.value || '';
    const list = await GET(`/api/devices?client=${client}&q=${encodeURIComponent(search)}`);
    $('#dlist').innerHTML = deviceTable(list);
    bindDeviceTable();
  };
  main().innerHTML = header('Devices', `<input id="fq" placeholder="Search host, IP, tag…"><select id="fclient">${clientOpts(q.get('client'), 'All clients')}</select>
    ${can('tech') ? '<button id="bulkrun">Run script on selected</button><button id="bulkscan">Scan updates</button><button id="bulkagent">Update agents</button>' : ''}
    <a class="btn" href="/api/reports/devices.csv" target="_blank">Export CSV</a>`) + '<div id="dlist"><div class="empty">Loading…</div></div>';
  $('#fq').oninput = () => render(); $('#fclient').onchange = () => render();
  const br = $('#bulkrun'); if (br) br.onclick = () => { const ids = selectedDevices(); if (!ids.length) return toast('Select devices first', true); runScriptDialog(ids); };
  const ba = $('#bulkagent'); if (ba) ba.onclick = () => {
    const ids = selectedDevices();
    confirmDo(ids.length ? `Update the agent on ${ids.length} selected device(s) to ${state.serverVersion}?` : `Update every outdated agent to ${state.serverVersion}? Online devices update within a minute; offline ones when they reconnect.`, async () => {
      const r = await POST('/api/agents/update', ids.length ? { device_ids: ids } : { all_outdated: true });
      toast(`Queued ${r.job_ids.length} agent update(s)` + (r.errors.length ? ` · ${r.errors.length} skipped` : ''));
      if (r.errors.length) fail(new Error(r.errors.slice(0, 3).join('; ')));
    });
  };
  const bs = $('#bulkscan'); if (bs) bs.onclick = async () => { const ids = selectedDevices(); if (!ids.length) return toast('Select devices first', true); const r = await POST('/api/patches/scan', { device_ids: ids }); toast(`Queued ${r.queued} scans`); };
  await render();
  every(20000, () => { if (!$$('.sel:checked').length) render().catch(() => { }); });
};

async function runScriptDialog(deviceIds, presetScript) {
  const scripts = await GET('/api/scripts');
  const root = modal(`Run on ${deviceIds.length} device(s)`, `
    <label class="f"><span>From library</span><select id="lib"><option value="">— custom script —</option>${scripts.map(s => `<option value="${s.id}">${esc(s.category)} › ${esc(s.name)} (${esc(s.os)})</option>`).join('')}</select></label>
    <div class="row"><label class="f grow"><span>Shell</span><select name="shell">${['powershell', 'cmd', 'bash', 'sh', 'python'].map(s => `<option>${s}</option>`).join('')}</select></label>
    <label class="f"><span>Timeout (seconds)</span><input name="timeout_sec" type="number" value="900"></label></div>
    <label class="f"><span>Script</span><textarea name="script" spellcheck="false">${esc(presetScript || '')}</textarea></label>`,
    { wide: true, okText: 'Run now', onOk: async r => {
      const v = formVals(r);
      const res = await POST('/api/jobs', { device_ids: deviceIds, kind: 'script', shell: v.shell, script: v.script, timeout_sec: v.timeout_sec });
      toast(`Started ${res.job_ids.length} job(s)`);
      if (res.job_ids.length === 1) showJob(res.job_ids[0]);
      return res.job_ids.length !== 1 ? undefined : false;
    } });
  $('#lib', root).onchange = e => { const s = scripts.find(x => x.id == e.target.value); if (s) { $('[name=script]', root).value = s.body; $('[name=shell]', root).value = s.shell; } };
}

async function showJob(id) {
  let timer;
  const root = modal('Job #' + id, '<div id="jobbody"><div class="empty">Loading…</div></div>', { wide: true });
  const load = async () => {
    if (!document.body.contains(root.firstChild)) return clearInterval(timer);
    const j = await GET('/api/jobs/' + id);
    const pre = $('#joblog', root), atBottom = !pre || pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
    $('#jobbody', root).innerHTML = `<div class="kv small"><div>Status</div><div>${statusTxt(j.status)} ${j.exit_code ? '(exit ' + j.exit_code + ')' : ''}</div>
      <div>Kind</div><div>${esc(j.kind)} ${esc(j.shell || '')}</div><div>Created</div><div>${dt(j.created)} by ${esc(j.created_by)}</div>
      ${j.error ? `<div>Error</div><div class="sev-critical">${esc(j.error)}</div>` : ''}</div>
      <pre class="out" id="joblog" style="margin-top:12px">${esc(j.output || (['queued', 'sent'].includes(j.status) ? 'Waiting for the agent…' : '(no output)'))}</pre>
      ${['queued', 'sent', 'running'].includes(j.status) && can('tech') ? '<button class="danger sm" id="jcancel" style="margin-top:10px">Cancel job</button>' : ''}`;
    const p2 = $('#joblog', root); if (atBottom) p2.scrollTop = p2.scrollHeight;
    const c = $('#jcancel', root); if (c) c.onclick = async () => { await POST(`/api/jobs/${id}/cancel`); load(); };
    if (!['queued', 'sent', 'running'].includes(j.status)) clearInterval(timer);
  };
  await load();
  timer = setInterval(() => load().catch(() => clearInterval(timer)), 1500);
}

async function deviceDetail(id, tab) {
  const { device: d, client_name, security_state, update_available, latest_agent } = await GET('/api/devices/' + id);
  const tabs = [['overview', 'Overview'], ['performance', 'Performance'], ['jobs', 'Scripts & jobs'], ['terminal', 'Terminal'], ['remote', 'Remote access'],
    ['patches', 'Updates'], ['security', 'Security'], ['software', 'Software'], ['alerts', 'Alerts'], ['tickets', 'Tickets']];
  const name = d.display_name || d.hostname;
  main().innerHTML = header(`<span class="dotst ${d.online ? 'on' : ''}"></span>${esc(name)}`,
    `${can('tech') ? `<button id="act-inv">Refresh inventory</button><button id="act-reboot" class="danger">Reboot</button><button id="act-edit">Edit</button>` : ''}
     <a class="btn" href="/reports/device/${id}?days=30" target="_blank">Report</a>`,
    `<a href="#/devices">Devices</a> › <a href="#/clients/${d.client_id}">${esc(client_name)}</a>`) +
    `<div class="tabs">${tabs.map(([k, l]) => `<a href="#/devices/${id}/${k}" class="${tab === k ? 'active' : ''}">${l}</a>`).join('')}</div><div id="tab"></div>`;
  if (can('tech')) {
    $('#act-inv').onclick = async () => { await POST(`/api/devices/${id}/actions`, { action: 'inventory' }); await POST(`/api/devices/${id}/actions`, { action: 'security_scan' }); toast('Requested — refresh in a moment'); };
    $('#act-reboot').onclick = () => confirmDo(`Reboot ${name} now? Logged-in users will lose unsaved work.`, async () => { const r = await POST(`/api/devices/${id}/actions`, { action: 'reboot' }); showJob(r.job_id); return false; });
    $('#act-edit').onclick = () => {
      const root = modal('Edit device', `<label class="f"><span>Display name</span><input name="display_name" value="${esc(d.display_name)}" placeholder="${esc(d.hostname)}"></label>
      <div class="row"><label class="f grow"><span>Client</span><select name="client_id" data-num>${clientOpts(d.client_id)}</select></label>
      <label class="f"><span>Role (billing)</span><select name="role"><option ${d.role === 'workstation' ? 'selected' : ''}>workstation</option><option ${d.role === 'server' ? 'selected' : ''}>server</option></select></label></div>
      <label class="f"><span>Tags (comma separated)</span><input name="tags" value="${esc((d.tags || []).join(', '))}"></label>
      <label class="chk"><input type="checkbox" name="billable" ${d.billable ? 'checked' : ''}> Billable</label>
      <label class="chk"><input type="checkbox" name="maintenance" ${d.maintenance ? 'checked' : ''}> Maintenance mode (suppress alerts)</label>
      <label class="f"><span>Notes</span><textarea name="notes" style="min-height:80px">${esc(d.notes)}</textarea></label>
      ${can('admin') ? '<button class="danger sm" id="deldev">Delete device</button>' : ''}`,
      { onOk: async r => { const v = formVals(r); v.tags = v.tags.split(',').map(s => s.trim()).filter(Boolean); await PUT('/api/devices/' + id, v); toast('Saved'); router(); } });
      const dd = $('#deldev', root);
      if (dd) dd.onclick = () => confirmDo('Delete this device and its history? The agent will need to re-enroll.', async () => { await DEL('/api/devices/' + id); location.hash = '#/devices'; });
    };
  }
  const T = $('#tab');
  const views = {
    overview: () => {
      const m = d.last_metrics || {}, inv = d.inventory || {};
      T.innerHTML = `<div class="grid g2"><div class="card"><h3>Status</h3><div class="kv">
        <div>State</div><div>${d.online ? '<span class="sev-ok">online</span>' : `<span class="sev-critical">offline</span> since ${ago(d.last_seen)}`}</div>
        <div>Security</div><div>${sevBadge(security_state)}</div>
        <div>Logged-in user</div><div>${esc(m.logged_user || '—')}</div>
        <div>Uptime</div><div>${m.uptime_sec ? (m.uptime_sec / 86400).toFixed(1) + ' days' : '—'}</div>
        <div>Reboot required</div><div>${d.reboot_required ? '<span class="sev-warning">yes</span>' : 'no'}</div>
        <div>Public IP</div><div class="mono">${esc(d.remote_ip)}</div><div>Agent</div><div>${esc(d.agent_version)} · enrolled ${dt(d.first_seen)}${update_available ? ` · <span class="sev-warning">${esc(latest_agent)} available</span> ${can('tech') ? '<button class="sm" id="agentupd">Update agent</button>' : ''}` : ''}</div></div></div>
        <div class="card"><h3>Live resources</h3><div class="kv"><div>CPU</div><div>${bar(m.cpu)}</div><div>Memory</div><div>${bar(m.mem)} <span class="small muted">${((m.mem_total_mb || 0) / 1024).toFixed(1)} GB total</span></div>
        ${(m.disks || []).map(k => `<div>Disk ${esc(k.mount)}</div><div>${bar(k.percent)} <span class="small muted">${d1(k.used_gb)} / ${d1(k.total_gb)} GB</span></div>`).join('')}</div></div>
        <div class="card"><h3>Hardware</h3><div class="kv"><div>OS</div><div>${esc(d.os_version)} (${esc(d.arch)})</div>
        <div>Model</div><div>${esc(inv.vendor)} ${esc(inv.model)}</div><div>Serial</div><div class="mono">${esc(inv.serial || '—')}</div>
        <div>CPU</div><div>${esc(inv.cpu_model)} · ${inv.cpu_cores || '?'} threads</div><div>IP addresses</div><div class="mono small">${esc((inv.ips || []).join(', '))}</div>
        <div>MAC addresses</div><div class="mono small">${esc((inv.macs || []).join(', '))}</div>
        ${Object.entries(inv.extra || {}).filter(([, v]) => v).map(([k, v]) => `<div>${esc(k)}</div><div>${esc(v)}</div>`).join('')}</div></div>
        <div class="card"><h3>Notes</h3><div style="white-space:pre-wrap">${esc(d.notes || 'No notes.')}</div></div></div>`;
      const au = $('#agentupd'); if (au) au.onclick = async () => { try { const r = await POST(`/api/devices/${id}/actions`, { action: 'update_agent' }); showJob(r.job_id); } catch (e) { fail(e); } };
    },
    performance: async () => {
      T.innerHTML = `<div class="row" style="margin-bottom:10px">${['1h', '6h', '24h', '7d', '30d', '90d'].map(r => `<button class="sm rng" data-r="${r}">${r}</button>`).join('')}<span class="grow"></span><span id="upt" class="muted small"></span></div>
        <div class="card"><div id="ch"></div></div>`;
      const load = async r => {
        $$('.rng').forEach(b => b.classList.toggle('primary', b.dataset.r === r));
        const [m, u] = await Promise.all([GET(`/api/devices/${id}/metrics?range=${r}`), GET(`/api/devices/${id}/uptime?range=${r}`)]);
        $('#ch').innerHTML = lineChart(m.points, [{ i: 1, name: 'CPU %', color: '#3ba7ff' }, { i: 2, name: 'Memory %', color: '#b78bff' }, { i: 3, name: 'Fullest disk %', color: '#f5a524' }], { height: 260 });
        $('#upt').textContent = `Availability ${u.uptime_percent}% · ${u.events.length} up/down events`;
      };
      $$('.rng').forEach(b => (b.onclick = () => load(b.dataset.r)));
      await load('24h');
    },
    jobs: async () => {
      const jobs = await GET(`/api/jobs?device=${id}&limit=50`);
      T.innerHTML = `${can('tech') ? '<div class="row" style="margin-bottom:12px"><button class="primary" id="run">Run script</button><button id="inst">Install software</button></div>' : ''}
        <div class="tablewrap"><table><tr><th>#</th><th>Kind</th><th>Status</th><th>By</th><th>Created</th><th>Output</th></tr>
        ${jobs.map(j => `<tr class="click" data-job="${j.id}"><td class="mono">${j.id}</td><td>${esc(j.kind)}</td><td>${statusTxt(j.status)}</td><td class="small">${esc(j.created_by)}</td><td class="small muted">${ago(j.created)}</td><td class="mono small muted">${esc((j.output || j.error || '').slice(0, 90))}</td></tr>`).join('') || '<tr><td colspan="6" class="empty">No jobs yet</td></tr>'}</table></div>`;
      $$('[data-job]').forEach(r => (r.onclick = () => showJob(r.dataset.job)));
      const run = $('#run'); if (run) run.onclick = () => runScriptDialog([id]);
      const ins = $('#inst'); if (ins) ins.onclick = () => modal('Install software', `
        <label class="f"><span>Method</span><select name="manager">${d.os === 'windows' ? '<option>winget</option><option>choco</option><option value="url">MSI/EXE URL</option>' : d.os === 'darwin' ? '<option>brew</option><option value="url">.pkg URL</option>' : '<option>apt</option><option>dnf</option>'}</select></label>
        <label class="f"><span>Package id (e.g. Google.Chrome, 7zip.7zip) or download URL</span><input name="package"></label>
        <label class="f"><span>Silent arguments for EXE installers (optional)</span><input name="silent_args" placeholder="/S"></label>`,
        { okText: 'Install', onOk: async r => { const v = formVals(r); const args = v.manager === 'url' ? { url: v.package, silent_args: v.silent_args } : { manager: v.manager, package: v.package };
          const res = await POST('/api/jobs', { device_ids: [id], kind: 'install', args, timeout_sec: 3600 }); showJob(res.job_ids[0]); return false; } });
      every(5000, async () => { if (location.hash.endsWith('/jobs') && !$('#modal-root').innerHTML) views.jobs(); });
    },
    terminal: () => {
      if (!can('tech')) { T.innerHTML = '<div class="empty">Technician role required.</div>'; return; }
      T.innerHTML = `<div class="row" style="margin-bottom:10px"><select id="shell">${d.os === 'windows' ? '<option value="powershell">PowerShell</option><option value="cmd">cmd</option>' : '<option value="bash">bash</option><option value="sh">sh</option>'}</select>
        <button class="primary" id="tconn">Connect</button><button id="tdisc" disabled>Disconnect</button><span class="muted small">Commands run as SYSTEM/root. Every session is audited.</span></div>
        <div class="term"><pre id="tout">${d.online ? 'Press Connect to open a shell.' : 'Device is offline.'}</pre><div class="in"><span>›</span><input id="tin" placeholder="type a command and press Enter" disabled autocomplete="off" spellcheck="false"></div></div>`;
      let sock, hist = [], hi = 0;
      const out = $('#tout'), inp = $('#tin');
      const write = s => { out.textContent += s; if (out.textContent.length > 400000) out.textContent = out.textContent.slice(-300000); out.scrollTop = out.scrollHeight; };
      const disc = () => { if (sock) sock.close(); };
      state.cleanup.push(disc);
      $('#tconn').onclick = () => {
        out.textContent = '';
        const proto = location.protocol === 'https:' ? 'wss' : 'ws';
        sock = new WebSocket(`${proto}://${location.host}/api/devices/${id}/terminal?shell=${$('#shell').value}`);
        sock.onopen = () => { inp.disabled = false; inp.focus(); $('#tconn').disabled = true; $('#tdisc').disabled = false; };
        sock.onmessage = e => write(typeof e.data === 'string' ? e.data.replace(/\r\n/g, '\n') : '');
        sock.onclose = () => { write('\n[disconnected]\n'); inp.disabled = true; $('#tconn').disabled = false; $('#tdisc').disabled = true; };
      };
      $('#tdisc').onclick = disc;
      inp.onkeydown = e => {
        if (e.key === 'Enter') { const line = inp.value; hist.push(line); hi = hist.length; if (d.os === 'windows') write('› ' + line + '\n'); sock.send(line + '\n'); inp.value = ''; }
        else if (e.key === 'ArrowUp' && hi > 0) { inp.value = hist[--hi]; e.preventDefault(); }
        else if (e.key === 'ArrowDown') { hi = Math.min(hist.length, hi + 1); inp.value = hist[hi] || ''; e.preventDefault(); }
      };
    },
    remote: () => {
      const srv = location.origin;
      T.innerHTML = `<div class="grid g2">
        <div class="card"><h3>In-browser VNC</h3><p class="small">Opens a VNC session through the agent tunnel — nothing is exposed to the internet.
          First time on a device: click <b>Set up remote screen</b>. It installs a VNC server (TightVNC on Windows, x11vnc on Linux desktops), locks it to the tunnel, and prints a VNC password in the job output; enter that password when the viewer asks. Ubuntu may need one reboot the first time (the script says so). macOS: enable Screen Sharing with “VNC viewers may control screen with password”.</p>
          ${['windows', 'linux'].includes(d.os) && can('tech') ? '<button id="vncsetup" style="margin-right:8px">Set up remote screen</button>' : ''}
          <button class="primary" id="vnc" ${d.online && can('tech') ? '' : 'disabled'}>Open remote screen</button></div>
        <div class="card"><h3>RDP / SSH / any TCP port</h3><p class="small">Run this on your own PC (needs an API token from Settings › API tokens), then point your client at the printed local port.</p>
          <pre class="out">${d.os === 'windows' ? '&amp; "C:\\Program Files\\RMM Agent\\rmm-agent.exe" ' : 'rmm-agent '}connect -server ${esc(srv)} -token &lt;API_TOKEN&gt; -device ${id} -port ${d.os === 'windows' ? '3389 -launch' : '22 -local 127.0.0.1:2222'}</pre>
          ${d.os === 'windows' ? '' : '<p class="small muted"><b>Ubuntu 25.10+ / Wayland desktops</b> can\'t use the browser viewer: <b>Set up remote screen</b> turns on GNOME Desktop Sharing (RDP) and prints a username/password; connect with <code>-port 3389 -launch</code> instead of 22.</p><p class="small muted">For SSH: then in another terminal: <code>ssh -p 2222 &lt;user&gt;@127.0.0.1</code>. On a Windows PC run it as <code>&amp; "C:\\Program Files\\RMM Agent\\rmm-agent.exe" connect ...</code>, or download rmm-agent-windows-amd64.exe from /download/agent/.</p>'}
          <p class="small muted">Reach LAN gear behind this device by adding <code>-host 192.168.1.1 -port 443</code> (firewall/UTM web UI, printers, NAS).</p></div></div>`;
      const v = $('#vnc'); if (v) v.onclick = () => window.open(`/vnc.html?device=${id}&name=${encodeURIComponent(name)}`, '_blank', 'width=1280,height=800');
      const vs = $('#vncsetup'); if (vs) vs.onclick = async () => {
        const sc = (await GET('/api/scripts')).find(x => x.builtin && x.name.startsWith('Set up remote screen') && x.os === d.os);
        if (!sc) return toast('Setup script not found — update the server', true);
        const r = await POST('/api/jobs', { device_ids: [id], kind: 'script', script_id: sc.id, timeout_sec: 900 });
        showJob(r.job_ids[0]);
      };
    },
    patches: async () => {
      const list = await GET(`/api/patches?device=${id}&state=`);
      const pending = list.filter(p => p.state !== 'installed');
      T.innerHTML = `${can('tech') ? `<div class="row" style="margin-bottom:12px"><button id="pscan">Scan now</button><button class="primary" id="pinst">Install approved now</button><label class="chk"><input type="checkbox" id="preb"> reboot after</label><span class="muted small">Last scan ${ago(d.last_patch_scan)}</span></div>` : ''}
        ${patchTable(pending, false)}<h3 style="margin:22px 0 10px" class="muted small">RECENTLY INSTALLED</h3>${patchTable(list.filter(p => p.state === 'installed').slice(0, 50), false)}`;
      bindPatchTable(() => views.patches());
      const s = $('#pscan'); if (s) s.onclick = async () => { const r = await POST(`/api/devices/${id}/actions`, { action: 'patch_scan' }); showJob(r.job_id); };
      const i = $('#pinst'); if (i) i.onclick = async () => { const r = await POST('/api/patches/install', { device_ids: [id], reboot: $('#preb').checked }); r.job_ids.length ? showJob(r.job_ids[0]) : toast('No approved updates to install', true); };
    },
    security: () => {
      const prods = (d.security && d.security.products) || [];
      const ints = Object.values(d.integrations || {});
      T.innerHTML = `<div class="card"><h3>Detected on the device (agent hooks) · ${d.security ? 'checked ' + ago(d.security.collected) : 'not yet reported'}</h3>
        <div class="scrollx"><table><tr><th>Category</th><th>Product</th><th>Enabled</th><th>Up to date</th><th>Detail</th></tr>${prods.map(p => `<tr><td>${esc(p.category)}</td><td>${esc(p.name)}</td>
        <td>${p.enabled ? '<span class="sev-ok">yes</span>' : '<span class="sev-critical">no</span>'}</td><td>${p.up_to_date == null ? '—' : p.up_to_date ? '<span class="sev-ok">yes</span>' : '<span class="sev-warning">no</span>'}</td>
        <td class="small muted">${esc(p.detail)}</td></tr>`).join('') || '<tr><td colspan="5" class="muted">Nothing reported</td></tr>'}</table></div></div>
        <div class="card" style="margin-top:14px"><h3>From integrations (vendor APIs / webhooks)</h3><div class="scrollx"><table><tr><th>Provider</th><th>Category</th><th>Asset</th><th>Status</th><th>Detail</th><th>Last seen</th><th></th></tr>
        ${ints.map(a => `<tr><td>${esc(a.provider)}</td><td>${esc(a.category)}</td><td>${esc(a.name)}</td><td>${sevBadge(a.status)}</td><td class="small">${esc(a.detail)}</td><td class="small muted">${ago(a.last_seen)}</td>
          <td>${can('tech') && a.external_id ? `<button class="sm ia" data-int="${a.integration_id}" data-ext="${esc(a.external_id)}">Actions</button>` : ''}</td></tr>`).join('') || '<tr><td colspan="7" class="muted">No integration data matched to this device. Add integrations under Integrations.</td></tr>'}</table></div></div>`;
      $$('.ia').forEach(b => (b.onclick = () => integrationActionDialog(+b.dataset.int, b.dataset.ext)));
    },
    software: () => {
      const sw = (d.inventory && d.inventory.software) || [];
      T.innerHTML = `<div class="row" style="margin-bottom:10px"><input id="swq" placeholder="Filter ${sw.length} applications…" class="filter"></div><div class="tablewrap"><table id="swt"></table></div>`;
      const draw = () => { const q = $('#swq').value.toLowerCase(); $('#swt').innerHTML = '<tr><th>Name</th><th>Version</th><th>Publisher</th></tr>' + sw.filter(s => !q || (s.name + s.publisher).toLowerCase().includes(q)).slice(0, 1000).map(s => `<tr><td>${esc(s.name)}</td><td class="mono small">${esc(s.version)}</td><td class="small muted">${esc(s.publisher)}</td></tr>`).join(''); };
      $('#swq').oninput = draw; draw();
    },
    alerts: async () => { const a = await GET(`/api/alerts?device=${id}&status=all&limit=100`); T.innerHTML = alertTable(a); bindAlerts(() => views.alerts()); },
    tickets: async () => {
      const t = await GET(`/api/tickets?device=${id}&status=all`);
      T.innerHTML = `${can('tech') ? `<button class="primary" id="nt" style="margin-bottom:12px">New ticket for this device</button>` : ''}${ticketTable(t)}`;
      bindTickets(); const nt = $('#nt'); if (nt) nt.onclick = () => ticketForm({ device_id: id, client_id: d.client_id });
    },
  };
  await (views[tab] || views.overview)();
}

/* ---------------- alerts ---------------- */
function alertTable(list) {
  if (!list.length) return '<div class="card empty">No alerts.</div>';
  return `<div class="tablewrap"><table><tr><th>Severity</th><th>Alert</th><th>Device</th><th>Client</th><th>Status</th><th>Raised</th><th></th></tr>
  ${list.map(a => `<tr><td>${sevBadge(a.severity)}</td><td><b>${esc(a.title)}</b><div class="small muted">${esc(a.message)}</div></td>
    <td>${a.device_id ? `<a href="#/devices/${a.device_id}">${esc(a.hostname)}</a>` : '<span class="muted">—</span>'}</td><td class="small">${esc(a.client_name)}</td>
    <td>${statusTxt(a.status)}${a.ticket_id ? ` · <a href="#/tickets/${a.ticket_id}">#${a.ticket_id}</a>` : ''}</td><td class="small muted" title="${dt(a.created)}">${ago(a.created)}</td>
    <td style="white-space:nowrap">${can('tech') && a.status !== 'resolved' ? `${a.status === 'open' ? `<button class="sm" data-a="ack" data-id="${a.id}">Ack</button>` : ''}
      ${a.ticket_id ? '' : `<button class="sm" data-a="ticket" data-id="${a.id}">Ticket</button>`}<button class="sm" data-a="resolve" data-id="${a.id}">Resolve</button>` : ''}</td></tr>`).join('')}</table></div>`;
}
function bindAlerts(reload) {
  $$('[data-a]').forEach(b => (b.onclick = async () => {
    try { const r = await POST(`/api/alerts/${b.dataset.id}/${b.dataset.a}`); if (b.dataset.a === 'ticket' && r.ticket_id) location.hash = '#/tickets/' + r.ticket_id; else reload(); } catch (e) { fail(e); }
  }));
}
routes.alerts = async () => {
  const render = async () => {
    const st = $('#ast')?.value || 'open', cl = $('#acl')?.value || 0;
    const list = await GET(`/api/alerts?status=${st}&client=${cl}`);
    $('#alist').innerHTML = alertTable(list); bindAlerts(render);
  };
  main().innerHTML = header('Alerts', `<select id="ast"><option value="open">Open</option><option value="resolved">Resolved</option><option value="all">All</option></select>
    <select id="acl">${clientOpts(0, 'All clients')}</select><a class="btn" href="#/settings/alerts">Alert rules</a>`) + '<div id="alist"></div>';
  $('#ast').onchange = render; $('#acl').onchange = render;
  await render(); every(20000, () => render().catch(() => { }));
};

/* ---------------- tickets ---------------- */
function ticketTable(list) {
  if (!list.length) return '<div class="card empty">No tickets.</div>';
  return `<div class="tablewrap"><table><tr><th>#</th><th>Subject</th><th>Client</th><th>Priority</th><th>Status</th><th>Assignee</th><th>Due</th><th>Updated</th></tr>
  ${list.map(t => `<tr class="click" data-t="${t.id}"><td class="mono">${t.id}</td><td><b>${esc(t.subject)}</b><div class="small muted">${esc(t.source)}${t.device_name ? ' · ' + esc(t.device_name) : ''}${t.requester_email ? ' · ' + esc(t.requester_email) : ''}</div></td>
    <td class="small">${esc(t.client_name)}</td><td><span class="badge ${t.priority === 'urgent' ? 'crit' : t.priority === 'high' ? 'warn' : ''}">${esc(t.priority)}</span></td>
    <td>${statusTxt(t.status)}</td><td class="small">${esc(t.assignee_name || '—')}</td><td class="small ${t.overdue ? 'sev-critical' : 'muted'}">${t.status === 'resolved' || t.status === 'closed' ? '—' : ago(t.due_at).replace(' ago', ' overdue').replace('just now', 'now')}</td><td class="small muted">${ago(t.updated)}</td></tr>`).join('')}</table></div>`;
}
const bindTickets = () => $$('[data-t]').forEach(r => (r.onclick = () => (location.hash = '#/tickets/' + r.dataset.t)));
async function loadUsers() { if (!state.dir) { try { state.dir = await GET('/api/directory'); } catch { state.dir = []; } } return state.dir; }
async function ticketForm(pre = {}) {
  const users = await loadUsers();
  modal('New ticket', `<div class="row"><label class="f grow"><span>Client</span><select name="client_id" data-num>${clientOpts(pre.client_id)}</select></label>
    <label class="f"><span>Priority</span><select name="priority"><option>low</option><option selected>normal</option><option>high</option><option>urgent</option></select></label></div>
    <label class="f"><span>Subject</span><input name="subject"></label><label class="f"><span>Description</span><textarea name="body" style="font-family:inherit"></textarea></label>
    <div class="row"><label class="f grow"><span>Requester name</span><input name="requester_name"></label><label class="f grow"><span>Requester email</span><input name="requester_email"></label></div>
    ${users.length ? `<label class="f"><span>Assign to</span><select name="assignee_id" data-num><option value="0">— unassigned —</option>${users.map(u => `<option value="${u.id}">${esc(u.name || u.email)}</option>`).join('')}</select></label>` : ''}
    <input type="hidden" name="device_id" data-num value="${pre.device_id || 0}">`,
    { okText: 'Create', onOk: async r => { const res = await POST('/api/tickets', formVals(r)); location.hash = '#/tickets/' + res.id; } });
}
routes.tickets = async (id) => {
  if (id) return ticketDetail(id);
  const render = async () => {
    const st = $('#tst').value, cl = $('#tcl').value, q = $('#tq').value, mine = $('#tmine').checked ? state.me.id : 0;
    $('#tlist').innerHTML = ticketTable(await GET(`/api/tickets?status=${st}&client=${cl}&q=${encodeURIComponent(q)}&assignee=${mine}`)); bindTickets();
  };
  main().innerHTML = header('Tickets', `<input id="tq" placeholder="Search…"><select id="tst"><option value="open">Open</option><option value="waiting">Waiting</option><option value="resolved">Resolved/closed</option><option value="all">All</option></select>
    <select id="tcl">${clientOpts(0, 'All clients')}</select><label class="chk"><input type="checkbox" id="tmine"> Mine</label>${can('tech') ? '<button class="primary" id="tnew">New ticket</button>' : ''}`) + '<div id="tlist"></div>';
  ['tq', 'tst', 'tcl', 'tmine'].forEach(i => ($('#' + i).oninput = render));
  const n = $('#tnew'); if (n) n.onclick = () => ticketForm();
  await render();
};
async function ticketDetail(id) {
  const [{ ticket: t, comments, time }, users] = await Promise.all([GET('/api/tickets/' + id), loadUsers()]);
  const mins = time.reduce((a, x) => a + x.entry.minutes, 0);
  main().innerHTML = header(`#${t.id} ${esc(t.subject)}`, '', `<a href="#/tickets">Tickets</a> › ${esc(t.client_name)}`) + `
  <div class="grid tgrid">
    <div><div class="comment"><div class="meta">${esc(t.requester_name || t.source)} ${t.requester_email ? '&lt;' + esc(t.requester_email) + '&gt;' : ''} · ${dt(t.created)}</div><div class="cbody">${esc(t.body || '(no description)')}</div></div>
      ${comments.map(c => `<div class="comment ${c.internal ? 'internal' : ''}"><div class="meta">${esc(c.author)} · ${dt(c.created)}${c.internal ? ' · internal note' : ''}</div><div class="cbody">${esc(c.body)}</div></div>`).join('')}
      ${can('tech') ? `<div class="card" style="margin-top:14px"><textarea id="cbody" placeholder="Write a reply or note…" style="font-family:inherit;min-height:100px"></textarea>
        <div class="row" style="margin-top:8px"><label class="chk"><input type="checkbox" id="cint" checked> Internal note</label><span class="grow"></span>
        <button class="primary" id="csend">Add</button></div><div class="small muted">Uncheck “internal” to email the requester.</div></div>` : ''}</div>
    <div><div class="card"><h3>Details</h3>
      <label class="f"><span>Status</span><select id="tstatus" ${can('tech') ? '' : 'disabled'}>${['open', 'in_progress', 'waiting', 'resolved', 'closed'].map(s => `<option ${t.status === s ? 'selected' : ''} value="${s}">${s.replace('_', ' ')}</option>`).join('')}</select></label>
      <label class="f"><span>Priority</span><select id="tprio" ${can('tech') ? '' : 'disabled'}>${['low', 'normal', 'high', 'urgent'].map(s => `<option ${t.priority === s ? 'selected' : ''}>${s}</option>`).join('')}</select></label>
      ${users.length ? `<label class="f"><span>Assignee</span><select id="tass"><option value="0">— unassigned —</option>${users.map(u => `<option value="${u.id}" ${t.assignee_id === u.id ? 'selected' : ''}>${esc(u.name || u.email)}</option>`).join('')}</select></label>` : `<div class="kv small"><div>Assignee</div><div>${esc(t.assignee_name || '—')}</div></div>`}
      ${can('tech') && !users.length ? `<button class="sm" id="takeit">Assign to me</button>` : ''}
      <div class="kv small" style="margin-top:10px"><div>Device</div><div>${t.device_id ? `<a href="#/devices/${t.device_id}">${esc(t.device_name)}</a>` : '—'}</div>
      <div>Source</div><div>${esc(t.source)}${t.alert_id ? ' (alert #' + t.alert_id + ')' : ''}</div><div>Due</div><div class="${t.overdue ? 'sev-critical' : ''}">${dt(t.due_at)}</div></div></div>
      <div class="card" style="margin-top:14px"><h3>Time · ${(mins / 60).toFixed(2)} h</h3>
      ${time.map(x => `<div class="small">${x.entry.minutes} min ${x.entry.billable ? '' : '(non-billable)'} — ${esc(x.user)}<div class="muted">${esc(x.entry.note)}</div></div>`).join('') || '<div class="small muted">No time logged.</div>'}
      ${can('tech') ? `<div class="row" style="margin-top:10px"><input id="tmin" type="number" placeholder="min" style="width:80px"><input id="tnote" placeholder="what was done" class="grow"></div>
        <div class="row" style="margin-top:6px"><label class="chk"><input type="checkbox" id="tbill" checked> billable</label><span class="grow"></span><button class="sm" id="tadd">Log time</button></div>` : ''}</div></div></div>`;
  if (!can('tech')) return;
  const upd = async body => { try { await PUT('/api/tickets/' + id, body); toast('Updated'); ticketDetail(id); } catch (e) { fail(e); } };
  $('#tstatus').onchange = e => upd({ status: e.target.value });
  $('#tprio').onchange = e => upd({ priority: e.target.value });
  const ta = $('#tass'); if (ta) ta.onchange = e => upd({ assignee_id: +e.target.value });
  const tk = $('#takeit'); if (tk) tk.onclick = () => upd({ assignee_id: state.me.id });
  $('#csend').onclick = async () => { const body = $('#cbody').value.trim(); if (!body) return; await POST(`/api/tickets/${id}/comments`, { body, internal: $('#cint').checked }).catch(fail); ticketDetail(id); };
  $('#tadd').onclick = async () => { await POST(`/api/tickets/${id}/time`, { minutes: +$('#tmin').value, note: $('#tnote').value, billable: $('#tbill').checked }).then(() => ticketDetail(id)).catch(fail); };
}

/* ---------------- patching ---------------- */
function patchTable(list, showDevice = true) {
  if (!list.length) return '<div class="card empty">Nothing here.</div>';
  return `<div class="tablewrap"><table><tr>${showDevice ? '<th>Device</th>' : ''}<th>Update</th><th>Severity</th><th>Category</th><th>State</th><th>First seen</th><th></th></tr>
  ${list.map(p => `<tr>${showDevice ? `<td><a href="#/devices/${p.device_id}/patches">${esc(p.hostname)}</a><div class="small muted">${esc(p.client_name)}</div></td>` : ''}
    <td>${esc(p.title)}<div class="small muted mono">${esc(p.id)} · ${esc(p.source)}${p.size_mb ? ' · ' + p.size_mb + ' MB' : ''}</div>${p.error ? `<div class="small sev-critical">${esc(p.error)}</div>` : ''}</td>
    <td>${esc(p.severity || '—')}</td><td class="small">${esc(p.category)}</td><td>${statusTxt(p.state)}${p.manual ? ' <span class="pill">manual</span>' : ''}</td><td class="small muted">${ago(p.first_seen)}</td>
    <td style="white-space:nowrap">${can('tech') && p.state !== 'installed' ? `${p.state !== 'approved' ? `<button class="sm" data-ps="approved" data-d="${p.device_id}" data-p="${esc(p.id)}">Approve</button>` : ''}${p.state !== 'declined' ? `<button class="sm" data-ps="declined" data-d="${p.device_id}" data-p="${esc(p.id)}">Decline</button>` : `<button class="sm" data-ps="available" data-d="${p.device_id}" data-p="${esc(p.id)}">Reset</button>`}` : ''}</td></tr>`).join('')}</table></div>`;
}
function bindPatchTable(reload) {
  $$('[data-ps]').forEach(b => (b.onclick = async () => { await POST('/api/patches/state', { device_id: +b.dataset.d, patch_id: b.dataset.p, state: b.dataset.ps }).catch(fail); reload(); }));
}
routes.patches = async () => {
  const render = async () => {
    const st = $('#pst').value, cl = $('#pcl').value;
    const list = await GET(`/api/patches?client=${cl}&state=${st}`);
    // fleet roll-up by update id
    const by = {};
    list.forEach(p => { (by[p.id] = by[p.id] || { p, n: 0, states: {} }).n++; by[p.id].states[p.state] = (by[p.id].states[p.state] || 0) + 1; });
    const groups = Object.values(by).sort((a, b) => b.n - a.n);
    $('#plist').innerHTML = $('#pview').value === 'fleet' ? (groups.length ? `<div class="tablewrap"><table><tr><th>Update</th><th>Severity</th><th>Devices</th><th>States</th><th></th></tr>
      ${groups.map(g => `<tr><td>${esc(g.p.title)}<div class="small muted mono">${esc(g.p.id)} · ${esc(g.p.source)}</div></td><td>${esc(g.p.severity || '—')}</td><td>${g.n}</td>
      <td class="small">${Object.entries(g.states).map(([k, v]) => `${statusTxt(k)} ${v}`).join(' · ')}</td>
      <td>${can('tech') ? `<button class="sm" data-ps="approved" data-d="0" data-p="${esc(g.p.id)}">Approve all</button><button class="sm" data-ps="declined" data-d="0" data-p="${esc(g.p.id)}">Decline all</button>` : ''}</td></tr>`).join('')}</table></div>` : '<div class="card empty">No pending updates 🎉</div>') : patchTable(list);
    bindPatchTable(render);
  };
  main().innerHTML = header('Patch management', `<select id="pview"><option value="fleet">By update</option><option value="device">By device</option></select>
    <select id="pst"><option value="">Pending</option><option value="available">Needs approval</option><option value="approved">Approved</option><option value="failed">Failed</option><option value="declined">Declined</option><option value="installed">Installed</option></select>
    <select id="pcl">${clientOpts(0, 'All clients')}</select>${can('tech') ? '<button id="pscanall">Scan all now</button>' : ''}<a class="btn" href="/api/reports/patches.csv" target="_blank">Export</a><a class="btn" href="#/settings/patching">Policies</a>`) +
    `<p class="muted small">Policies auto-approve by severity and install on schedule. Approve/decline here to override a policy for specific updates. Installing now: open a device › Updates.</p><div id="plist"></div>`;
  ['pview', 'pst', 'pcl'].forEach(i => ($('#' + i).onchange = render));
  const sa = $('#pscanall'); if (sa) sa.onclick = async () => { const r = await POST('/api/patches/scan', { client_id: +$('#pcl').value }); toast(`Queued ${r.queued} scans`); };
  await render();
};

/* ---------------- scripts & jobs ---------------- */
routes.scripts = async () => {
  const [scripts, jobs] = await Promise.all([GET('/api/scripts'), GET('/api/jobs?limit=100')]);
  main().innerHTML = header('Scripts & jobs', can('tech') ? '<button class="primary" id="snew">New script</button><button id="srun">Run on a client</button>' : '') + `
    <div class="grid g2"><div><h3 class="muted small">SCRIPT LIBRARY</h3><div class="tablewrap"><table><tr><th>Name</th><th>OS</th><th>Shell</th><th></th></tr>
    ${scripts.map(s => `<tr><td><b>${esc(s.name)}</b><div class="small muted">${esc(s.category)}${s.builtin ? ' · built-in' : ''}</div>${s.description ? `<div class="small muted desc">${esc(s.description)}</div>` : ''}</td><td>${esc(s.os)}</td><td>${esc(s.shell)}</td>
      <td style="white-space:nowrap">${can('tech') ? `<button class="sm" data-se="${s.id}">Edit</button>` : ''}</td></tr>`).join('')}</table></div></div>
    <div><h3 class="muted small">RECENT JOBS</h3><div class="tablewrap"><table><tr><th>#</th><th>Device</th><th>Kind</th><th>Status</th><th>When</th></tr>
    ${jobs.map(j => `<tr class="click" data-job="${j.id}"><td class="mono">${j.id}</td><td><a href="#/devices/${j.device_id}" onclick="event.stopPropagation()">#${j.device_id}</a></td><td>${esc(j.kind)}</td><td>${statusTxt(j.status)}</td><td class="small muted">${ago(j.created)}</td></tr>`).join('') || '<tr><td class="muted" colspan="5">No jobs yet</td></tr>'}</table></div></div></div>`;
  $$('[data-job]').forEach(r => (r.onclick = () => showJob(r.dataset.job)));
  const edit = (s = { shell: 'powershell', os: 'windows', category: 'Custom' }) => {
    const root = modal(s.id ? 'Edit script' : 'New script', `<div class="row"><label class="f grow"><span>Name</span><input name="name" value="${esc(s.name)}"></label>
      <label class="f"><span>Category</span><input name="category" value="${esc(s.category)}"></label></div>
      <div class="row"><label class="f"><span>Shell</span><select name="shell">${['powershell', 'cmd', 'bash', 'sh', 'python'].map(x => `<option ${s.shell === x ? 'selected' : ''}>${x}</option>`).join('')}</select></label>
      <label class="f"><span>OS</span><select name="os">${['windows', 'linux', 'darwin', 'any'].map(x => `<option ${s.os === x ? 'selected' : ''}>${x}</option>`).join('')}</select></label>
      <label class="f grow"><span>Description</span><input name="description" value="${esc(s.description)}"></label></div>
      <label class="f"><span>Body</span><textarea name="body" spellcheck="false" style="min-height:260px">${esc(s.body)}</textarea></label>
      ${s.id ? '<button class="danger sm" id="sdel">Delete</button>' : ''}${s.builtin ? ' <span class="small muted">Saving a built-in creates your own copy of it.</span>' : ''}`,
      { wide: true, onOk: async r => { const v = formVals(r); s.id && !s.builtin ? await PUT('/api/scripts/' + s.id, v) : await POST('/api/scripts', v); toast('Saved'); router(); } });
    const del = $('#sdel', root); if (del) del.onclick = () => confirmDo('Delete this script?', async () => { await DEL('/api/scripts/' + s.id); router(); });
  };
  $$('[data-se]').forEach(b => (b.onclick = () => edit(scripts.find(s => s.id == b.dataset.se))));
  const n = $('#snew'); if (n) n.onclick = () => edit();
  const sr = $('#srun'); if (sr) sr.onclick = () => {
    const root = modal('Run a script on every device of a client', `<div class="row"><label class="f grow"><span>Client</span><select name="client_id" data-num>${clientOpts()}</select></label>
      <label class="f"><span>Only OS</span><select name="os"><option value="">any</option><option>windows</option><option>linux</option><option>darwin</option></select></label></div>
      <label class="f"><span>Script</span><select name="script_id" data-num>${scripts.map(s => `<option value="${s.id}">${esc(s.category)} › ${esc(s.name)} (${esc(s.os)})</option>`).join('')}</select></label>
      <p class="small muted">Offline devices receive the job when they reconnect (within 7 days).</p>`,
      { okText: 'Run', onOk: async r => { const v = formVals(r); const res = await POST('/api/jobs', v); toast(`Queued ${res.job_ids.length} jobs`); router(); } });
  };
};

/* ---------------- integrations ---------------- */
let providerCache = null;
async function providers() { return providerCache || (providerCache = await GET('/api/integrations/providers')); }
async function integrationActionDialog(intId, extId) {
  const [list, provs] = await Promise.all([GET('/api/integrations'), providers()]);
  const it = list.find(x => x.integration.id === intId); if (!it) return;
  const p = provs.find(x => x.key === it.integration.provider);
  if (!p || !(p.actions || []).length) return toast('This integration has no remote actions', true);
  modal(`${p.name} actions`, `<p class="small muted">Target: <code>${esc(extId)}</code></p>${p.actions.map(a => `<button class="primary" data-act="${esc(a.key)}" style="margin:4px">${esc(a.label)}</button>`).join('')}<div id="ares" class="small" style="margin-top:12px"></div>`);
  $$('[data-act]').forEach(b => (b.onclick = async () => { const r = await POST(`/api/integrations/${intId}/action`, { action: b.dataset.act, external_id: extId }).catch(fail); if (r) $('#ares').textContent = (r.ok ? '✓ ' : '✗ ') + r.message; }));
}
routes.integrations = async () => {
  const [list, provs] = await Promise.all([GET('/api/integrations'), providers()]);
  const cats = { antivirus: 'Antivirus / EDR', firewall: 'Firewall / UTM', backup: 'Backup' };
  main().innerHTML = header('Integrations', can('admin') ? '<button class="primary" id="inew">Add integration</button>' : '') + `
    <p class="muted small">Three ways in: <b>vendor APIs</b> (polled on a schedule), <b>agent hooks</b> (built in — the agent detects Defender, Windows Firewall, Security Center AV, ufw/firewalld, macOS firewall, Time Machine and known AV/backup services automatically), and <b>webhooks</b> any product can POST to. Assets are matched to devices by hostname.</p>
    ${list.length ? `<div class="tablewrap"><table><tr><th>Integration</th><th>Category</th><th>Scope</th><th>Assets</th><th>Health</th><th>Last sync</th><th></th></tr>
    ${list.map(({ integration: i, category, client_name, webhook_url }) => {
      const crit = i.assets.filter(a => a.status === 'critical').length, warn = i.assets.filter(a => a.status === 'warning').length, matched = i.assets.filter(a => a.device_id).length;
      return `<tr><td><b>${esc(i.name)}</b><div class="small muted">${esc(i.provider)}${i.enabled ? '' : ' · disabled'}</div>${webhook_url ? `<div class="small mono" style="word-break:break-all">${esc(webhook_url)}</div>` : ''}</td>
      <td>${esc(cats[category] || category)}</td><td class="small">${i.client_id ? esc(client_name) : 'all clients'}</td><td>${i.assets.length} <span class="small muted">(${matched} matched)</span></td>
      <td>${crit ? `<span class="badge crit">${crit} critical</span>` : ''}${warn ? `<span class="badge warn">${warn} warning</span>` : ''}${!crit && !warn && i.assets.length ? '<span class="badge ok">ok</span>' : ''}${i.last_error ? `<div class="small sev-critical">${esc(i.last_error)}</div>` : ''}</td>
      <td class="small muted">${ago(i.last_sync)}</td><td style="white-space:nowrap"><button class="sm" data-iv="${i.id}">Assets</button>${can('tech') && !webhook_url ? `<button class="sm" data-is="${i.id}">Sync</button>` : ''}${can('admin') ? `<button class="sm" data-ie="${i.id}">Edit</button>` : ''}</td></tr>`;
    }).join('')}</table></div>` : '<div class="card empty">No integrations yet. Agent hooks are already reporting on each device’s Security tab.</div>'}
    <h3 class="muted small" style="margin-top:24px">AVAILABLE CONNECTORS</h3><div class="grid g4">${provs.map(p => `<div class="card"><b>${esc(p.name)}</b><div class="small muted" style="margin:4px 0 8px">${esc(cats[p.category] || p.category)} · ${p.style === 'webhook' ? 'inbound webhook' : 'API'}</div><div class="small">${esc(p.description)}</div></div>`).join('')}</div>`;
  $$('[data-is]').forEach(b => (b.onclick = async () => { b.disabled = true; const r = await POST(`/api/integrations/${b.dataset.is}/sync`).catch(fail); r && (r.ok ? toast('Synced') : toast(r.error, true)); router(); }));
  $$('[data-iv]').forEach(b => (b.onclick = () => {
    const i = list.find(x => x.integration.id == b.dataset.iv).integration;
    modal(i.name + ' — assets', `<div class="tablewrap" style="max-height:60vh"><table><tr><th>Asset</th><th>Status</th><th>Detail</th><th>Device</th><th>Seen</th></tr>${i.assets.map(a => `<tr><td>${esc(a.name || a.hostname)}<div class="small muted mono">${esc(a.external_id)}</div></td><td>${sevBadge(a.status)}</td><td class="small">${esc(a.detail)}</td><td>${a.device_id ? `<a href="#/devices/${a.device_id}/security">#${a.device_id}</a>` : '<span class="muted small">unmatched</span>'}</td><td class="small muted">${ago(a.last_seen)}</td></tr>`).join('') || '<tr><td class="muted">No assets yet</td></tr>'}</table></div>`, { wide: true });
  }));
  const form = async (existing) => {
    const it = existing?.integration;
    const root = modal(it ? 'Edit integration' : 'Add integration', `<label class="f"><span>Connector</span><select id="prov" ${it ? 'disabled' : ''}>${provs.map(p => `<option value="${p.key}" ${it?.provider === p.key ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}</select></label>
      <div class="row"><label class="f grow"><span>Display name</span><input name="name" value="${esc(it?.name)}"></label><label class="f"><span>Scope</span><select name="client_id" data-num>${clientOpts(it?.client_id, 'All clients')}</select></label>
      <label class="f"><span>Sync every (min)</span><input name="sync_minutes" type="number" value="${it?.sync_minutes || 15}" style="width:90px"></label></div>
      <div id="pfields"></div><label class="chk"><input type="checkbox" name="enabled" ${!it || it.enabled ? 'checked' : ''}> Enabled</label>
      <div class="row" style="margin-top:10px">${it ? '<button class="sm" id="itest">Test connection</button><button class="sm danger" id="idel">Delete</button>' : ''}<span id="tres" class="small"></span></div>`,
      { wide: true, onOk: async r => {
        const v = formVals(r), cfg = {};
        $$('[data-cfg]', r).forEach(el => (cfg[el.dataset.cfg] = el.value));
        const body = { provider: $('#prov', r).value, name: v.name, client_id: v.client_id, enabled: v.enabled, sync_minutes: v.sync_minutes, config: cfg };
        it ? await PUT('/api/integrations/' + it.id, body) : await POST('/api/integrations', body);
        toast('Saved'); router();
      } });
    const draw = () => {
      const p = provs.find(x => x.key === $('#prov', root).value);
      $('#pfields', root).innerHTML = `<p class="small muted">${esc(p.description)} ${p.docs_url ? `<a href="${esc(p.docs_url)}" target="_blank" rel="noopener">API docs</a>` : ''}</p>` +
        p.fields.map(f => `<label class="f"><span>${esc(f.label)}${f.required ? ' *' : ''}</span><input data-cfg="${esc(f.key)}" type="${f.secret ? 'password' : 'text'}" placeholder="${esc(f.placeholder)}" value="${esc(it?.config?.[f.key])}">${f.help ? `<span class="small muted">${esc(f.help)}</span>` : ''}</label>`).join('') +
        (p.style === 'webhook' ? '<p class="small">After saving, the webhook URL appears in the list. POST JSON like <code>{"hostname":"PC-01","status":"critical","message":"Backup failed"}</code>.</p>' : '');
    };
    $('#prov', root).onchange = draw; draw();
    const t = $('#itest', root); if (t) t.onclick = async () => { $('#tres', root).textContent = 'Testing…'; const r = await POST(`/api/integrations/${it.id}/test`).catch(fail); if (r) $('#tres', root).textContent = (r.ok ? '✓ ' : '✗ ') + r.message; };
    const d = $('#idel', root); if (d) d.onclick = () => confirmDo('Delete this integration?', async () => { await DEL('/api/integrations/' + it.id); router(); });
  };
  $$('[data-ie]').forEach(b => (b.onclick = () => form(list.find(x => x.integration.id == b.dataset.ie))));
  const n = $('#inew'); if (n) n.onclick = () => form();
};

/* ---------------- billing ---------------- */
routes.billing = async () => {
  const month = new Date().toISOString().slice(0, 7);
  const [usage, invoices, plans] = await Promise.all([GET('/api/usage?month=' + month), GET('/api/invoices'), GET('/api/plans')]);
  main().innerHTML = header('Billing', can('admin') ? `<input type="month" id="gm" value="${new Date(Date.now() - 20 * 86400e3).toISOString().slice(0, 7)}"><button class="primary" id="gen">Generate invoices</button>` : '') + `
    <div class="grid g2"><div class="card"><h3>Usage this month (${month})</h3><div class="scrollx"><table><tr><th>Client</th><th>Plan</th><th>Workstations</th><th>Servers</th><th>Hours</th><th>Estimate</th></tr>
      ${usage.map(u => `<tr><td><a href="#/clients/${u.client_id}">${esc(u.client_name)}</a></td><td class="small">${esc(u.plan_name || '—')}</td><td>${u.peak_workstations}</td><td>${u.peak_servers}</td><td>${u.uninvoiced_hours}</td><td class="mono">${money(u.estimate)}</td></tr>`).join('') || '<tr><td class="muted">No clients</td></tr>'}</table></div>
      <p class="small muted">Device counts are the peak number of billable devices seen on any day in the month. Labor = billable ticket time not yet invoiced, minus hours included in the plan.</p></div>
    <div class="card"><h3>Plans</h3><div class="scrollx"><table><tr><th>Plan</th><th>Base</th><th>/ws</th><th>/server</th><th>/hour</th><th>Incl. h</th><th></th></tr>
      ${plans.map(p => `<tr><td>${esc(p.name)}</td><td>${money(p.base_monthly)}</td><td>${money(p.per_workstation)}</td><td>${money(p.per_server)}</td><td>${money(p.hourly_rate)}</td><td>${p.included_hours}</td><td>${can('admin') ? `<button class="sm" data-pe="${p.id}">Edit</button>` : ''}</td></tr>`).join('')}</table></div>
      ${can('admin') ? '<button class="sm" id="pnew" style="margin-top:10px">Add plan</button>' : ''}</div></div>
    <h3 class="muted small" style="margin-top:22px">INVOICES</h3>${invoices.length ? `<div class="tablewrap"><table><tr><th>Number</th><th>Client</th><th>Period</th><th>Total</th><th>Status</th><th>Via</th><th></th></tr>
    ${invoices.map(i => `<tr><td class="mono">${esc(i.number)}</td><td>${esc(i.client_name)}</td><td class="small">${esc(i.period_start)} → ${esc(i.period_end)}</td><td class="mono">${money(i.total)} ${esc(i.currency)}</td>
      <td>${statusTxt(i.status)}${i.error ? `<div class="small sev-critical">${esc(i.error)}</div>` : ''}</td><td class="small">${esc(i.provider)}${i.external_url ? ` · <a href="${esc(i.external_url)}" target="_blank" rel="noopener">link</a>` : ''}</td>
      <td style="white-space:nowrap"><a class="btn sm" href="/invoices/${i.id}" target="_blank">View</a>${can('admin') && i.status === 'draft' ? `<button class="sm primary" data-ia="send" data-id="${i.id}">Send</button>` : ''}
      ${can('admin') && i.status === 'sent' ? `<button class="sm" data-ia="mark-paid" data-id="${i.id}">Mark paid</button>` : ''}${can('admin') && ['draft', 'sent'].includes(i.status) ? `<button class="sm danger" data-ia="void" data-id="${i.id}">Void</button>` : ''}</td></tr>`).join('')}</table></div>` : '<div class="card empty">No invoices yet.</div>'}`;
  const g = $('#gen'); if (g) g.onclick = async () => { const r = await POST('/api/invoices/generate', { month: $('#gm').value }).catch(fail); if (r) { toast(`Created ${r.created.length} draft invoice(s)` + (r.skipped.length ? ` · skipped: ${r.skipped.join('; ')}` : '')); router(); } };
  $$('[data-ia]').forEach(b => (b.onclick = () => confirmDo(b.dataset.ia === 'send' ? 'Send this invoice to the client now (via their billing provider)?' : `${b.dataset.ia.replace('-', ' ')} this invoice?`, async () => { await POST(`/api/invoices/${b.dataset.id}/${b.dataset.ia}`); toast('Done'); router(); })));
  const pform = (p = {}) => modal(p.id ? 'Edit plan' : 'New plan', `<label class="f"><span>Name</span><input name="name" value="${esc(p.name)}"></label>
    <div class="grid g2" style="gap:0 12px">${[['base_monthly', 'Base per month'], ['per_workstation', 'Per workstation / month'], ['per_server', 'Per server / month'], ['hourly_rate', 'Hourly labor rate'], ['included_hours', 'Included labor hours']].map(([k, l]) => `<label class="f"><span>${l}</span><input name="${k}" type="number" step="0.01" value="${p[k] ?? 0}"></label>`).join('')}</div>
    <label class="f"><span>Description</span><input name="description" value="${esc(p.description)}"></label>${p.id ? '<button class="sm danger" id="pdel">Delete plan</button>' : ''}`,
    { onOk: async r => { const v = formVals(r); p.id ? await PUT('/api/plans/' + p.id, v) : await POST('/api/plans', v); router(); } });
  $$('[data-pe]').forEach(b => (b.onclick = () => { const root = pform(plans.find(p => p.id == b.dataset.pe)); const d = $('#pdel', root); if (d) d.onclick = () => DEL('/api/plans/' + b.dataset.pe).then(router).catch(fail); }));
  const pn = $('#pnew'); if (pn) pn.onclick = () => pform();
};

/* ---------------- reports ---------------- */
routes.reports = async () => {
  main().innerHTML = header('Reports', `<select id="rd"><option value="7">7 days</option><option value="30" selected>30 days</option><option value="90">90 days</option></select>`) + '<div id="rbody"><div class="empty">Crunching numbers…</div></div>';
  const render = async () => {
    const days = $('#rd').value, rows = await GET('/api/reports/summary?days=' + days);
    $('#rbody').innerHTML = `<div class="tablewrap"><table><tr><th>Client</th><th>Devices</th><th>Avg uptime</th><th>Alerts (crit)</th><th>Tickets in/out</th><th>Labor h</th><th>Updates inst./pend.</th><th>Security ok/issues</th><th></th></tr>
      ${rows.map(r => `<tr><td><b>${esc(r.client)}</b></td><td>${r.devices}</td><td>${r.avg_uptime}%</td><td>${r.alerts} (${r.critical_alerts})</td><td>${r.tickets_opened} / ${r.tickets_closed}</td><td>${r.labor_hours}</td>
        <td>${r.patches_installed} / ${r.patches_pending}</td><td>${r.security_ok} / <span class="${r.security_issues ? 'sev-warning' : ''}">${r.security_issues}</span></td>
        <td><a class="btn sm" target="_blank" href="/reports/client?client=${r.client_id}&days=${days}">Client report</a></td></tr>`).join('') || '<tr><td class="muted">No clients</td></tr>'}</table></div>
      <div class="grid g4" style="margin-top:16px">
        <div class="card"><h3>Device inventory</h3><p class="small">Hardware, OS, serials, security state.</p><a class="btn" href="/api/reports/devices.csv">Download CSV</a></div>
        <div class="card"><h3>Performance</h3><p class="small">Uptime, avg/peak CPU, memory and disk per device.</p><a class="btn" href="/api/reports/performance.csv?days=${days}">Download CSV</a></div>
        <div class="card"><h3>Patch compliance</h3><p class="small">Every update, its state and install date.</p><a class="btn" href="/api/reports/patches.csv">Download CSV</a></div>
        <div class="card"><h3>Per-device report</h3><p class="small">Open any device and click “Report” for a printable PDF-ready page.</p></div></div>`;
  };
  $('#rd').onchange = render; await render();
};

/* ---------------- settings ---------------- */
routes.settings = async (tab = 'general') => {
  const tabs = [['general', 'General'], ['notifications', 'Notifications'], ['chat', 'Live chat & AI'], ['payments', 'Payments'], ['alerts', 'Alert rules'], ['patching', 'Patch policies'], ['users', 'Users'], ['tokens', 'API tokens'], ['audit', 'Audit log'], ['account', 'My account']]
    .filter(([k]) => can('admin') || ['tokens', 'account', 'alerts', 'patching'].includes(k));
  main().innerHTML = header('Settings') + `<div class="tabs">${tabs.map(([k, l]) => `<a href="#/settings/${k}" class="${tab === k ? 'active' : ''}">${l}</a>`).join('')}</div><div id="st"></div>`;
  const S = $('#st');
  const settingsForm = async (fields, note = '') => {
    const s = await GET('/api/settings');
    S.innerHTML = `<div class="card" style="max-width:760px">${note}<form id="sf">${fields.map(([k, l, type = 'text', help = '']) => type === 'checkbox'
      ? `<label class="chk" style="display:flex;margin:12px 0"><input type="checkbox" name="${k}" ${s[k] ? 'checked' : ''}> ${l}</label>`
      : type === 'textarea' ? `<label class="f"><span>${l}</span><textarea name="${k}" style="font-family:inherit;min-height:110px">${esc(s[k])}</textarea>${help ? `<span class="small muted">${help}</span>` : ''}</label>`
      : `<label class="f"><span>${l}</span><input name="${k}" type="${type}" value="${esc(s[k])}" ${type === 'number' ? 'step="any"' : ''}>${help ? `<span class="small muted">${help}</span>` : ''}</label>`).join('')}
      <div class="row" style="margin-top:14px"><button class="primary">Save</button><span id="extra"></span></div></form></div>`;
    $('#sf').onsubmit = async e => { e.preventDefault(); await PUT('/api/settings', { ...s, ...formVals(e.target) }).then(() => toast('Saved')).catch(fail); };
  };
  const V = {
    general: () => settingsForm([['company_name', 'Company name'], ['public_url', 'Public server URL', 'text', 'e.g. https://rmm.yourmsp.com — used in agent install commands, webhooks and the portal'],
      ['metrics_interval_sec', 'Agent metrics interval (seconds)', 'number'], ['offline_after_sec', 'Mark offline after (seconds of silence)', 'number'], ['ticket_sla_hours', 'Default ticket SLA (hours, normal priority)', 'number'],
      ['auto_update_agents', 'Automatically update agents after a server upgrade (25 devices every 5 minutes)', 'checkbox']]),
    notifications: async () => {
      await settingsForm([['alert_emails', 'Alert email recipients', 'text', 'comma separated'], ['alert_webhook_url', 'Chat webhook URL', 'text', 'Slack, Discord, Teams workflow, ntfy… receives {"text": "..."}'],
        ['smtp_host', 'SMTP host'], ['smtp_port', 'SMTP port', 'number', '587 (STARTTLS) or 465 (TLS)'], ['smtp_user', 'SMTP username'], ['smtp_pass', 'SMTP password', 'password'], ['smtp_from', 'From address']]);
      $('#extra').innerHTML = '<button type="button" id="tn">Send test</button>';
      $('#tn').onclick = async () => { const r = await POST('/api/settings/test-notify').catch(fail); if (r) toast(`Email: ${r.email} · Webhook: ${r.webhook}`); };
    },
    chat: async () => {
      await settingsForm([['chat_enabled', 'Enable live chat on client portals', 'checkbox'],
        ['ai_enabled', 'Enable the AI assistant', 'checkbox'],
        ['anthropic_api_key', 'Anthropic API key', 'password', 'From console.anthropic.com › API keys. Usage is billed by Anthropic per message (Haiku costs a fraction of a cent per reply).'],
        ['ai_model', 'Model', 'text', 'claude-haiku-5-5 (fast, cheapest) or claude-sonnet-5-5 (smarter)'],
        ['ai_auto_after_sec', 'Hand chats to the AI if no technician replies within (seconds)', 'number', '0 = only when the client chooses the AI. Without AI, a ticket is created instead after this wait.'],
        ['ai_instructions', 'Business info for the AI', 'textarea', 'Hours, phone number, after-hours policy, things it should know. Example: “Open Mon–Fri 8–6 ET. Emergencies: call (555) 123-4567.”']],
        '<p class="small muted">Clients chat from their portal page (Clients › open a client › portal link). The AI never sees passwords, can\'t touch devices, and escalates to a ticket when it can\'t help or it smells a security incident.</p>');
      $('#extra').innerHTML = '<button type="button" id="tai">Test AI connection</button> <span id="taires" class="small"></span>';
      $('#tai').onclick = async () => { $('#taires').textContent = 'Testing…'; const r = await POST('/api/settings/test-ai').catch(fail); if (r) $('#taires').textContent = (r.ok ? '✓ ' : '✗ ') + r.message; };
    },
    payments: () => settingsForm([['currency', 'Currency (ISO code)', 'text', 'USD, CAD, EUR…'], ['tax_percent', 'Sales tax %', 'number'], ['invoice_due_days', 'Invoice due in (days)', 'number'],
      ['auto_invoice', 'Auto-generate draft invoices on the 1st of each month', 'checkbox'], ['auto_send_invoices', 'Also send them automatically', 'checkbox'],
      ['stripe_secret_key', 'Stripe secret key', 'password', 'sk_live_… or a restricted key with Customers + Invoices write'], ['stripe_webhook_secret', 'Stripe webhook signing secret', 'password', `Endpoint: ${location.origin}/hooks/stripe (events: invoice.paid, invoice.voided)`],
      ['paypal_client_id', 'PayPal REST client ID'], ['paypal_secret', 'PayPal REST secret', 'password'], ['paypal_sandbox', 'Use PayPal sandbox', 'checkbox']],
      '<p class="small muted">Invoices are created from usage, then pushed to Stripe (hosted invoice + card/ACH payment) or PayPal (Invoicing API). Payment status syncs every 30 minutes and instantly via the Stripe webhook.</p>'),
    alerts: async () => {
      const rules = await GET('/api/alert-rules');
      const M = { cpu: 'CPU % above', mem: 'Memory % above', disk: 'Disk % above', offline: 'Offline for (minutes)', av: 'Antivirus disabled/outdated', firewall: 'Firewall disabled', backup: 'Backup integration critical', integration: 'Any integration critical', patches: 'Security updates pending (days)' };
      S.innerHTML = `${can('admin') ? '<button class="primary" id="rnew" style="margin-bottom:12px">Add rule</button>' : ''}<div class="tablewrap"><table><tr><th>Rule</th><th>Condition</th><th>Scope</th><th>Severity</th><th>Actions</th><th></th></tr>
        ${rules.map(r => `<tr><td><b>${esc(r.name)}</b>${r.enabled ? '' : ' <span class="pill">disabled</span>'}</td><td class="small">${esc(M[r.metric])} ${['cpu', 'mem', 'disk', 'offline', 'patches'].includes(r.metric) ? r.threshold : ''}${['cpu', 'mem', 'disk'].includes(r.metric) ? ` for ${r.duration_min} min` : ''}</td>
          <td class="small">${r.client_id ? esc((state.clients.find(c => c.id === r.client_id) || {}).name) : 'all'}</td><td>${sevBadge(r.severity)}</td><td class="small">${r.notify ? 'notify ' : ''}${r.create_ticket ? 'ticket' : ''}</td>
          <td>${can('admin') ? `<button class="sm" data-re="${r.id}">Edit</button>` : ''}</td></tr>`).join('')}</table></div>`;
      const form = (r = { metric: 'cpu', threshold: 90, duration_min: 10, severity: 'warning', enabled: true, notify: true }) => {
        const root = modal(r.id ? 'Edit rule' : 'New rule', `<label class="f"><span>Name</span><input name="name" value="${esc(r.name)}"></label>
          <div class="row"><label class="f grow"><span>Condition</span><select name="metric">${Object.entries(M).map(([k, l]) => `<option value="${k}" ${r.metric === k ? 'selected' : ''}>${l}</option>`).join('')}</select></label>
          <label class="f"><span>Threshold</span><input name="threshold" type="number" value="${r.threshold}" style="width:90px"></label><label class="f"><span>For (min)</span><input name="duration_min" type="number" value="${r.duration_min}" style="width:80px"></label></div>
          <div class="row"><label class="f grow"><span>Scope</span><select name="client_id" data-num>${clientOpts(r.client_id, 'All clients')}</select></label>
          <label class="f"><span>Severity</span><select name="severity">${['info', 'warning', 'critical'].map(s => `<option ${r.severity === s ? 'selected' : ''}>${s}</option>`).join('')}</select></label></div>
          <label class="chk"><input type="checkbox" name="enabled" ${r.enabled ? 'checked' : ''}> Enabled</label><label class="chk"><input type="checkbox" name="notify" ${r.notify ? 'checked' : ''}> Email/chat notification</label>
          <label class="chk"><input type="checkbox" name="create_ticket" ${r.create_ticket ? 'checked' : ''}> Create ticket automatically</label>
          ${r.id ? '<div style="margin-top:12px"><button class="sm danger" id="rdel">Delete rule</button></div>' : ''}`,
          { onOk: async root => { const v = formVals(root); r.id ? await PUT('/api/alert-rules/' + r.id, v) : await POST('/api/alert-rules', v); V.alerts(); } });
        const d = $('#rdel', root); if (d) d.onclick = () => DEL('/api/alert-rules/' + r.id).then(() => { $('#modal-root').innerHTML = ''; V.alerts(); });
      };
      $$('[data-re]').forEach(b => (b.onclick = () => form(rules.find(r => r.id == b.dataset.re))));
      const n = $('#rnew'); if (n) n.onclick = () => form();
    },
    patching: async () => {
      const pols = await GET('/api/patch-policies');
      const days = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
      S.innerHTML = `<p class="small muted">A device uses its client's policy, or else the first “all clients” policy. At the scheduled hour, approved updates install (with optional reboot). Devices are also scanned daily.</p>
        ${can('admin') ? '<button class="primary" id="ppnew" style="margin-bottom:12px">Add policy</button>' : ''}<div class="tablewrap"><table><tr><th>Policy</th><th>Scope</th><th>Auto-approve</th><th>Schedule</th><th>Reboot</th><th>Last run</th><th></th></tr>
        ${pols.map(p => `<tr><td><b>${esc(p.name)}</b>${p.enabled ? '' : ' <span class="pill">disabled</span>'}</td><td class="small">${p.client_id ? esc((state.clients.find(c => c.id === p.client_id) || {}).name) : 'all clients'}</td>
          <td>${esc(p.auto_approve)}</td><td class="small">${days.filter((_, i) => p.days[i]).join(', ') || 'never'} at ${String(p.hour).padStart(2, '0')}:00</td><td>${p.reboot ? 'yes' : 'no'}</td><td class="small muted">${ago(p.last_run)}</td>
          <td>${can('admin') ? `<button class="sm" data-pp="${p.id}">Edit</button>` : ''}</td></tr>`).join('')}</table></div>`;
      const form = (p = { name: '', auto_approve: 'security', days: [false, false, false, true, false, false, false], hour: 2, enabled: true }) => {
        const root = modal(p.id ? 'Edit policy' : 'New policy', `<label class="f"><span>Name</span><input name="name" value="${esc(p.name)}"></label>
          <div class="row"><label class="f grow"><span>Scope</span><select name="client_id" data-num>${clientOpts(p.client_id, 'All clients')}</select></label>
          <label class="f"><span>Auto-approve</span><select name="auto_approve">${[['none', 'nothing (manual)'], ['critical', 'critical only'], ['security', 'security + critical'], ['all', 'everything']].map(([k, l]) => `<option value="${k}" ${p.auto_approve === k ? 'selected' : ''}>${l}</option>`).join('')}</select></label>
          <label class="f"><span>Hour (0-23)</span><input name="hour" type="number" min="0" max="23" value="${p.hour}" style="width:80px"></label></div>
          <div>${days.map((d, i) => `<label class="chk"><input type="checkbox" class="pday" ${p.days[i] ? 'checked' : ''}> ${d}</label>`).join('')}</div>
          <label class="chk" style="margin-top:10px"><input type="checkbox" name="reboot" ${p.reboot ? 'checked' : ''}> Reboot after installing</label><label class="chk"><input type="checkbox" name="enabled" ${p.enabled ? 'checked' : ''}> Enabled</label>
          ${p.id ? '<div style="margin-top:12px"><button class="sm danger" id="ppdel">Delete</button></div>' : ''}`,
          { onOk: async r => { const v = formVals(r); v.days = $$('.pday', r).map(c => c.checked); p.id ? await PUT('/api/patch-policies/' + p.id, v) : await POST('/api/patch-policies', v); V.patching(); } });
        const d = $('#ppdel', root); if (d) d.onclick = () => DEL('/api/patch-policies/' + p.id).then(() => { $('#modal-root').innerHTML = ''; V.patching(); });
      };
      $$('[data-pp]').forEach(b => (b.onclick = () => form(pols.find(p => p.id == b.dataset.pp))));
      const n = $('#ppnew'); if (n) n.onclick = () => form();
    },
    users: async () => {
      const users = state.users = await GET('/api/users');
      S.innerHTML = `<button class="primary" id="unew" style="margin-bottom:12px">Add user</button><div class="tablewrap"><table><tr><th>User</th><th>Role</th><th>Status</th><th></th></tr>
        ${users.map(u => `<tr><td><b>${esc(u.name)}</b><div class="small muted">${esc(u.email)}</div></td><td>${esc(u.role)}</td><td>${u.disabled ? '<span class="sev-critical">disabled</span>' : 'active'}</td>
        <td><button class="sm" data-ue="${u.id}">Edit</button></td></tr>`).join('')}</table></div>
        <p class="small muted">admin: everything · tech: devices, scripts, terminal, remote, tickets, patch approval · readonly: view only.</p>`;
      $('#unew').onclick = () => modal('Add user', `<label class="f"><span>Name</span><input name="name"></label><label class="f"><span>Email</span><input name="email" type="email"></label>
        <label class="f"><span>Role</span><select name="role"><option>tech</option><option>admin</option><option>readonly</option></select></label><label class="f"><span>Temporary password (10+)</span><input name="password" type="password"></label>`,
        { onOk: async r => { await POST('/api/users', formVals(r)); V.users(); } });
      $$('[data-ue]').forEach(b => (b.onclick = () => {
        const u = users.find(x => x.id == b.dataset.ue);
        const root = modal('Edit ' + u.email, `<label class="f"><span>Name</span><input name="name" value="${esc(u.name)}"></label>
          <label class="f"><span>Role</span><select name="role">${['admin', 'tech', 'readonly'].map(r => `<option ${u.role === r ? 'selected' : ''}>${r}</option>`).join('')}</select></label>
          <label class="chk"><input type="checkbox" name="disabled" ${u.disabled ? 'checked' : ''}> Disabled</label>
          <label class="f"><span>New password (leave empty to keep)</span><input name="password" type="password"></label>${u.id !== state.me.id ? '<button class="sm danger" id="udel">Delete user</button>' : ''}`,
          { onOk: async r => { const v = formVals(r); if (!v.password) delete v.password; await PUT('/api/users/' + u.id, v); V.users(); } });
        const d = $('#udel', root); if (d) d.onclick = () => confirmDo('Delete ' + u.email + '?', async () => { await DEL('/api/users/' + u.id); V.users(); });
      }));
    },
    tokens: async () => {
      const toks = await GET('/api/tokens');
      S.innerHTML = `<div class="card" style="max-width:760px"><p class="small">API tokens authenticate the <code>rmm-agent connect</code> tunnel client (RDP/SSH/VNC from your PC) and automation scripts. They carry your role.</p>
        ${can('tech') ? '<div class="row"><input id="tname" placeholder="Token name, e.g. Laptop RDP"><button class="primary" id="tcreate">Create token</button></div>' : ''}
        <table style="margin-top:12px"><tr><th>Name</th><th>Created</th><th></th></tr>${toks.map(t => `<tr><td>${esc(t.name)}</td><td class="small muted">${dt(t.created)}</td><td><button class="sm danger" data-td="${esc(t.id)}">Revoke</button></td></tr>`).join('') || '<tr><td class="muted">No tokens</td></tr>'}</table></div>`;
      const c = $('#tcreate'); if (c) c.onclick = async () => { const r = await POST('/api/tokens', { name: $('#tname').value }); modal('New API token', `<p>Copy it now — it won't be shown again.</p><pre class="out">${esc(r.token)}</pre>`); V.tokens(); };
      $$('[data-td]').forEach(b => (b.onclick = () => confirmDo('Revoke this token?', async () => { await DEL('/api/tokens/' + b.dataset.td); V.tokens(); })));
    },
    audit: async () => {
      const a = await GET('/api/audit?limit=500');
      S.innerHTML = `<div class="tablewrap"><table><tr><th>When</th><th>User</th><th>Action</th><th>Target</th><th>Detail</th><th>IP</th></tr>${a.map(x => `<tr><td class="small muted">${dt(x.ts)}</td><td class="small">${esc(x.user)}</td><td>${esc(x.action)}</td><td class="small">${esc(x.target)}</td><td class="small mono muted">${esc(x.detail)}</td><td class="small mono">${esc(x.ip)}</td></tr>`).join('')}</table></div>`;
    },
    account: () => {
      S.innerHTML = `<div class="card" style="max-width:480px;margin-bottom:14px"><h3>Mobile app</h3>${isStandalone() ? '<p class="small">✓ You\'re using the installed app.</p>' : `
        <p class="small"><b>iPhone / iPad:</b> open this site in <b>Safari</b> › tap <b>Share</b> › <b>Add to Home Screen</b>.</p>
        <p class="small"><b>Android:</b> open it in <b>Chrome</b> › menu <b>⋮</b> › <b>Install app</b> (or <b>Add to Home screen</b>).</p>
        ${installPrompt ? '<button class="primary" id="installapp2">Install on this device</button>' : ''}`}</div>
        <div class="card" style="max-width:480px"><h3>Change password</h3><form id="pw"><label class="f"><span>Current password</span><input name="current" type="password"></label>
        <label class="f"><span>New password (10+)</span><input name="new" type="password"></label><button class="primary">Update</button></form></div>`;
      const i2 = $('#installapp2'); if (i2) i2.onclick = installApp;
      $('#pw').onsubmit = async e => { e.preventDefault(); await POST('/api/me/password', formVals(e.target)).then(() => toast('Password changed')).catch(fail); };
    },
  };
  await (V[tab] || V.general)();
};


/* ---------------- live chat ---------------- */
routes.chats = async (id) => {
  main().innerHTML = header('Live chat', `<select id="cst"><option value="open">Open</option><option value="closed">Closed</option><option value="all">All</option></select>
    ${can('admin') ? '<a class="btn" href="#/settings/chat">Chat & AI settings</a>' : ''}`) +
    `<div class="grid chatgrid"><div id="clist" class="tablewrap"></div><div id="cpane"></div></div>`;
  let current = id ? +id : 0, lastId = 0;
  const loadList = async () => {
    const list = await GET('/api/chats?status=' + $('#cst').value);
    $('#clist').innerHTML = list.length ? `<table>${list.map(c => `<tr class="click" data-c="${c.id}" style="${c.id === current ? 'background:#1a2a3c' : ''}"><td>
      <div class="row" style="justify-content:space-between;flex-wrap:nowrap"><b>${esc(c.visitor_name)}</b>${c.waiting ? '<span class="badge crit">waiting</span>' : c.unread ? `<span class="badge warn">${c.unread}</span>` : ''}</div>
      <div class="small muted">${esc(c.client_name)} · ${c.mode === 'ai' ? '🤖 AI' : esc(c.assignee_name || 'unassigned')} · ${ago(c.updated)}</div>
      <div class="small" style="white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:290px">${esc(c.last_message)}</div></td></tr>`).join('')}</table>`
      : '<div class="empty">No chats. Clients start them from their portal page.</div>';
    $$('[data-c]').forEach(r => (r.onclick = () => { history.replaceState(null, '', '#/chats/' + r.dataset.c); open(+r.dataset.c); }));
  };
  const bubble = m => m.from === 'system' ? `<div class="small muted" style="text-align:center;margin:8px 0">${esc(m.body)}</div>`
    : `<div style="display:flex;justify-content:${m.from === 'visitor' ? 'flex-start' : 'flex-end'};margin:6px 0"><div class="comment" style="max-width:78%;margin:0;${m.from === 'ai' ? 'border-color:#3b3f6b' : m.from === 'staff' ? 'background:#173250' : ''}">
       <div class="meta">${esc(m.from === 'ai' ? '🤖 AI assistant' : m.author)} · ${new Date(m.created * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</div><div style="white-space:pre-wrap">${esc(m.body)}</div></div></div>`;
  const open = async cid => {
    current = cid; lastId = 0;
    const r = await GET(`/api/chats/${cid}`);
    const c = r.session;
    $('#cpane').innerHTML = `<div class="card"><div class="row" style="justify-content:space-between"><div><b>${esc(c.visitor_name)}</b> <span class="muted small">&lt;${esc(c.visitor_email)}&gt; · ${esc(c.client_name)}${c.computer ? ' · ' + esc(c.computer) : ''}${c.device_id ? ` · <a href="#/devices/${c.device_id}">device</a>` : ''}</span></div>
      <div class="row" id="cacts"></div></div>
      <div id="cmsgs" style="height:52vh;overflow:auto;margin-top:10px;padding-right:6px"></div>
      ${c.status === 'open' && can('tech') ? `<form id="cform" class="row" style="margin-top:10px;flex-wrap:nowrap"><input id="cin" class="grow" placeholder="Reply to ${esc(c.visitor_name)}… (Enter to send)" autocomplete="off"><button class="primary">Send</button></form>
        <div class="small muted" style="margin-top:4px">Replying takes the chat over from the AI. ${c.mode === 'ai' ? '<b>The AI assistant is currently answering.</b>' : ''}</div>` : ''}</div>`;
    const acts = $('#cacts');
    const btn = (label, act, cls = '') => `<button class="sm ${cls}" data-ca="${act}">${label}</button>`;
    acts.innerHTML = c.status === 'open'
      ? (c.mode === 'ai' ? btn('Take over', 'take') : btn('Hand to AI', 'ai')) + (c.ticket_id ? `<a class="btn sm" href="#/tickets/${c.ticket_id}">Ticket #${c.ticket_id}</a>` : btn('Create ticket', 'ticket')) + btn('Close', 'close', 'danger')
      : btn('Reopen', 'reopen') + (c.ticket_id ? `<a class="btn sm" href="#/tickets/${c.ticket_id}">Ticket #${c.ticket_id}</a>` : '');
    $$('[data-ca]', acts).forEach(b => (b.onclick = async () => { try { await POST(`/api/chats/${cid}/${b.dataset.ca}`); open(cid); loadList(); } catch (e) { fail(e); } }));
    $('#cmsgs').innerHTML = r.messages.map(bubble).join('');
    r.messages.forEach(m => (lastId = Math.max(lastId, m.id)));
    $('#cmsgs').scrollTop = 1e9;
    const f = $('#cform');
    if (f) { $('#cin').focus(); f.onsubmit = async e => { e.preventDefault(); const body = $('#cin').value.trim(); if (!body) return; $('#cin').value = '';
      try { await POST(`/api/chats/${cid}/messages`, { body }); if (c.mode === 'ai' || !c.assigned_user_id) return open(cid); poll(); } catch (x) { fail(x); } }; }
    loadList();
  };
  const poll = async () => {
    if (!current || !$('#cmsgs')) return;
    const r = await GET(`/api/chats/${current}?after=${lastId}`);
    if (r.messages.length) {
      const box = $('#cmsgs'), bottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 40;
      box.insertAdjacentHTML('beforeend', r.messages.map(bubble).join(''));
      r.messages.forEach(m => (lastId = Math.max(lastId, m.id)));
      if (bottom) box.scrollTop = 1e9;
      if (r.messages.some(m => m.from === 'system')) open(current);
    }
  };
  $('#cst').onchange = loadList;
  await loadList();
  if (current) await open(current); else $('#cpane').innerHTML = '<div class="card empty">Select a chat.</div>';
  every(2500, () => poll().catch(() => { }));
  every(6000, () => loadList().catch(() => { }));
};

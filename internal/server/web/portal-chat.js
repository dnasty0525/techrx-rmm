'use strict';
/* Client-portal live chat widget. Talks to /portal/{key}/chat/*. */
(function () {
  const root = document.getElementById('chat');
  if (!root) return;
  const key = root.dataset.key, base = '/portal/' + encodeURIComponent(key) + '/chat/';
  const store = { get: k => { try { return localStorage.getItem(k); } catch { return null; } },
                  set: (k, v) => { try { v == null ? localStorage.removeItem(k) : localStorage.setItem(k, v); } catch { } } };
  const tokKey = 'rmmchat:' + key;
  let token = store.get(tokKey), last = 0, timer = null, info = {};
  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };

  async function call(method, path, body) {
    const opt = { method, headers: {} };
    if (token) opt.headers['X-Chat-Token'] = token;
    if (body) { opt.headers['Content-Type'] = 'application/json'; opt.body = JSON.stringify(body); }
    const r = await fetch(base + path, opt);
    const data = await r.json().catch(() => ({}));
    if (!r.ok) { const e = new Error(data.error || r.statusText); e.status = r.status; throw e; }
    return data;
  }

  function startForm() {
    root.innerHTML = '';
    if (!info.chat_enabled) return;
    const h = el('h2', null, 'Live chat'); h.style.cssText = 'font-size:17px;margin:4px 0 4px';
    const st = el('span', 'pill' + (info.tech_online ? '' : ' off'), info.tech_online ? 'technician online' : 'technicians offline');
    h.appendChild(st); root.appendChild(h);
    if (!info.tech_online && info.ai_enabled) root.appendChild(el('p', 'sub', 'Our AI assistant can help right away, or leave a message for a technician.'));
    const f = el('form'); f.innerHTML = `<label>Your name</label><input name="name" required maxlength="100">
      <label>Email</label><input name="email" type="email" required maxlength="200">
      <label>Computer name (optional)</label><input name="computer" maxlength="100">
      <label>How can we help?</label><textarea name="message" required maxlength="4000" style="min-height:80px"></textarea>`;
    const row = el('div'); row.style.cssText = 'display:flex;gap:8px;flex-wrap:wrap';
    const bHuman = el('button', null, info.tech_online ? 'Chat with a technician' : 'Message a technician'); bHuman.type = 'submit'; bHuman.dataset.mode = 'human';
    row.appendChild(bHuman);
    if (info.ai_enabled) { const bAI = el('button', 'alt', 'Ask the AI assistant'); bAI.type = 'submit'; bAI.dataset.mode = 'ai'; row.appendChild(bAI); }
    f.appendChild(row);
    const err = el('div', 'err'); err.style.display = 'none'; f.appendChild(err);
    f.onsubmit = async e => {
      e.preventDefault();
      const fd = new FormData(f), mode = (e.submitter && e.submitter.dataset.mode) || 'human';
      try {
        const r = await call('POST', 'start', { name: fd.get('name'), email: fd.get('email'), computer: fd.get('computer'), message: fd.get('message'), mode });
        token = r.token; store.set(tokKey, token); last = 0; chatView();
      } catch (x) { err.textContent = x.message; err.style.display = ''; }
    };
    root.appendChild(f);
    root.appendChild(el('hr'));
  }

  let box, input, links, typing;
  function chatView() {
    root.innerHTML = '';
    const h = el('h2', null, 'Live chat'); h.style.cssText = 'font-size:17px;margin:4px 0 8px'; root.appendChild(h);
    box = el('div', 'box'); root.appendChild(box);
    typing = el('div', 'system', 'AI assistant is typing…'); typing.style.display = 'none';
    const row = el('form', 'row'); input = el('input'); input.placeholder = 'Type a message…'; input.maxLength = 4000;
    const send = el('button', null, 'Send'); send.type = 'submit'; row.append(input, send); root.appendChild(row);
    row.onsubmit = async e => {
      e.preventDefault(); const body = input.value.trim(); if (!body) return;
      input.value = '';
      try { await call('POST', 'send', { body }); poll(); } catch (x) { addSys(x.message); }
    };
    links = el('div', 'links'); root.appendChild(links);
    root.appendChild(el('hr'));
    poll(); clearInterval(timer); timer = setInterval(poll, 2500);
  }
  function addSys(t) { box.appendChild(el('div', 'm system', t)); box.scrollTop = box.scrollHeight; }
  function render(m) {
    if (m.from === 'system') return addSys(m.body);
    const d = el('div', 'm ' + m.from);
    if (m.from !== 'visitor') d.appendChild(el('div', 'who', m.from === 'ai' ? 'AI assistant' : (m.author || 'Technician')));
    d.appendChild(document.createTextNode(m.body));
    box.appendChild(d);
  }
  function action(label, act) {
    const a = el('a', null, label);
    a.onclick = async () => { try { await call('POST', 'action', { action: act }); if (act === 'close') { end(); } else poll(); } catch (x) { addSys(x.message); } };
    return a;
  }
  function end() { clearInterval(timer); store.set(tokKey, null); token = null; init(); }
  async function poll() {
    let r;
    try { r = await call('GET', 'poll?after=' + last); }
    catch (x) { if (x.status === 401) end(); return; }
    const atBottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 30;
    r.messages.forEach(m => { render(m); last = Math.max(last, m.id); });
    typing.style.display = r.ai_typing ? '' : 'none'; box.appendChild(typing);
    if (atBottom || r.messages.length) box.scrollTop = box.scrollHeight;
    links.innerHTML = '';
    if (r.status !== 'open') {
      links.appendChild(el('span', null, 'This chat has ended. '));
      const n = el('a', null, 'Start a new chat'); n.onclick = end; links.appendChild(n);
      input.disabled = true; clearInterval(timer); return;
    }
    if (r.mode === 'ai') links.appendChild(action('Talk to a technician', 'human'));
    else if (r.ai_enabled) links.appendChild(action('Ask the AI assistant instead', 'ai'));
    if (!r.ticket_id) links.appendChild(action('Turn this into a ticket', 'ticket'));
    links.appendChild(action('End chat', 'close'));
  }
  async function init() {
    try { info = await call('GET', 'status'); } catch { return; }
    if (token) {
      try { await call('GET', 'poll?after=0'); return chatView(); } catch { store.set(tokKey, null); token = null; }
    }
    startForm();
  }
  init();
})();

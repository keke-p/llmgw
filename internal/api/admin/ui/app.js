// llmgw admin UI — a small dependency-free SPA on top of /admin/api.
'use strict';

// ---------------------------------------------------------------- utilities

const state = { csrf: '', user: '', mode: '' };

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on') && typeof v === 'function') el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'checked') el.checked = !!v;
    else if (k === 'html') el.innerHTML = v; // only used with static strings
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c === undefined || c === null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}

class APIError extends Error {
  constructor(status, message, code) { super(message); this.status = status; this.code = code; }
}

async function api(method, path, body) {
  const opts = { method, headers: {}, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  if (method !== 'GET' && state.csrf) opts.headers['X-CSRF-Token'] = state.csrf;
  const res = await fetch('/admin/api' + path, opts);
  if (res.status === 204) return null;
  let data = null;
  const text = await res.text();
  try { data = text ? JSON.parse(text) : null; } catch { data = { error: { message: text } }; }
  if (!res.ok) {
    const msg = (data && data.error && data.error.message) || res.statusText;
    if (res.status === 401 && !path.startsWith('/login')) { showLogin(); }
    throw new APIError(res.status, msg, data && data.error && data.error.code);
  }
  return data;
}

function toast(msg, isErr) {
  const t = h('div', { class: 'toast' + (isErr ? ' err' : '') }, msg);
  document.getElementById('toasts').append(t);
  setTimeout(() => t.remove(), isErr ? 7000 : 3500);
}

async function guard(fn) {
  try { return await fn(); } catch (e) { toast(e.message || String(e), true); }
}

const fmtTime = (s) => s ? new Date(s).toLocaleString() : '—';
const fmtMs = (ms) => ms === null || ms === undefined ? '—' : (ms >= 1000 ? (ms / 1000).toFixed(ms % 1000 ? 1 : 0) + 's' : ms + 'ms');
const fmtDur = (ms) => ms === 0 ? '無制限' : fmtMs(ms);
const srcLabel = { global: '全体', provider: 'プロバイダ', alias: 'エイリアス' };

function badge(text, kind) { return h('span', { class: 'badge' + (kind ? ' ' + kind : '') }, text); }
function statusBadge(code) {
  return badge(code, code >= 500 ? 'err' : code >= 400 ? 'warn' : code === 499 ? 'warn' : 'ok');
}
function pretty(v) {
  if (v === null || v === undefined) return '(なし)';
  return typeof v === 'string' ? v : JSON.stringify(v, null, 2);
}
async function copy(text) {
  try { await navigator.clipboard.writeText(text); toast('コピーしました'); }
  catch { toast('コピーできませんでした', true); }
}
function field(label, input, hint) {
  return h('label', { class: 'field' }, h('span', {}, label), input, hint ? h('span', { class: 'muted small' }, hint) : null);
}
function intOrNull(v) { v = String(v ?? '').trim(); return v === '' ? null : parseInt(v, 10); }
function secToMs(v) { v = String(v ?? '').trim(); return v === '' ? null : Math.round(parseFloat(v) * 1000); }
function msToSec(ms) { return ms === null || ms === undefined ? '' : String(ms / 1000); }
function localInput(iso) {
  if (!iso) return '';
  const d = new Date(iso); const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}
function toISO(local) { return local ? new Date(local).toISOString().replace(/\.\d{3}Z$/, 'Z') : null; }

// modal returns a promise resolved with the value passed to close().
function modal(title, body, buttons, opts = {}) {
  return new Promise((resolve) => {
    const root = document.getElementById('modal-root');
    const close = (v) => { backdrop.remove(); document.removeEventListener('keydown', onKey); resolve(v); };
    const onKey = (e) => { if (e.key === 'Escape') close(undefined); };
    const footer = h('footer', {}, (buttons || [{ label: '閉じる', value: undefined }]).map((b) =>
      h('button', { class: b.class || '', onclick: async () => {
        if (b.action) { const r = await b.action(); if (r === false || r === undefined) return; close(r); }
        else close(b.value);
      } }, b.label)));
    const box = h('div', { class: 'modal' + (opts.wide ? ' wide' : '') },
      h('header', {}, h('span', {}, title), h('button', { class: 'link', onclick: () => close(undefined) }, '✕')),
      h('div', { class: 'body' }, body), footer);
    // Close only when both mousedown and mouseup happen on the backdrop itself.
    // Otherwise a text-selection drag that starts inside the dialog and ends
    // outside it would fire a click on the backdrop and discard the input.
    let downOnBackdrop = false;
    const backdrop = h('div', {
      class: 'modal-backdrop',
      onmousedown: (e) => { downOnBackdrop = e.target === backdrop; },
      onclick: (e) => { if (downOnBackdrop && e.target === backdrop) close(undefined); downOnBackdrop = false; },
    }, box);
    document.addEventListener('keydown', onKey);
    root.append(backdrop);
    const first = box.querySelector('input,select,textarea'); if (first) first.focus();
  });
}
async function confirmDialog(msg, okLabel = '実行', danger = true) {
  return modal('確認', h('p', {}, msg), [
    { label: 'キャンセル', value: false },
    { label: okLabel, value: true, class: danger ? 'danger' : 'primary' }]);
}

// --------------------------------------------------------------- routing

const routes = {};
function route(name, fn) { routes[name] = fn; }

async function render() {
  const [name, ...rest] = (location.hash.replace(/^#\/?/, '') || 'dashboard').split('/');
  const main = document.getElementById('main');
  const navName = name === 'ollama' ? 'providers' : name;
  document.querySelectorAll('#nav a').forEach((a) => a.classList.toggle('active', a.dataset.route === navName));
  const fn = routes[name] || routes.dashboard;
  ollamaPage = null;
  main.replaceChildren(h('p', { class: 'muted' }, '読み込み中…'));
  try {
    const view = await fn(...rest);
    main.replaceChildren(view);
  } catch (e) {
    if (e instanceof APIError && e.status === 401) return;
    main.replaceChildren(h('div', { class: 'panel err-text' }, 'エラー: ' + e.message));
  }
}

// --------------------------------------------------------------- passkeys

const passkeySupported = () => !!(window.PublicKeyCredential && navigator.credentials && window.isSecureContext);
function b64uEncode(buf) {
  const bytes = new Uint8Array(buf); let s = '';
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}
function b64uDecode(str) {
  const s = atob(str.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((str.length + 3) % 4));
  return Uint8Array.from(s, (c) => c.charCodeAt(0));
}
// passkeyError turns a WebAuthn DOMException into a message (null when the
// user simply cancelled).
function passkeyError(e) {
  if (e && e.name === 'NotAllowedError') return null;
  if (e && e.name === 'InvalidStateError') return 'このパスキーはすでに登録されています';
  if (e && e.name === 'SecurityError') return 'このアドレスではパスキーを使えません（HTTPS とドメイン名、または localhost が必要です）';
  return (e && e.message) || String(e);
}

async function passkeyLogin() {
  const { publicKey: o } = await api('POST', '/login/passkey/begin');
  const cred = await navigator.credentials.get({ publicKey: {
    challenge: b64uDecode(o.challenge), rpId: o.rpId, timeout: o.timeout, userVerification: o.userVerification,
    allowCredentials: o.allowCredentials.map((c) => ({ type: c.type, id: b64uDecode(c.id) })) } });
  const r = cred.response;
  return api('POST', '/login/passkey/finish', {
    id: b64uEncode(cred.rawId), client_data_json: b64uEncode(r.clientDataJSON),
    authenticator_data: b64uEncode(r.authenticatorData), signature: b64uEncode(r.signature),
    user_handle: r.userHandle ? b64uEncode(r.userHandle) : '' });
}

async function registerPasskey(name) {
  const { publicKey: o } = await api('POST', '/passkeys/register/begin');
  const cred = await navigator.credentials.create({ publicKey: {
    ...o, challenge: b64uDecode(o.challenge), user: { ...o.user, id: b64uDecode(o.user.id) },
    excludeCredentials: o.excludeCredentials.map((c) => ({ type: c.type, id: b64uDecode(c.id) })) } });
  const r = cred.response;
  const pk = r.getPublicKey ? r.getPublicKey() : null;
  if (!pk || !r.getAuthenticatorData) throw new Error('このブラウザはパスキーの登録に対応していません');
  return api('POST', '/passkeys/register/finish', { name, credential: {
    id: b64uEncode(cred.rawId), client_data_json: b64uEncode(r.clientDataJSON),
    authenticator_data: b64uEncode(r.getAuthenticatorData()), public_key: b64uEncode(pk),
    public_key_algorithm: r.getPublicKeyAlgorithm(), transports: r.getTransports ? r.getTransports() : [] } });
}

function passkeyPanel() {
  const panel = h('div', { class: 'panel' });
  const load = async () => {
    const res = await api('GET', '/passkeys');
    const name = h('input', { placeholder: '例: MacBook / iPhone', maxlength: 64, autocomplete: 'off' });
    const add = h('button', { disabled: !passkeySupported(), onclick: async () => {
      add.disabled = true;
      try {
        await registerPasskey(name.value.trim());
        toast('パスキーを登録しました'); await load();
      } catch (e) {
        const msg = passkeyError(e); if (msg) toast(msg, true);
      } finally { add.disabled = false; }
    } }, '+ パスキーを登録');
    const rows = res.data.map((p) => h('tr', {},
      h('td', {}, h('strong', {}, p.name), p.backup_eligible ? [' ', badge(p.backed_up ? '同期' : '同期可', 'ok')] : null),
      h('td', { class: 'small mono' }, p.rp_id),
      h('td', { class: 'small' }, fmtTime(p.created_at)),
      h('td', { class: 'small' }, fmtTime(p.last_used_at)),
      h('td', { class: 'actions' }, h('button', { class: 'small danger', onclick: async () => {
        if (await confirmDialog(`パスキー「${p.name}」を削除します。端末側のパスキーは残るので、不要なら端末の設定からも削除してください。`, '削除')) {
          await guard(() => api('DELETE', `/passkeys/${p.id}`)); await load();
        } } }, '削除'))));
    panel.replaceChildren(h('h2', { class: 'mt0' }, 'パスキー'),
      h('p', { class: 'muted small' }, 'パスキーを登録すると、ログイン画面の「パスキーでログイン」からパスワードなしでログインできます。',
        `パスキーはこのアドレスのホスト（${res.rp_id}）に結び付きます。HTTPS とドメイン名（または localhost）が必要です。`),
      passkeySupported() ? '' : h('p', { class: 'err-text small' }, 'このブラウザ（またはこのアドレス）ではパスキーを使えません。'),
      res.data.length ? h('table', {}, h('thead', {}, h('tr', {}, ['名前', 'RP ID', '登録', '最終使用', ''].map((t) => h('th', {}, t)))),
        h('tbody', {}, rows)) : h('p', { class: 'muted' }, '登録されたパスキーはありません。'),
      h('div', { class: 'row passkey-add mt12' }, field('名前（任意）', name), add));
  };
  guard(load);
  return panel;
}

// ------------------------------------------------------------------ login

function showLogin() {
  document.getElementById('nav').hidden = true;
  const user = h('input', { autocomplete: 'username' });
  const pass = h('input', { type: 'password', autocomplete: 'current-password' });
  const err = h('p', { class: 'err-text small' });
  const form = h('form', { class: 'panel login', onsubmit: async (e) => {
    e.preventDefault(); err.textContent = '';
    try {
      const s = await api('POST', '/login', { username: user.value, password: pass.value });
      setSession(s); render();
    } catch (ex) { err.textContent = ex.message; }
  } }, h('h1', {}, 'llmgw'), field('ユーザー名', user), field('パスワード', pass), err,
  h('button', { class: 'primary', type: 'submit' }, 'ログイン'),
  passkeySupported() ? h('button', { type: 'button', class: 'mt8', onclick: async () => {
    err.textContent = '';
    try { setSession(await passkeyLogin()); render(); }
    catch (ex) { const msg = passkeyError(ex); if (msg) err.textContent = msg; }
  } }, 'パスキーでログイン') : null);
  document.getElementById('main').replaceChildren(form);
  user.focus();
}

function setSession(s) {
  state.csrf = s.csrf_token || ''; state.user = s.username; state.mode = s.mode;
  document.getElementById('nav').hidden = false;
  document.getElementById('whoami').textContent = s.username;
  document.getElementById('logout').hidden = s.mode !== 'session';
}

// -------------------------------------------------------------- dashboard

route('dashboard', async () => {
  const [prov, errs] = await Promise.all([api('GET', '/providers'), api('GET', '/logs?status=error&limit=15')]);
  const cards = prov.data.map((p) => h('div', { class: 'card' },
    h('div', { class: 'title' }, h('span', {}, p.name),
      badge(p.enabled ? (p.health.status === 'ok' ? '稼働中' : p.health.status === 'error' ? 'エラー' : '未確認') : '無効',
        !p.enabled ? '' : p.health.status === 'ok' ? 'ok' : p.health.status === 'error' ? 'err' : '')),
    h('div', { class: 'muted small mono' }, p.base_url),
    h('dl', { class: 'kv' },
      h('dt', {}, '種別'), h('dd', {}, p.type),
      h('dt', {}, 'モデル数'), h('dd', {}, p.models.length),
      h('dt', {}, '最終確認'), h('dd', {}, fmtTime(p.health.checked_at)),
      p.health.error ? [h('dt', {}, 'エラー'), h('dd', { class: 'err-text small' }, p.health.error)] : null)));
  return h('div', {},
    h('h1', {}, 'ダッシュボード'),
    h('h2', {}, 'プロバイダ'),
    cards.length ? h('div', { class: 'cards' }, cards) : h('p', { class: 'muted' }, 'プロバイダが未登録です。', h('a', { href: '#/providers' }, '追加する')),
    h('h2', {}, '直近のエラー'),
    logTable(errs.data));
});

// ---------------------------------------------------------------- monitor

const livePhases = {
  starting: ['準備中', ''], queue_key: ['キューで待機中', 'warn'], queue_provider: ['キューで待機中', 'warn'],
  connecting: ['接続中', ''], waiting: ['応答待ち', 'warn'], prompt: ['プロンプト処理中', 'warn'],
  generating: ['生成中', 'ok'], finishing: ['終了処理中', ''],
};
const liveOutputKinds = { reasoning: '思考', content: '本文', tool_call: 'ツール呼び出し' };
const liveQueued = (r) => r.phase === 'queue_key' || r.phase === 'queue_provider';
const fmtSec = (ms) => { const s = Math.floor(ms / 1000); return s < 60 ? `${s}秒` : `${Math.floor(s / 60)}分${String(s % 60).padStart(2, '0')}秒`; };
const hiddenNote = '（このキーのログモードでは表示しません）';

// poll calls fn every second while el is on the page. It pauses in a hidden
// tab and stops when fn returns false.
function poll(el, fn) {
  const tick = async () => {
    if (!el.isConnected) return;
    if (!document.hidden && await fn() === false) return;
    setTimeout(tick, 1000);
  };
  setTimeout(tick, 1000);
}

// setText touches the DOM only on a change, so that selections and clicks
// survive the updates.
function setText(el, text, cls) {
  if (el.textContent !== text) el.textContent = text;
  if (cls !== undefined && el.className !== cls) el.className = cls;
}

function livePromptText(r) { return r.body_hidden ? hiddenNote : r.prompt || '（テキストなし）'; }

// liveProgressText says how far the current phase is.
function liveProgressText(r) {
  if (r.phase === 'waiting') return 'モデルの読み込みかプロンプト処理';
  if (r.phase === 'prompt' && r.prompt_progress) {
    const p = r.prompt_progress;
    return `${p.processed.toLocaleString()} / ${p.total.toLocaleString()} トークン（${p.total ? Math.floor((p.processed / p.total) * 100) : 0}%）`;
  }
  if (r.phase === 'generating') {
    return `約${r.tokens.toLocaleString()} トークン` + (r.tok_per_s ? `・${r.tok_per_s} tok/s` : '') +
      (r.undelivered_tokens ? `（未配信 ${r.undelivered_tokens.toLocaleString()}）` : '');
  }
  return '';
}

// liveTimers names the timeout that is running in each phase.
const liveTimers = {
  queue_key: ['キュー待ち', 'queue_timeout'], queue_provider: ['キュー待ち', 'queue_timeout'],
  connecting: ['接続待ち', 'connect_timeout'], waiting: ['最初のトークン待ち', 'ttft_timeout'],
  prompt: ['無通信', 'idle_timeout'], generating: ['無通信', 'idle_timeout'],
};

// liveLimit returns [text, class] for a running timeout.
function liveLimit(label, ms, limit, setting) {
  return [`${label} ${fmtSec(ms)} / ${limit ? '上限 ' + fmtSec(limit) : '上限なし'}（${setting}）`,
    limit > 0 && ms > limit / 2 ? 'small err-text' : 'small muted'];
}

// liveWait shows the timeout of the phase once it has been running a while.
function liveWait(r) {
  const t = liveTimers[r.phase];
  return t && r.silent_ms >= 5000 ? liveLimit(t[0], r.silent_ms, r.timeout_ms, t[1]) : ['', 'small muted'];
}

// liveTotal shows the limit on the whole request, which applies in every phase.
function liveTotal(r) {
  return r.max_duration_ms && r.run_ms >= 5000 && !liveQueued(r) && r.phase !== 'finishing'
    ? liveLimit('全体', r.run_ms, r.max_duration_ms, 'max_duration') : ['', 'small muted'];
}

// liveTable keeps one row per request and updates it in place.
// columns: [title, build() -> {nodes, update(r)}]
function liveTable(columns, empty) {
  const rows = new Map();
  const emptyRow = h('tr', {}, h('td', { colspan: columns.length, class: 'muted' }, empty));
  const tbody = h('tbody', {}, emptyRow);
  const el = h('table', { class: 'live' }, h('thead', {}, h('tr', {}, columns.map(([t]) => h('th', {}, t)))), tbody);
  el.update = (list) => {
    const ids = new Set(list.map((r) => r.id));
    for (const [id, row] of rows) if (!ids.has(id)) { row.tr.remove(); rows.delete(id); }
    list.forEach((r, i) => {
      let row = rows.get(r.id);
      if (!row) {
        const cells = columns.map(([, build]) => build());
        row = { cells, tr: h('tr', { class: 'clickable', onclick: () => showLive(r.id) }, cells.map((c) => h('td', {}, c.nodes))) };
        rows.set(r.id, row);
      }
      row.cells.forEach((c) => c.update(r));
      if (tbody.children[i] !== row.tr) tbody.insertBefore(row.tr, tbody.children[i] || null);
    });
    if (list.length) emptyRow.remove(); else tbody.append(emptyRow);
  };
  return el;
}

// liveCell is a cell of text lines: [class, text(r)] each.
const liveCell = (...lines) => () => {
  const els = lines.map(([cls]) => h('div', { class: cls }));
  return { nodes: els, update: (r) => lines.forEach(([, text], i) => setText(els[i], text(r))) };
};
const liveTargetCell = liveCell(['', (r) => r.provider || '—'], ['mono small', (r) => r.upstream_model],
  ['small muted', (r) => r.target > 1 ? `${r.target}番目のターゲット` : '']);
const liveClientCell = liveCell(['', (r) => r.key_name || '—'], ['mono small', (r) => r.alias], ['small muted', (r) => r.endpoint]);
const livePromptCell = liveCell(['small clamp', livePromptText], ['small muted', (r) =>
  !r.message_count ? '' : r.endpoint.includes('/embed') ? `入力 ${r.message_count} 件` : `メッセージ ${r.message_count} 件`]);
const liveOutputCell = () => {
  const kind = h('div', { class: 'small muted' }), text = h('div', {});
  // .tail shows the end of a text that does not fit.
  return { nodes: [kind, h('div', { class: 'small tail' }, text)], update: (r) => {
    setText(kind, liveOutputKinds[r.output_kind] || '');
    setText(text, r.body_hidden && r.output_kind ? hiddenNote : r.output);
  } };
};
const liveStateCell = () => {
  const phase = h('span', {}), progress = h('div', { class: 'small' }), wait = h('div', {}), total = h('div', {});
  return { nodes: [phase, progress, wait, total], update: (r) => {
    const [label, kind] = livePhases[r.phase] || [r.phase, ''];
    setText(phase, label, 'badge' + (kind ? ' ' + kind : ''));
    setText(progress, liveProgressText(r));
    setText(wait, ...liveWait(r));
    setText(total, ...liveTotal(r));
  } };
};

function liveProviderCard(p) {
  const full = p.max_concurrency > 0 && p.active >= p.max_concurrency;
  return h('div', { class: 'card' },
    h('div', { class: 'title' }, h('span', {}, p.name),
      !p.enabled ? badge('無効') : p.health_status === 'error' ? badge('エラー', 'err')
        : p.queued ? badge(`待ち ${p.queued}`, 'warn') : p.active ? badge('処理中', 'ok') : badge('空き')),
    h('dl', { class: 'kv' },
      h('dt', {}, '実行中'), h('dd', { class: full ? 'warn-strong' : '' }, `${p.active} / ${p.max_concurrency || '無制限'}`),
      h('dt', {}, 'キュー待ち'), h('dd', {}, String(p.queued))));
}

route('monitor', async () => {
  const cards = h('div', { class: 'cards' });
  const status = h('span', { class: 'small muted' });
  const running = liveTable([
    ['経過', liveCell(['nowrap', (r) => fmtSec(r.elapsed_ms)])],
    ['プロバイダ / モデル', liveTargetCell],
    ['キー / エイリアス', liveClientCell],
    ['プロンプト', livePromptCell],
    ['状態', liveStateCell],
    ['出力の末尾', liveOutputCell],
  ], '処理中のリクエストはありません');
  const queue = liveTable([
    ['順番', liveCell(['', (r) => String(r.queue_position)])],
    ['待ち時間', liveCell(['nowrap', (r) => fmtSec(r.phase_ms)], ['small muted nowrap', (r) => r.timeout_ms ? `上限 ${fmtSec(r.timeout_ms)}` : '上限なし'])],
    ['待っている枠', liveCell(['', (r) => r.phase === 'queue_key' ? `キー: ${r.key_name}` : `プロバイダ: ${r.provider}`],
      ['mono small', (r) => r.phase === 'queue_key' ? '' : r.upstream_model])],
    ['キー / エイリアス', liveClientCell],
    ['プロンプト', livePromptCell],
  ], 'キュー待ちはありません');
  const runningCount = h('span', {}), queueCount = h('span', {});
  const draw = (d) => {
    const waiting = d.requests.filter(liveQueued), active = d.requests.filter((r) => !liveQueued(r));
    const order = (r) => [r.phase === 'queue_key' ? 1 : 0, r.phase === 'queue_key' ? r.key_id : r.provider_id, r.queue_position];
    waiting.sort((a, b) => { const x = order(a), y = order(b); return x[0] - y[0] || x[1] - y[1] || x[2] - y[2]; });
    cards.replaceChildren(...d.providers.filter((p) => p.enabled || p.active || p.queued).map(liveProviderCard));
    running.update(active); queue.update(waiting);
    setText(runningCount, `処理中（${active.length}）`); setText(queueCount, `キュー待ち（${waiting.length}）`);
    setText(status, '1秒ごとに更新', 'small muted');
  };
  draw(await api('GET', '/live'));
  const root = h('div', {},
    h('h1', {}, 'モニター', h('span', { class: 'spacer' }), status),
    cards, h('h2', {}, runningCount), running, h('h2', {}, queueCount), queue,
    h('p', { class: 'small muted' }, '終わったリクエストは一覧から消えます。結果は', h('a', { href: '#/logs' }, 'ログ'), 'で確認できます。トークン数は受信した断片からの概算です。'));
  poll(root, async () => {
    try { draw(await api('GET', '/live')); } catch (e) { setText(status, '更新できません: ' + e.message, 'small err-text'); }
  });
  return root;
});

async function showLive(id) {
  const first = await guard(() => api('GET', `/live/${id}`));
  if (!first) return;
  const ended = h('p', { class: 'warn-text' });
  const info = h('dl', { class: 'kv' });
  const sections = [['reasoning', '思考'], ['content', '本文'], ['tool_calls', 'ツール呼び出し']].map(([key, title]) => {
    const pre = h('pre', {});
    return { key, pre, box: h('div', {}, h('h2', {}, title), pre) };
  });
  const none = h('p', { class: 'muted' }), cut = h('p', { class: 'warn-text' }, '出力が長いため、末尾だけを表示しています');
  const request = h('pre', {}, '読み込み中…');
  const values = new Map();
  const draw = (r) => {
    const [label] = livePhases[r.phase] || [r.phase];
    const kv = [
      ['状態', [label, r.queue_position ? `${r.queue_position}番目` : '', liveProgressText(r)].filter(Boolean).join('・')],
      ['タイムアウト', [liveWait(r)[0], liveTotal(r)[0]].filter(Boolean).join('、') || '—'],
      ['開始', fmtTime(r.started_at)], ['経過', fmtSec(r.elapsed_ms)],
      ['プロバイダ / モデル', r.provider ? `${r.provider} / ${r.upstream_model}` : '—'],
      ['キー / エイリアス', `${r.key_name || '—'} / ${r.alias}`],
      ['エンドポイント', `${r.endpoint}${r.stream ? '（ストリーム）' : ''}`],
      ['クライアント', `${r.client_ip || '—'}  ${r.user_agent || ''}`], ['セッションID', r.session_id || '—'],
    ];
    for (const [k, v] of kv) {
      if (!values.has(k)) { const dd = h('dd', {}); values.set(k, dd); info.append(h('dt', {}, k), dd); }
      setText(values.get(k), v);
    }
    for (const s of sections) {
      const follow = s.pre.scrollHeight - s.pre.scrollTop - s.pre.clientHeight < 20;
      s.box.hidden = !r[s.key];
      setText(s.pre, r[s.key]);
      if (follow) s.pre.scrollTop = s.pre.scrollHeight;
    }
    none.hidden = sections.some((s) => r[s.key]);
    setText(none, r.body_hidden ? hiddenNote : 'まだ出力はありません');
    cut.hidden = !r.output_truncated;
  };
  draw(first);
  ended.hidden = true;
  const root = h('div', {}, ended, info, cut, sections.map((s) => s.box), none, h('h2', {}, 'リクエスト'), request);
  if (first.body_hidden) request.textContent = hiddenNote;
  else api('GET', `/live/${id}/request`).then((d) => { request.textContent = pretty(d.request_body); }, (e) => { request.textContent = e.message; });
  poll(root, async () => {
    try { draw(await api('GET', `/live/${id}`)); } catch (e) {
      if (e.status !== 404) return true; // try again
      ended.textContent = 'このリクエストは終了しました。表示は最後に取得した時点のものです。結果はログで確認できます。';
      ended.hidden = false;
      return false;
    }
    return true;
  });
  await modal('処理中のリクエスト', root, null, { wide: true });
}

// ------------------------------------------------------------------- keys

route('keys', async () => {
  const [keys, aliases] = await Promise.all([api('GET', '/keys'), api('GET', '/aliases')]);
  const aliasNames = aliases.data.map((a) => a.name);
  const rows = keys.data.map((k) => h('tr', {},
    h('td', {}, h('strong', {}, k.name), k.imported ? [' ', badge('インポート')] : null),
    h('td', { class: 'mono' }, k.key_prefix),
    h('td', {}, k.status === 'active' ? (k.expired ? badge('期限切れ', 'warn') : badge('有効', 'ok')) : badge('無効', 'err'),
      k.previous_key_valid_until ? h('div', { class: 'small muted' }, '旧キー併用〜' + fmtTime(k.previous_key_valid_until)) : null),
    h('td', {}, k.allowed_aliases.length ? k.allowed_aliases.join(', ') : h('span', { class: 'muted' }, 'すべて')),
    h('td', {}, k.log_mode),
    h('td', { class: 'small' }, fmtTime(k.last_used_at)),
    h('td', { class: 'small' }, k.expires_at ? fmtTime(k.expires_at) : '—'),
    h('td', { class: 'actions' },
      h('button', { class: 'small', onclick: () => editKey(k, aliasNames) }, '編集'), ' ',
      h('button', { class: 'small', onclick: () => rotateKey(k) }, '再発行'), ' ',
      h('button', { class: 'small', onclick: () => guard(async () => {
        await api('POST', `/keys/${k.id}/${k.status === 'active' ? 'disable' : 'enable'}`); render(); }) },
      k.status === 'active' ? '無効化' : '有効化'), ' ',
      h('button', { class: 'small danger', onclick: async () => {
        if (await confirmDialog(`キー「${k.name}」を削除します。元に戻せません。`, '削除')) {
          await guard(() => api('DELETE', `/keys/${k.id}`)); render();
        } } }, '削除'))));
  return h('div', {},
    h('h1', {}, 'Virtual Key', h('span', { class: 'spacer' }), h('button', { class: 'primary', onclick: () => editKey(null, aliasNames) }, '+ キーを発行')),
    h('table', {}, h('thead', {}, h('tr', {}, ['名前', 'キー', '状態', '許可エイリアス', 'ログ', '最終使用', '期限', ''].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: 8, class: 'muted' }, 'キーがありません')))));
});

function aliasPicker(all, selected) {
  const set = new Set(selected);
  const extra = h('input', { placeholder: '一覧にない名前（カンマ区切り）', value: selected.filter((s) => !all.includes(s)).join(', ') });
  const boxes = all.map((n) => h('label', { class: 'check' }, h('input', { type: 'checkbox', value: n, checked: set.has(n) }), n));
  const el = h('div', {}, h('div', { class: 'row' }, boxes.length ? boxes : h('span', { class: 'muted small' }, 'エイリアス未登録')), h('div', { class: 'mt6' }, extra));
  el.getValue = () => [...boxes.filter((b) => b.firstChild.checked).map((b) => b.firstChild.value),
    ...extra.value.split(',').map((s) => s.trim()).filter(Boolean)];
  return el;
}

async function editKey(k, aliasNames) {
  const isNew = !k;
  k = k || { name: '', allowed_aliases: [], log_mode: 'full', rpm_limit: null, max_concurrency: null, expires_at: null, nonstream_keepalive: false };
  const name = h('input', { value: k.name });
  const picker = aliasPicker(aliasNames, k.allowed_aliases);
  const logMode = h('select', {}, ['full', 'metadata_only', 'none'].map((m) => h('option', { value: m, selected: k.log_mode === m ? 'selected' : null }, m)));
  const rpm = h('input', { type: 'number', min: 0, value: k.rpm_limit ?? '' });
  const conc = h('input', { type: 'number', min: 0, value: k.max_concurrency ?? '' });
  const exp = h('input', { type: 'datetime-local', value: localInput(k.expires_at) });
  const nsk = h('input', { type: 'checkbox', checked: k.nonstream_keepalive });
  const body = h('div', {},
    field('名前（用途メモ）', name),
    field('許可エイリアス（未選択なら全許可）', picker),
    h('div', { class: 'grid2' },
      field('ログモード', logMode, 'full=本文も保存 / metadata_only / none=記録しない'),
      field('有効期限', exp, '空欄で無期限'),
      field('RPM上限', rpm, '空欄で無制限'),
      field('同時実行上限', conc, '空欄で無制限')),
    h('label', { class: 'check' }, nsk, '非ストリーミング応答で keepalive（空白）を送る'));
  const payload = () => ({ name: name.value, allowed_aliases: picker.getValue(), log_mode: logMode.value,
    rpm_limit: intOrNull(rpm.value), max_concurrency: intOrNull(conc.value), expires_at: toISO(exp.value),
    nonstream_keepalive: nsk.checked });
  const res = await modal(isNew ? 'キーを発行' : 'キーを編集', body, [
    { label: 'キャンセル' },
    { label: isNew ? '発行' : '保存', class: 'primary', action: async () => guard(async () =>
      isNew ? api('POST', '/keys', payload()) : api('PATCH', `/keys/${k.id}`, payload())) || false }]);
  if (res && res.key) await showPlainKey(res.key);
  if (res) render();
}

async function showPlainKey(key) {
  const input = h('input', { value: key, readonly: true, class: 'mono wfull' });
  await modal('キーを控えてください', h('div', {},
    h('p', {}, 'このキーは今だけ表示されます。閉じると二度と確認できません。'),
    h('div', { class: 'row' }, h('div', { class: 'grow' }, input), h('button', { onclick: () => copy(key) }, 'コピー'))),
  [{ label: '控えました', class: 'primary' }]);
}

async function rotateKey(k) {
  const grace = h('input', { type: 'number', min: 0, max: 10080, value: 0 });
  const res = await modal(`「${k.name}」を再発行`, h('div', {},
    h('p', {}, '名前・権限・設定はそのままに新しいキーへ差し替えます。'),
    field('旧キーの猶予（分）', grace, '0 なら旧キーは即時無効')),
  [{ label: 'キャンセル' }, { label: '再発行', class: 'primary', action: () =>
    guard(() => api('POST', `/keys/${k.id}/rotate`, { grace_minutes: intOrNull(grace.value) || 0 })) || false }]);
  if (res && res.key) { await showPlainKey(res.key); render(); }
}

// -------------------------------------------------------------- providers

const timeoutFields = [
  ['connect_timeout_ms', '接続', 'connect_timeout'], ['queue_timeout_ms', 'キュー待ち', 'queue_timeout'],
  ['ttft_timeout_ms', '初回トークン(TTFT)', 'ttft_timeout'], ['idle_timeout_ms', '無通信', 'idle_timeout'],
  ['max_duration_ms', '全体上限', 'max_duration']];

route('providers', async () => {
  const prov = await api('GET', '/providers');
  const rows = prov.data.map((p) => h('tr', {},
    h('td', {}, h('strong', {}, p.name), p.enabled ? null : [' ', badge('無効')]),
    h('td', {}, p.type),
    h('td', { class: 'mono small' }, p.base_url),
    h('td', {}, badge(p.health.status === 'ok' ? 'OK' : p.health.status === 'error' ? 'エラー' : '未確認',
      p.health.status === 'ok' ? 'ok' : p.health.status === 'error' ? 'err' : ''),
    p.health.error ? h('div', { class: 'small err-text' }, p.health.error) : null),
    h('td', {}, p.supports_anthropic ? badge('対応', 'ok') : h('span', { class: 'muted' }, '—')),
    h('td', {}, p.models.length),
    h('td', { class: 'small' }, p.aliases.join(', ') || '—'),
    h('td', { class: 'actions' },
      p.type === 'ollama' ? [h('a', { class: 'btn small', href: `#/ollama/${p.id}` }, 'モデル管理'), ' '] : null,
      h('button', { class: 'small', onclick: () => testProvider(p) }, '疎通確認'), ' ',
      h('button', { class: 'small', onclick: () => editProvider(p) }, '編集'), ' ',
      h('button', { class: 'small danger', onclick: async () => {
        if (await confirmDialog(`プロバイダ「${p.name}」を削除します。`, '削除')) { await guard(() => api('DELETE', `/providers/${p.id}`)); render(); }
      } }, '削除'))));
  return h('div', {},
    h('h1', {}, 'プロバイダ', h('span', { class: 'spacer' }), h('button', { class: 'primary', onclick: () => editProvider(null) }, '+ プロバイダを追加')),
    h('table', {}, h('thead', {}, h('tr', {}, ['名前', '種別', 'ベースURL', '状態', 'Anthropic互換', 'モデル', '使用エイリアス', ''].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: 8, class: 'muted' }, 'プロバイダがありません')))));
});

function timeoutInputs(obj, effective, unit) {
  const inputs = {};
  const els = timeoutFields.map(([key, label, ekey]) => {
    const eff = effective && effective[ekey];
    const inp = h('input', { type: 'number', min: 0, step: 'any', value: msToSec(obj[key]),
      placeholder: eff ? `継承: ${fmtDur(eff.ms)}（${srcLabel[eff.source] || eff.source}）` : '継承' });
    const warn = h('div', { class: 'warn-text' });
    const check = () => { warn.textContent = inp.value.trim() === '0' && key !== 'max_duration_ms' ? '0 は無制限（非推奨）' : ''; };
    inp.addEventListener('input', check); check();
    inputs[key] = inp;
    return field(`${label}（秒）`, h('div', {}, inp, warn));
  });
  return { el: h('div', { class: 'grid2' }, els), values: () => Object.fromEntries(Object.entries(inputs).map(([k, i]) => [k, secToMs(i.value)])), unit };
}

async function editProvider(p) {
  const isNew = !p;
  p = p || { name: '', type: 'ollama', base_url: 'http://localhost:11434', enabled: true, supports_anthropic: false, max_concurrency: null, has_api_key: false };
  const name = h('input', { value: p.name });
  const type = h('select', {}, [['ollama', 'Ollama'], ['openai_compatible', 'OpenAI互換 (LM Studio / llama.cpp / vLLM…)']]
    .map(([v, l]) => h('option', { value: v, selected: p.type === v ? 'selected' : null }, l)));
  const url = h('input', { value: p.base_url, class: 'mono' });
  const key = h('input', { type: 'password', autocomplete: 'off', placeholder: p.has_api_key ? '設定済み（変更する場合のみ入力）' : '任意' });
  const clearKey = h('input', { type: 'checkbox' });
  const anth = h('input', { type: 'checkbox', checked: p.supports_anthropic });
  const maxTok = h('input', { type: 'checkbox', checked: p.use_max_tokens });
  const fillReason = h('input', { type: 'checkbox', checked: p.fill_reasoning_content });
  const promptProg = h('input', { type: 'checkbox', checked: p.prompt_progress });
  const oaBox = h('div', { class: 'mv8' },
    h('label', { class: 'check' }, maxTok, '出力上限を max_tokens で送る',
      h('span', { class: 'muted small' }, '（max_completion_tokens を受け付けない上流向け）')),
    h('label', { class: 'check' }, fillReason, '欠けた reasoning_content を空文字で補う',
      h('span', { class: 'muted small' }, '（ツール使用時に過去の思考を必須とする DeepSeek 向け）')),
    h('label', { class: 'check' }, promptProg, 'llama.cpp の進捗通知を使う（return_progress）',
      h('span', { class: 'muted small' }, '（長いプロンプトの処理中に TTFT で切らない。llama.cpp 専用）')));
  const syncType = () => { oaBox.hidden = type.value !== 'openai_compatible'; };
  type.addEventListener('change', syncType); syncType();
  const enabled = h('input', { type: 'checkbox', checked: p.enabled });
  const conc = h('input', { type: 'number', min: 0, value: p.max_concurrency ?? '' });
  const to = timeoutInputs(p, p.effective);
  const body = h('div', {},
    h('div', { class: 'grid2' }, field('名前', name), field('種別', type)),
    field('ベースURL', url, 'Ollama: http://host:11434 / OpenAI互換: http://host:1234/v1（パス省略時は /v1）'),
    field('APIキー（暗号化して保存）', key),
    p.has_api_key ? h('label', { class: 'check' }, clearKey, '保存済みのAPIキーを削除') : null,
    h('div', { class: 'row mv8' },
      h('label', { class: 'check' }, enabled, '有効'),
      h('label', { class: 'check' }, anth, 'Anthropic互換（/v1/messages）をパススルー',
        isNew ? h('span', { class: 'muted small' }, '（未チェックなら追加時に自動判定）') : null)),
    oaBox,
    field('同時実行上限', conc, '空欄で無制限'),
    h('h2', {}, 'タイムアウト（空欄は全体設定を継承）'), to.el);
  const payload = () => {
    const o = { name: name.value, type: type.value, base_url: url.value, enabled: enabled.checked,
      max_concurrency: intOrNull(conc.value), use_max_tokens: maxTok.checked, fill_reasoning_content: fillReason.checked, prompt_progress: promptProg.checked, ...to.values() };
    if (!isNew || anth.checked) o.supports_anthropic = anth.checked;
    if (key.value) o.api_key = key.value; else if (clearKey.checked) o.api_key = null;
    return o;
  };
  const res = await modal(isNew ? 'プロバイダを追加' : 'プロバイダを編集', body, [
    { label: 'キャンセル' },
    { label: '保存', class: 'primary', action: () => guard(() =>
      isNew ? api('POST', '/providers', payload()) : api('PATCH', `/providers/${p.id}`, payload())) || false }], { wide: true });
  if (res) {
    if (res.check) toast(res.check.ok ? `接続OK（モデル ${res.check.models.length} 件）` : '接続失敗: ' + res.check.error, !res.check.ok);
    render();
  }
}

async function testProvider(p) {
  const res = await guard(() => api('POST', `/providers/${p.id}/test`));
  if (!res) return;
  const c = res.check;
  const detected = c.anthropic_detected;
  const applyBtn = detected !== null && detected !== undefined && detected !== p.supports_anthropic
    ? h('button', { onclick: async () => { await guard(() => api('POST', `/providers/${p.id}/test`, { apply_anthropic: true })); toast('反映しました'); render(); } },
      `Anthropic互換を「${detected ? '対応' : '非対応'}」に変更`) : null;
  await modal(`疎通確認: ${p.name}`, h('div', {},
    h('dl', { class: 'kv' },
      h('dt', {}, '結果'), h('dd', {}, c.ok ? badge('OK', 'ok') : badge('失敗', 'err')),
      h('dt', {}, '所要時間'), h('dd', {}, fmtMs(c.latency_ms)),
      c.error ? [h('dt', {}, 'エラー'), h('dd', { class: 'err-text' }, c.error)] : null,
      h('dt', {}, 'Anthropic互換'), h('dd', {}, detected === null || detected === undefined ? '判定不可' : detected ? '検出' : '未検出',
        ' / 現在の設定: ', p.supports_anthropic ? '対応' : '非対応', ' ', applyBtn)),
    h('h2', {}, `モデル一覧（${c.models.length}）`),
    c.models.length ? h('pre', {}, c.models.join('\n')) : h('p', { class: 'muted' }, 'なし')));
  render();
}

// ---------------------------------------------------- ollama model management

const fmtBytes = (n) => {
  if (n === null || n === undefined) return '—';
  const u = ['B', 'KB', 'MB', 'GB', 'TB']; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(1) : n) + ' ' + u[i];
};
// Ollama treats "name" as "name:latest".
const withLatest = (m) => (/:[^/]*$/.test(m) ? m : m + ':latest');

// streamOp POSTs to a streaming (NDJSON) admin endpoint and calls onLine for
// each progress object. It throws on an {"error"} line or an unfinished stream.
async function streamOp(path, body, onLine, signal) {
  const res = await fetch('/admin/api' + path, { method: 'POST', credentials: 'same-origin', signal,
    headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': state.csrf }, body: JSON.stringify(body) });
  if (!res.ok) {
    let msg = res.statusText;
    try { const d = await res.json(); msg = (d.error && d.error.message) || msg; } catch { /* not JSON */ }
    if (res.status === 401) showLogin();
    throw new APIError(res.status, msg);
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = '', last = null;
  const handle = (line) => {
    line = line.trim(); if (!line) return;
    let o; try { o = JSON.parse(line); } catch { return; }
    if (o.error) throw new Error(o.error);
    last = o; onLine(o);
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    let i;
    while ((i = buf.indexOf('\n')) >= 0) { handle(buf.slice(0, i)); buf = buf.slice(i + 1); }
  }
  handle(buf);
  if (!last || last.status !== 'success') throw new Error('処理が完了する前に応答が終了しました');
}

// progressView shows Ollama progress lines ({status, digest, total, completed}).
function progressView() {
  const status = h('div', { class: 'small' }, '開始しています…');
  const bar = h('progress', { class: 'wfull', max: 1, value: 0 });
  const detail = h('div', { class: 'small muted' });
  bar.hidden = true;
  let sample = null; // {digest, t, c} for the transfer rate
  const el = h('div', { class: 'progress-box' }, status, bar, detail);
  el.update = (o) => {
    status.textContent = o.status || '';
    if (o.total) {
      const c = o.completed || 0, now = Date.now();
      bar.hidden = false; bar.max = o.total; bar.value = c;
      let rate = '';
      if (sample && sample.digest === o.digest && now - sample.t >= 1000) {
        rate = ` · ${fmtBytes(Math.max(0, (c - sample.c) / ((now - sample.t) / 1000)))}/s`;
        sample = { digest: o.digest, t: now, c, rate };
      } else if (!sample || sample.digest !== o.digest) {
        sample = { digest: o.digest, t: now, c, rate: '' };
      } else rate = sample.rate;
      detail.textContent = `${fmtBytes(c)} / ${fmtBytes(o.total)}（${Math.floor((c / o.total) * 100)}%）${rate}`;
    } else { bar.hidden = true; detail.textContent = ''; }
  };
  el.fail = (msg, aborted) => {
    status.textContent = aborted ? msg : 'エラー: ' + msg; status.className = aborted ? 'small muted' : 'small err-text';
    bar.hidden = true; detail.textContent = '';
  };
  return el;
}

// Pull jobs outlive the page view, so navigating away and back keeps progress.
const ollamaJobs = [];
let ollamaPage = null; // {pid, drawJobs, reload} while the page is shown

window.addEventListener('beforeunload', (e) => {
  if (ollamaJobs.some((j) => !j.done)) { e.preventDefault(); e.returnValue = ''; }
});

function startPull(pid, model) {
  if (ollamaJobs.some((j) => j.pid === pid && j.model === model && !j.done)) { toast(`${model} は取得中です`, true); return; }
  const job = { pid, model, done: false, error: '', abort: new AbortController(), view: progressView() };
  ollamaJobs.unshift(job);
  const redraw = () => { if (ollamaPage && ollamaPage.pid === pid) ollamaPage.drawJobs(); };
  redraw();
  streamOp(`/providers/${pid}/ollama/pull`, { model }, (o) => job.view.update(o), job.abort.signal)
    .then(() => {
      job.view.update({ status: '完了' });
      toast(`${model} を取得しました`);
      if (ollamaPage && ollamaPage.pid === pid) ollamaPage.reload();
    })
    .catch((e) => {
      const aborted = e.name === 'AbortError';
      job.error = aborted ? '中止しました' : e.message;
      job.view.fail(job.error, aborted);
      if (e.name !== 'AbortError') toast(`${model} の取得に失敗: ${e.message}`, true);
    })
    .finally(() => { job.done = true; redraw(); });
}

// parseShowParameters turns /api/show "parameters" text into an object.
function parseShowParameters(text) {
  const out = {};
  for (const line of (text || '').split('\n')) {
    const m = line.trim().match(/^(\S+)\s+(.*)$/);
    if (!m) continue;
    let v = m[2].trim();
    if (/^".*"$/.test(v)) { try { v = JSON.parse(v); } catch { v = v.slice(1, -1); } }
    else if (v !== '' && !isNaN(Number(v))) v = Number(v);
    else if (v === 'true' || v === 'false') v = v === 'true';
    if (m[1] === 'stop') (out.stop = out.stop || []).push(v);
    else out[m[1]] = v;
  }
  return out;
}

route('ollama', async (idParam) => {
  const pid = parseInt(idParam, 10);
  const [p, aliases] = await Promise.all([api('GET', `/providers/${pid}`), api('GET', '/aliases')]);
  if (p.type !== 'ollama') throw new Error('Ollama のプロバイダではありません');

  // Aliases that target a model of this provider, keyed by full model name.
  const usedBy = {};
  for (const a of aliases.data) for (const t of a.targets) {
    if (t.provider_id === pid) (usedBy[withLatest(t.upstream_model)] = usedBy[withLatest(t.upstream_model)] || []).push(a.name);
  }

  let models = [];
  const tableBox = h('div', {});
  const filter = h('input', { placeholder: 'モデル名で絞り込み', type: 'search' });
  const jobsBox = h('div', {});

  const drawJobs = () => {
    const jobs = ollamaJobs.filter((j) => j.pid === pid);
    jobsBox.replaceChildren(...jobs.map((j) => h('div', { class: 'job' },
      h('div', { class: 'row' }, h('strong', { class: 'mono grow' }, j.model),
        j.done
          ? h('button', { class: 'small', onclick: () => { ollamaJobs.splice(ollamaJobs.indexOf(j), 1); drawJobs(); } }, '閉じる')
          : h('button', { class: 'small danger', onclick: () => j.abort.abort() }, '中止')),
      j.view)));
  };

  const drawTable = () => {
    const q = filter.value.trim().toLowerCase();
    const rows = models.filter((m) => !q || m.name.toLowerCase().includes(q)).map((m) => {
      const d = m.details || {};
      const users = usedBy[m.name] || [];
      return h('tr', {},
        h('td', {}, h('strong', { class: 'mono' }, m.name), d.family ? h('div', { class: 'small muted' }, d.family) : null),
        h('td', { class: 'small' }, fmtBytes(m.size)),
        h('td', { class: 'small' }, d.parameter_size || '—'),
        h('td', { class: 'small' }, d.quantization_level || '—'),
        h('td', { class: 'small' }, fmtTime(m.modified_at)),
        h('td', { class: 'small' }, m.loaded ? [badge('ロード中', 'ok'), h('div', { class: 'muted' },
          'VRAM ' + fmtBytes(m.loaded.size_vram), m.loaded.expires_at ? ' · 〜' + fmtTime(m.loaded.expires_at) : '')] : h('span', { class: 'muted' }, '—')),
        h('td', { class: 'small' }, users.length ? users.join(', ') : h('span', { class: 'muted' }, '—')),
        h('td', { class: 'actions' },
          h('button', { class: 'small', onclick: () => showModel(m.name) }, '詳細'), ' ',
          h('button', { class: 'small', onclick: () => deriveModel(m.name) }, '派生'), ' ',
          h('button', { class: 'small', onclick: () => copyModel(m.name) }, 'コピー'), ' ',
          m.loaded ? [h('button', { class: 'small', onclick: () => guard(async () => {
            await api('POST', `/providers/${pid}/ollama/unload`, { model: m.name }); toast('アンロードしました'); reload();
          }) }, 'アンロード'), ' '] : null,
          h('button', { class: 'small danger', onclick: () => deleteModel(m.name, users) }, '削除')));
    });
    tableBox.replaceChildren(h('table', {},
      h('thead', {}, h('tr', {}, ['モデル', 'サイズ', 'パラメータ', '量子化', '更新日時', 'メモリ', '使用エイリアス', ''].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: 8, class: 'muted' }, models.length ? '該当なし' : 'モデルがありません')))));
  };
  filter.addEventListener('input', drawTable);

  const reload = async () => {
    const res = await guard(() => api('GET', `/providers/${pid}/ollama/models`));
    if (!res) { tableBox.replaceChildren(h('p', { class: 'err-text' }, 'モデル一覧を取得できませんでした')); return; }
    models = res.data.sort((a, b) => a.name.localeCompare(b.name));
    drawTable();
  };

  const showModel = async (name) => {
    const s = await guard(() => api('GET', `/providers/${pid}/ollama/show?model=${encodeURIComponent(name)}`));
    if (!s) return;
    const d = s.details || {};
    const info = s.model_info || {};
    const ctxKey = Object.keys(info).find((k) => k.endsWith('.context_length'));
    const sec = (title, text) => text ? [h('h2', {}, title), h('pre', {}, text)] : null;
    await modal(`モデル: ${name}`, h('div', {},
      h('dl', { class: 'kv' },
        h('dt', {}, 'ファミリー'), h('dd', {}, d.family || '—'),
        h('dt', {}, 'パラメータ数'), h('dd', {}, d.parameter_size || '—'),
        h('dt', {}, '量子化'), h('dd', {}, d.quantization_level || '—'),
        h('dt', {}, '形式'), h('dd', {}, d.format || '—'),
        h('dt', {}, '学習時の最大コンテキスト'), h('dd', {}, ctxKey ? String(info[ctxKey]) : '—'),
        h('dt', {}, '機能'), h('dd', {}, (s.capabilities || []).length ? s.capabilities.map((c) => [badge(c), ' ']) : '—'),
        h('dt', {}, '使用エイリアス'), h('dd', {}, (usedBy[name] || []).join(', ') || '—')),
      sec('パラメータ', s.parameters), sec('システムプロンプト', s.system), sec('テンプレート', s.template),
      s.license ? h('details', {}, h('summary', {}, 'ライセンス'), h('pre', {}, s.license)) : null,
      s.modelfile ? h('details', {}, h('summary', {}, 'Modelfile'), h('pre', {}, s.modelfile)) : null), null, { wide: true });
  };

  const copyModel = async (name) => {
    const dest = h('input', { class: 'mono wfull', value: name.replace(/:[^/:]*$/, '') + '-copy' });
    const res = await modal(`コピー: ${name}`, field('コピー先のモデル名', dest, 'ディスク上のデータは共有されるため、追加の容量はほとんど使いません'),
      [{ label: 'キャンセル' }, { label: 'コピー', class: 'primary', action: () => guard(async () => {
        await api('POST', `/providers/${pid}/ollama/copy`, { source: name, destination: dest.value.trim() }); return true;
      }) || false }]);
    if (res) { toast('コピーしました'); reload(); }
  };

  const deleteModel = async (name, users) => {
    const msg = h('div', {}, h('p', {}, `モデル「${name}」を Ollama から削除します。元に戻せません（再度 pull が必要です）。`),
      users.length ? h('p', { class: 'warn-text' }, `このモデルはエイリアス ${users.join(', ')} のターゲットです。削除するとそれらのエイリアスは失敗するようになります。`) : null);
    const ok = await modal('確認', msg, [{ label: 'キャンセル', value: false }, { label: '削除', value: true, class: 'danger' }]);
    if (!ok) return;
    if (await guard(() => api('DELETE', `/providers/${pid}/ollama/models?model=${encodeURIComponent(name)}`)) !== undefined) {
      toast('削除しました'); reload();
    }
  };

  const deriveModel = async (base) => {
    const s = await guard(() => api('GET', `/providers/${pid}/ollama/show?model=${encodeURIComponent(base)}`));
    if (!s) return;
    createModel({ from: base, name: base.replace(/:[^/:]*$/, '') + '-custom', system: s.system || '', parameters: parseShowParameters(s.parameters) });
  };

  const createModel = async (init = {}) => {
    const name = h('input', { class: 'mono', value: init.name || '', placeholder: '例: qwen3-coder-32k' });
    const modeSel = h('select', {}, h('option', { value: 'form' }, 'フォーム'), h('option', { value: 'modelfile' }, 'Modelfile'));
    const dl = h('datalist', { id: 'ollama-local-models' }, models.map((m) => h('option', { value: m.name })));
    const from = h('input', { class: 'mono', list: 'ollama-local-models', value: init.from || '', placeholder: 'ベースモデル（例: qwen3:8b）' });
    const system = h('textarea', { rows: 4, placeholder: '空欄ならベースモデルの設定を継承' }, init.system || '');
    const params = h('textarea', { rows: 5, placeholder: '{"num_ctx": 32768, "temperature": 0.7}' },
      init.parameters && Object.keys(init.parameters).length ? JSON.stringify(init.parameters, null, 2) : '');
    const template = h('textarea', { rows: 4, placeholder: '空欄ならベースモデルのテンプレートを継承' });
    const quant = h('select', {}, [['', 'しない'], ['q4_K_M', 'q4_K_M'], ['q4_K_S', 'q4_K_S'], ['q8_0', 'q8_0']].map(([v, l]) => h('option', { value: v }, l)));
    const mf = h('textarea', { rows: 12, placeholder: 'FROM qwen3:8b\nPARAMETER num_ctx 32768\nSYSTEM """あなたは…"""' });
    const formBox = h('div', {},
      field('ベースモデル（FROM）', from, 'ローカルのモデル名。ファイル（GGUF）からの作成には対応していません'),
      field('システムプロンプト（SYSTEM）', system),
      field('パラメータ（PARAMETER・JSON）', params, '例: num_ctx, temperature, top_p, top_k, repeat_penalty, stop（配列）'),
      field('テンプレート（TEMPLATE）', template));
    const mfBox = h('div', {}, field('Modelfile', mf, '対応: FROM / PARAMETER / SYSTEM / TEMPLATE / MESSAGE / LICENSE（ADAPTER とファイルからの FROM は不可）'));
    mfBox.hidden = true;
    modeSel.addEventListener('change', () => { formBox.hidden = modeSel.value !== 'form'; mfBox.hidden = modeSel.value === 'form'; });
    const progress = h('div', {});
    let busy = false;
    const body = h('div', {}, dl,
      h('div', { class: 'grid2' }, field('新しいモデル名', name, '既存と同じ名前なら上書きされます'), field('入力方法', modeSel)),
      formBox, mfBox,
      field('量子化（quantize）', quant, 'FP16/FP32 のモデルから作成するときのみ有効'),
      progress);
    const payload = () => {
      const o = { model: name.value.trim() };
      if (quant.value) o.quantize = quant.value;
      if (modeSel.value === 'modelfile') { o.modelfile = mf.value; return o; }
      o.from = from.value.trim();
      if (system.value.trim()) o.system = system.value;
      if (template.value.trim()) o.template = template.value;
      if (params.value.trim()) {
        try { o.parameters = JSON.parse(params.value); } catch (e) { throw new Error('パラメータの JSON が不正です: ' + e.message); }
      }
      return o;
    };
    const res = await modal('モデルを作成', body, [
      { label: '閉じる' },
      { label: '作成', class: 'primary', action: async () => {
        if (busy) return false;
        let o; try { o = payload(); } catch (e) { toast(e.message, true); return false; }
        busy = true;
        const pv = progressView(); progress.replaceChildren(pv);
        try {
          await streamOp(`/providers/${pid}/ollama/create`, o, (x) => pv.update(x));
          return true;
        } catch (e) { pv.fail(e.message); return false; } finally { busy = false; }
      } }], { wide: true });
    if (res) { toast('モデルを作成しました'); reload(); }
  };

  const pullInput = h('input', { class: 'mono wfull', placeholder: '例: qwen3:8b / gemma3:12b / hf.co/unsloth/Qwen3-8B-GGUF:Q4_K_M' });
  const pullForm = h('form', { class: 'panel', onsubmit: (e) => {
    e.preventDefault();
    const m = pullInput.value.trim(); if (!m) return;
    startPull(pid, m); pullInput.value = '';
  } },
  h('h2', { class: 'mt0' }, 'モデルを取得（pull）'),
  h('div', { class: 'row' }, h('div', { class: 'grow' }, pullInput), h('button', { class: 'primary', type: 'submit' }, '取得')),
  h('p', { class: 'muted small' }, 'ollama.com のライブラリ名、または hf.co/… の Hugging Face GGUF を指定します。取得中にブラウザを閉じると中断されます（再実行すると続きから再開します）。',
    h('a', { href: 'https://ollama.com/library', target: '_blank', rel: 'noopener noreferrer' }, 'ライブラリを見る')),
  jobsBox);

  ollamaPage = { pid, drawJobs, reload };
  drawJobs();
  await reload();
  return h('div', {},
    h('h1', {}, h('a', { href: '#/providers', class: 'muted' }, 'プロバイダ'), ' / ', p.name, ' のモデル', h('span', { class: 'spacer' }),
      h('button', { onclick: () => reload() }, '再読み込み'),
      h('button', { class: 'primary', onclick: () => createModel() }, '+ モデルを作成')),
    h('p', { class: 'muted small mono' }, p.base_url),
    pullForm,
    h('div', { class: 'row mb12' }, h('div', { class: 'grow' }, filter)),
    tableBox);
});

// ---------------------------------------------------------------- aliases

route('aliases', async () => {
  const [aliases, prov] = await Promise.all([api('GET', '/aliases'), api('GET', '/providers')]);
  // Filled in later: this asks the upstreams, which may be slow or down.
  const ctxNotes = Object.fromEntries(aliases.data.map((a) => [a.id, h('div', { class: 'small' })]));
  api('GET', '/aliases/guessed-contexts').then((res) => {
    for (const [id, n] of Object.entries(res.data)) {
      if (ctxNotes[id]) ctxNotes[id].replaceChildren(badge('num_ctx の設定を推奨', 'warn'), ' ',
        h('span', { class: 'muted' }, `コンテキスト長は推定値（学習時の最大 ${fmtTokens(n)}）。実際の値が小さいと、クライアントの圧縮が間に合いません`));
    }
  }).catch(() => {});
  const rows = aliases.data.map((a) => h('tr', {},
    h('td', {}, h('strong', { class: 'mono' }, a.name), a.enabled ? null : [' ', badge('無効')],
      a.description ? h('div', { class: 'small muted' }, a.description) : null, ctxNotes[a.id]),
    h('td', {}, a.targets.map((t, i) => h('div', { class: 'small' }, `${i + 1}. `, t.type === 'alias'
      ? [badge('エイリアス'), ' ', h('span', { class: 'mono' }, t.alias_name), t.alias_enabled ? null : [' ', badge('エイリアス無効', 'warn')]]
      : [h('span', {}, t.provider_name), ' → ', h('span', { class: 'mono' }, t.upstream_model), t.provider_enabled ? null : [' ', badge('プロバイダ無効', 'warn')]]))),
    h('td', { class: 'small' }, Object.keys(a.params || {}).length ? Object.keys(a.params).join(', ') : '—'),
    h('td', { class: 'actions' },
      h('a', { class: 'btn small', href: `#/playground/${encodeURIComponent(a.name)}` }, 'Playgroundで試す'), ' ',
      h('button', { class: 'small', onclick: () => editAlias(a, prov.data, aliases.data) }, '編集'), ' ',
      h('button', { class: 'small danger', onclick: async () => {
        if (await confirmDialog(`エイリアス「${a.name}」を削除します。`, '削除')) { await guard(() => api('DELETE', `/aliases/${a.id}`)); render(); }
      } }, '削除'))));
  return h('div', {},
    h('h1', {}, 'モデルエイリアス', h('span', { class: 'spacer' }),
      h('button', { class: 'primary', onclick: () => editAlias(null, prov.data, aliases.data), disabled: !prov.data.length }, '+ エイリアスを追加')),
    prov.data.length ? null : h('p', { class: 'muted' }, '先にプロバイダを登録してください。'),
    h('table', {}, h('thead', {}, h('tr', {}, ['公開モデル名', 'ターゲット（優先順）', 'パラメータ', ''].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows.length ? rows : h('tr', {}, h('td', { colspan: 4, class: 'muted' }, 'エイリアスがありません')))));
});

// Token counts accept k / m suffixes (binary: 1k = 1024, 1m = 1048576), as
// context lengths are usually quoted that way (128k = 131072).
const tokenUnits = { '': 1, k: 1024, m: 1024 * 1024 };
// parseTokens returns null for an empty input and throws when it is invalid.
function parseTokens(text, label) {
  const t = text.trim().replace(/[,_\s]/g, '').toLowerCase();
  if (!t) return null;
  const m = /^(\d+(?:\.\d+)?)([km]?)$/.exec(t);
  // A fraction needs a suffix (1.5k); a bare count must be whole.
  const n = m && (m[2] || !m[1].includes('.')) ? Math.round(parseFloat(m[1]) * tokenUnits[m[2]]) : NaN;
  if (!Number.isSafeInteger(n) || n <= 0) throw new Error(`${label}は正の整数か、1k・128k・1m のような形で指定してください`);
  return n;
}
// fmtTokens shows a count with the largest suffix that divides it exactly.
function fmtTokens(n) {
  if (typeof n !== 'number') return '';
  for (const u of ['m', 'k']) if (n % tokenUnits[u] === 0) return n / tokenUnits[u] + u;
  return String(n);
}
const tokenHint = '1k = 1024、1m = 1048576（例: 32k、128k、1m）。';

function jsonArea(value, rows = 4) {
  const ta = h('textarea', { rows }, value && Object.keys(value).length ? JSON.stringify(value, null, 2) : '');
  ta.getValue = () => {
    const t = ta.value.trim();
    if (!t) return undefined;
    return JSON.parse(t);
  };
  return ta;
}

// ------------------------------------------------- media input test (alias)
// Assists setting an alias's model info: sends a small generated image or PDF
// whose answer is random (a fill color / a verification code) through the
// saved alias, as the admin via the Playground, and shows what came back.
// Nothing is changed automatically: upstreams report unsupported input in
// different ways, so the admin reads the result and sets model info.

const crcTable = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});
const crc32 = (bytes) => {
  let c = 0xffffffff;
  for (const b of bytes) c = crcTable[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
};
const u32 = (n) => [(n >>> 24) & 0xff, (n >>> 16) & 0xff, (n >>> 8) & 0xff, n & 0xff];
const bytesToB64 = (bytes) => btoa(Array.from(bytes, (b) => String.fromCharCode(b)).join(''));
const pick = (arr) => arr[crypto.getRandomValues(new Uint32Array(1))[0] % arr.length];

// testPNG returns a 32x32 PNG filled with rgb (zlib stored block, no compression).
function testPNG([r, g, b]) {
  const size = 32;
  const raw = [];
  for (let y = 0; y < size; y++) {
    raw.push(0); // filter: none
    for (let x = 0; x < size; x++) raw.push(r, g, b);
  }
  let s1 = 1, s2 = 0;
  for (const v of raw) { s1 = (s1 + v) % 65521; s2 = (s2 + s1) % 65521; }
  const len = raw.length;
  const zlib = [0x78, 0x01, 0x01, len & 0xff, len >> 8, ~len & 0xff, (~len >> 8) & 0xff, ...raw, ...u32(((s2 << 16) | s1) >>> 0)];
  const chunk = (type, data) => {
    const td = [...type].map((c) => c.charCodeAt(0)).concat(data);
    return [...u32(data.length), ...td, ...u32(crc32(td))];
  };
  return new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
    ...chunk('IHDR', [...u32(size), ...u32(size), 8, 2, 0, 0, 0]),
    ...chunk('IDAT', zlib), ...chunk('IEND', [])]);
}

// testPDF returns a one-page PDF that shows text (ASCII only).
function testPDF(text) {
  const content = `BT /F1 24 Tf 72 700 Td (${text}) Tj ET`;
  const objs = ['<< /Type /Catalog /Pages 2 0 R >>', '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>',
    `<< /Length ${content.length} >>\nstream\n${content}\nendstream`, '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>'];
  let out = '%PDF-1.4\n';
  const offsets = objs.map((o, i) => { const at = out.length; out += `${i + 1} 0 obj\n${o}\nendobj\n`; return at; });
  const xref = out.length;
  out += `xref\n0 ${objs.length + 1}\n0000000000 65535 f \n` + offsets.map((o) => `${String(o).padStart(10, '0')} 00000 n \n`).join('');
  out += `trailer\n<< /Size ${objs.length + 1} /Root 1 0 R >>\nstartxref\n${xref}\n%%EOF\n`;
  return btoa(out);
}

const mediaTests = {
  image: {
    label: '画像でテスト',
    build() {
      const [name, rgb] = pick([['red', [230, 0, 0]], ['green', [0, 170, 0]], ['blue', [0, 0, 230]], ['yellow', [250, 220, 0]]]);
      return { expect: name, part: { type: 'image_url', image_url: { url: 'data:image/png;base64,' + bytesToB64(testPNG(rgb)) } },
        prompt: 'What single color fills this image? Answer with one English color word only.' };
    },
  },
  pdf: {
    label: 'PDFでテスト',
    build() {
      const chars = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789';
      const code = Array.from({ length: 8 }, (_, i) => (i === 4 ? '-' : '') + pick([...chars])).join('');
      return { expect: code, part: { type: 'file', file: { filename: 'llmgw-test.pdf', file_data: 'data:application/pdf;base64,' + testPDF('The verification code is ' + code) } },
        prompt: 'What is the verification code written in this PDF? Answer with the code only.' };
    },
  },
};

async function runMediaTest(kind, alias, out) {
  const t = mediaTests[kind].build();
  const body = { model: alias, stream: false, max_tokens: 1024,
    messages: [{ role: 'user', content: [{ type: 'text', text: t.prompt }, t.part] }] };
  out.replaceChildren(h('div', { class: 'muted small' }, `${mediaTests[kind].label}: 送信中…（期待する答え: ${t.expect}）`));
  const started = performance.now();
  let status = 200, answer = null, raw;
  try {
    raw = await api('POST', '/playground/v1/chat/completions', body);
    const msg = (((raw || {}).choices || [])[0] || {}).message || {};
    answer = typeof msg.content === 'string' ? msg.content : '';
  } catch (e) {
    status = e.status || 0;
    raw = e.message || String(e);
  }
  const ms = Math.round(performance.now() - started);
  const matched = answer !== null && answer.toUpperCase().includes(t.expect.toUpperCase());
  out.replaceChildren(h('div', {},
    h('div', { class: 'row' }, h('strong', {}, mediaTests[kind].label), status ? statusBadge(status) : badge('通信エラー', 'err'),
      answer !== null ? badge(matched ? '期待どおり' : '期待と違う', matched ? 'ok' : 'warn') : null,
      h('span', { class: 'muted small' }, fmtMs(ms))),
    h('dl', { class: 'kv' },
      h('dt', {}, '期待する答え'), h('dd', { class: 'mono' }, t.expect),
      h('dt', {}, answer !== null ? '応答' : 'エラー'), h('dd', { class: 'mono' }, answer !== null ? (answer || '(空)') : raw)),
    answer !== null ? h('details', {}, h('summary', { class: 'small' }, '応答の JSON'), h('pre', {}, pretty(raw))) : null));
}

// aliasNameNotes lists what OpenCode does differently because of an alias name:
// it only sees that name, not the upstream model. upstreams are
// {provider, model} pairs. (Checked against OpenCode v2.6.7.)
function aliasNameNotes(name, upstreams) {
  const n = name.toLowerCase();
  const notes = [];
  if (n.includes('gpt-') && !n.includes('oss') && !n.includes('gpt-4')) {
    notes.push('名前に「gpt-」が含まれるため、OpenCode はファイル編集に edit / write ではなく patch ツールを使います。GPT 以外のモデルでは編集に失敗しやすくなることがあります。');
  }
  const mistral = ['mistral', 'devstral', 'codestral', 'pixtral', 'mixtral'].find((f) => n.includes(f));
  if (mistral) {
    notes.push(`名前に「${mistral}」が含まれるため、OpenCode はツール呼び出しIDを9文字に切り詰め、ツール結果の後にユーザーの発言が続くときは「Done.」という応答を挟みます。Mistral 系以外のモデルでは避けてください。`);
  }
  const deepseek = upstreams.some(({ provider: p, model }) => p && p.type === 'openai_compatible' && !p.fill_reasoning_content &&
    (p.base_url.toLowerCase().includes('deepseek') || model.toLowerCase().includes('deepseek')));
  if (n && deepseek && !n.includes('deepseek')) {
    notes.push('上流は DeepSeek のようですが、名前に「deepseek」が含まれないため、OpenCode は欠けた reasoning_content を補いません。ツールを使う会話がエラーになる場合は、プロバイダの「欠けた reasoning_content を空文字で補う」を有効にしてください。');
  }
  return notes;
}

async function editAlias(a, providers, allAliases = []) {
  const isNew = !a;
  a = a || { name: '', description: '', enabled: true, targets: [], params: {}, model_info: {}, fallback_on_ttft_timeout: null, fallback_on_queue: null, effective: [] };
  const name = h('input', { value: a.name, class: 'mono', placeholder: '例: qwen3-coder / claude-sonnet-4-5' });
  const desc = h('input', { value: a.description });
  const enabled = h('input', { type: 'checkbox', checked: a.enabled });
  const list = h('div', {});
  const datalists = h('div', {});
  providers.forEach((p) => datalists.append(h('datalist', { id: `models-${p.id}` }, p.models.map((m) => h('option', { value: m })))));
  // A target is an upstream (provider + model) or another alias, whose targets
  // are tried in its place. The alias being edited is not offered.
  const otherAliases = allAliases.filter((x) => x.id !== a.id);
  const addRow = (t) => {
    const cur = t ? (t.type === 'alias' ? `a:${t.alias_id}` : `p:${t.provider_id}`) : `p:${(providers[0] || {}).id}`;
    const opt = (v, label) => h('option', { value: v, selected: v === cur ? 'selected' : null }, label);
    const sel = h('select', {},
      h('optgroup', { label: 'プロバイダ' }, providers.map((p) => opt(`p:${p.id}`, p.name))),
      otherAliases.length ? h('optgroup', { label: 'エイリアス' }, otherAliases.map((x) => opt(`a:${x.id}`, x.name + (x.enabled ? '' : '（無効）')))) : null);
    const model = h('input', { class: 'mono', value: t && t.type !== 'alias' ? t.upstream_model : '', placeholder: '上流のモデル名' });
    const isAlias = () => sel.value.startsWith('a:');
    const id = () => parseInt(sel.value.slice(2), 10);
    // Clearing also empties the datalist filter, so focusing shows every candidate.
    const clearBtn = h('button', { class: 'small', type: 'button', title: 'モデル名をクリア', onclick: () => { model.value = ''; model.focus(); } }, 'クリア');
    const aliasNote = h('span', { class: 'muted small grow' }, 'このエイリアスのターゲットを順に試行（設定はこちらが優先）');
    const sync = () => {
      model.setAttribute('list', isAlias() ? '' : `models-${id()}`);
      model.hidden = clearBtn.hidden = isAlias();
      aliasNote.hidden = !isAlias();
    };
    // A model name belongs to one provider, so switching providers clears it.
    sel.addEventListener('change', () => { sync(); model.value = ''; });
    sync();
    const row = h('div', { class: 'target-row' }, sel, model, clearBtn, aliasNote,
      h('button', { class: 'small', title: '上へ', onclick: () => { if (row.previousSibling) list.insertBefore(row, row.previousSibling); } }, '↑'),
      h('button', { class: 'small danger', onclick: () => row.remove() }, '✕'));
    row.getValue = () => (isAlias() ? { alias_id: id() } : { provider_id: id(), upstream_model: model.value.trim() });
    list.append(row);
  };
  (a.targets.length ? a.targets : [null]).forEach(addRow);
  const to = {};
  const toEls = timeoutFields.filter(([k]) => ['ttft_timeout_ms', 'idle_timeout_ms', 'max_duration_ms'].includes(k)).map(([key, label]) => {
    const inp = h('input', { type: 'number', min: 0, step: 'any', value: msToSec(a[key]), placeholder: '継承' });
    const warn = h('div', { class: 'warn-text' });
    const check = () => { warn.textContent = inp.value.trim() === '0' && key !== 'max_duration_ms' ? '0 は無制限（非推奨）' : ''; };
    inp.addEventListener('input', check); check();
    to[key] = inp;
    return field(`${label}（秒）`, h('div', {}, inp, warn));
  });
  const fb = h('select', {}, [['', '継承'], ['true', 'する'], ['false', 'しない']].map(([v, l]) =>
    h('option', { value: v, selected: String(a.fallback_on_ttft_timeout ?? '') === v ? 'selected' : null }, l)));
  const fbQueue = h('select', {}, [['', '継承（しない）'], ['true', 'する'], ['false', 'しない']].map(([v, l]) =>
    h('option', { value: v, selected: String(a.fallback_on_queue ?? '') === v ? 'selected' : null }, l)));
  const effTable = a.effective.length ? h('table', {}, h('thead', {}, h('tr', {}, ['ターゲット', '接続', 'キュー', 'TTFT', '無通信', '全体', 'TTFT時FB', 'キュー時FB'].map((t) => h('th', {}, t)))),
    h('tbody', {}, a.effective.map((e) => h('tr', {}, h('td', {}, e.provider_name, ' → ', h('span', { class: 'mono' }, e.upstream_model),
        e.provider_enabled ? null : [' ', badge('無効', 'warn')],
        e.via_alias ? h('div', { class: 'muted small' }, `エイリアス ${e.via_alias} 経由`) : null),
      ['connect_timeout', 'queue_timeout', 'ttft_timeout', 'idle_timeout', 'max_duration'].map((k) =>
        h('td', { class: 'small' }, fmtDur(e[k].ms), h('div', { class: 'muted' }, srcLabel[e[k].source] || e[k].source))),
      h('td', {}, e.fallback_on_ttft_timeout ? 'する' : 'しない'),
      h('td', {}, e.fallback_on_queue ? 'する' : 'しない'))))) : h('p', { class: 'muted small' }, '保存後に実効値が表示されます');
  const params = a.params || {};
  // Frequently used parameters have their own controls: think and num_ctx are
  // overrides, temperature is a default. Values the controls can show are
  // taken out of the JSON so that each parameter is edited in one place.
  const dfl = { ...(params.defaults || {}) };
  const ovr = { ...(params.overrides || {}) };
  const thinkChoices = [['', '既定（クライアントの指定どおり）'], ['true', 'オン'], ['false', 'オフ'],
    ['low', 'オン（強さ: low）'], ['medium', 'オン（強さ: medium）'], ['high', 'オン（強さ: high）'], ['max', 'オン（強さ: max）']];
  const thinkCur = thinkChoices.some(([v]) => v && v === String(ovr.think)) ? String(ovr.think) : '';
  if (thinkCur) delete ovr.think;
  const numCtxCur = typeof ovr.num_ctx === 'number' ? ovr.num_ctx : '';
  if (numCtxCur !== '') delete ovr.num_ctx;
  const tempCur = typeof dfl.temperature === 'number' ? dfl.temperature : '';
  if (tempCur !== '') delete dfl.temperature;
  // truncate and shift are edited together; other combinations stay in the JSON.
  const noTrunc = dfl.truncate === false && dfl.shift === false;
  if (noTrunc) { delete dfl.truncate; delete dfl.shift; }
  const truncSel = h('select', {}, [['', '既定（Ollama に任せる。古い履歴を切り捨てる）'], ['error', 'エラーにする（切り捨てない）']].map(([v, l]) =>
    h('option', { value: v, selected: (noTrunc ? 'error' : '') === v ? 'selected' : null }, l)));
  const defaults = jsonArea(dfl);
  const overrides = jsonArea(ovr);
  const thinkSel = h('select', {}, thinkChoices.map(([v, l]) =>
    h('option', { value: v, selected: thinkCur === v ? 'selected' : null }, l)));
  const numCtx = h('input', { class: 'mono', value: fmtTokens(numCtxCur), placeholder: '既定（上流の設定どおり）' });
  const temp = h('input', { type: 'number', min: 0, max: 2, step: 0.05, value: tempCur, placeholder: '既定（上流の設定どおり）' });
  const spMode = h('select', {}, [['', 'なし'], ['prepend', '先頭に追加'], ['replace', '置換']].map(([v, l]) =>
    h('option', { value: v, selected: ((params.system_prompt || {}).mode || '') === v ? 'selected' : null }, l)));
  const spText = h('textarea', { rows: 3 }, (params.system_prompt || {}).text || '');
  const mi = a.model_info || {};
  const miCtx = h('input', { class: 'mono', value: fmtTokens(mi.context_length), placeholder: '自動' });
  const triSelect = (v) => h('select', {}, [['', '自動'], ['true', 'あり'], ['false', 'なし']].map(([x, l]) =>
    h('option', { value: x, selected: String(v ?? '') === x ? 'selected' : null }, l)));
  const miTools = triSelect(mi.tools);
  const miVision = triSelect(mi.vision);
  const miPdf = h('select', {}, [['', '自動'], ['true', 'あり'], ['false', 'なし']].map(([x, l]) =>
    h('option', { value: x, selected: String(mi.pdf ?? '') === x ? 'selected' : null }, l)));
  const miReason = triSelect(mi.reasoning);
  const miEfforts = h('input', { class: 'mono', value: (mi.reasoning_efforts || []).join(', '), placeholder: '自動' });
  const miEffortDef = h('input', { class: 'mono', value: mi.default_reasoning_effort || '', placeholder: '自動' });
  const miMaxOut = h('input', { class: 'mono', value: fmtTokens(mi.max_output_tokens), placeholder: '未申告' });
  const miBase = h('input', { class: 'mono', value: mi.base_model || '', placeholder: '未申告' });
  const triValue = (sel) => (sel.value === '' ? null : sel.value === 'true');
  const mediaOut = h('div', { class: 'mt8' });
  const mediaBtn = (kind) => h('button', { class: 'small', type: 'button', disabled: isNew ? 'disabled' : null,
    onclick: async (e) => {
      e.target.disabled = true;
      try { await runMediaTest(kind, a.name, mediaOut); } finally { e.target.disabled = false; }
    } }, mediaTests[kind].label);
  const mediaTestBox = h('div', { class: 'mt8' },
    h('div', { class: 'row' }, mediaBtn('image'), mediaBtn('pdf')),
    h('p', { class: 'muted small' }, isNew
      ? '保存後に使えます。'
      : '保存済みの設定でこのエイリアスに小さな画像／PDF を送り、応答を表示します（管理者として実行し、リクエストログに残ります）。結果は自動では反映しないので、見て上の「画像入力」「PDF入力」を設定してください。上流によっては利用料がかかります。'),
    mediaOut);
  // Notes on the name never block saving.
  const nameNotes = h('div', {});
  const syncNotes = () => {
    const ups = [...list.children].map((r) => r.getValue()).flatMap((t) => {
      if (!t.alias_id) return [{ provider: providers.find((p) => p.id === t.provider_id), model: t.upstream_model }];
      const target = otherAliases.find((x) => x.id === t.alias_id);
      return ((target && target.effective) || []).map((e) => ({ provider: providers.find((p) => p.id === e.provider_id), model: e.upstream_model }));
    });
    nameNotes.replaceChildren(...aliasNameNotes(name.value, ups).map((t) => h('p', { class: 'warn-text' }, t)));
  };
  const body = h('div', {}, datalists,
    h('div', { class: 'grid2' }, field('公開モデル名', name, 'コロン可（name:tag）。Ollama クライアントからは :latest 省略可'), field('説明', desc)),
    nameNotes,
    h('label', { class: 'check mb12' }, enabled, '有効'),
    h('h2', {}, 'ターゲット（上から順に試行。接続失敗・応答開始前の5xxで次へフォールバック）'),
    list, h('button', { class: 'small', onclick: () => addRow(null) }, '+ ターゲットを追加'),
    h('h2', {}, 'タイムアウト'),
    h('div', { class: 'grid2' }, toEls, field('TTFTタイムアウト時にフォールバック', fb),
      field('キュー待ちになるならフォールバック', fbQueue,
        'する: プロバイダが同時実行上限に達していたら、待たずに次のターゲットへ進みます（最後のターゲットでは通常どおり待ちます）。継承: 参照先エイリアスのターゲットはそのエイリアスの設定に従い、それ以外はしない')),
    h('h2', {}, '実効値（試行する上流の順。どこから継承したか）'), effTable,
    h('h2', {}, 'パラメータ上書き'),
    h('div', { class: 'grid2' },
      field('defaults（未指定時のみ適用・JSON）', defaults, '例: {"temperature": 0.7}'),
      field('overrides（常に強制・JSON）', overrides, '例: {"num_ctx": 32768, "keep_alive": "30m", "max_tokens": 4096}')),
    h('div', { class: 'grid2' },
      field('思考（think）', thinkSel,
        'クライアントの指定より優先します（overrides の think）。上流への渡し方: Ollama は think、OpenAI互換は reasoning_effort（オン=medium、オフ=none、強さ指定はその値）、Anthropic互換は thinking（強さは無視）。思考を止められないモデル（SubQ Savant など）でオフにすると上流が 400 を返します。対応する強さはモデルによります'),
      field('コンテキスト長（num_ctx）', numCtx,
        tokenHint + 'クライアントの指定より優先します（overrides の num_ctx）。Ollama 用で、/api/v1/models・/v1/model/info で返すコンテキスト長にも使います。OpenAI互換の上流にもそのまま送られますが、多くは無視します'),
      field('コンテキスト長を超えたとき', truncSel,
        'Ollama 用（defaults の truncate と shift を false にする）。「エラーにする」にすると 400（context_length_exceeded）を返し、OpenCode のように会話を圧縮するクライアントが気づけます。圧縮しないクライアントでは、長い会話がエラーになります。古い Ollama（v0.30 で確認）では、num_ctx が 8192 未満のモデルをこの設定が違うエイリアスから交互に使うと、モデルが再ロードされます'),
      field('temperature', temp,
        'クライアントが指定しなければ使います（defaults の temperature）。強制したいときは overrides の JSON に書いてください。SubQ Savant など 1 以外を受け付けないモデルでは空欄のままにします')),
    h('div', { class: 'grid2' }, field('システムプロンプト', spMode), field('システムプロンプト本文', spText)),
    h('h2', {}, 'モデル情報（LM Studio互換の /api/v1/models・LiteLLM互換の /v1/model/info で返す値の上書き）'),
    h('div', { class: 'grid2' },
      field('コンテキスト長（トークン）', miCtx, tokenHint + '空欄なら自動（Ollama: エイリアス／Modelfile の num_ctx → 実行中の値 → 学習時の最大長）'),
      field('ツール呼び出し', miTools, '自動: Ollama は capabilities、LM Studio は trained_for_tool_use から判定'),
      field('画像入力（vision）', miVision, '上流から判定できないとき、/v1/model/info では「不明」（null）として返します'),
      field('PDF入力', miPdf, '自動: Ollama は「なし」、それ以外は「不明」。/v1/model/info でのみ返します。OpenCode は、画像が不明のまま PDF だけを設定すると画像を「なし」とみなすので、画像入力もあわせて設定してください')),
    h('p', { class: 'muted small' }, '以下は /v1/model/info でのみ返します。'),
    h('div', { class: 'grid2' },
      field('思考（reasoning）', miReason, '自動: Ollama は /api/show から判定。それ以外は未申告'),
      field('思考の強さの選択肢', miEfforts, 'カンマ区切り。例: none, low, high。OpenAI互換の上流には、選んだ値が reasoning_effort としてそのまま届きます'),
      field('既定の強さ', miEffortDef),
      field('最大出力トークン', miMaxOut, tokenHint + '未申告だと、OpenCode はカタログの値か 32K を使います'),
      field('カタログ上のモデル名（base_model）', miBase, '上流のモデル名が models.dev と違うときの手がかり。例: deepseek/deepseek-chat')),
    mediaTestBox);
  ['input', 'change', 'click'].forEach((ev) => body.addEventListener(ev, syncNotes));
  syncNotes();
  const payload = () => {
    const p = {};
    const parse = (ta) => { try { return ta.getValue(); } catch (e) { throw new Error('パラメータの JSON が不正です: ' + e.message); } };
    let d = parse(defaults);
    let o = parse(overrides);
    if (thinkSel.value) {
      const v = thinkSel.value;
      o = { ...(o || {}), think: v === 'true' ? true : v === 'false' ? false : v };
    }
    const n = parseTokens(numCtx.value, 'コンテキスト長（num_ctx）');
    if (n !== null) o = { ...(o || {}), num_ctx: n };
    if (temp.value.trim() !== '') {
      const t = Number(temp.value);
      if (!Number.isFinite(t) || t < 0) throw new Error('temperature は 0 以上の数値で指定してください');
      d = { ...(d || {}), temperature: t };
    }
    if (truncSel.value) d = { ...(d || {}), truncate: false, shift: false };
    if (d !== undefined) p.defaults = d;
    if (o !== undefined) p.overrides = o;
    if (spMode.value) p.system_prompt = { mode: spMode.value, text: spText.value };
    return { name: name.value, description: desc.value, enabled: enabled.checked,
      targets: [...list.children].map((r) => r.getValue()),
      ttft_timeout_ms: secToMs(to.ttft_timeout_ms.value), idle_timeout_ms: secToMs(to.idle_timeout_ms.value),
      max_duration_ms: secToMs(to.max_duration_ms.value),
      fallback_on_ttft_timeout: fb.value === '' ? null : fb.value === 'true',
      fallback_on_queue: fbQueue.value === '' ? null : fbQueue.value === 'true', params: p,
      model_info: { context_length: parseTokens(miCtx.value, 'モデル情報のコンテキスト長'),
        tools: triValue(miTools), vision: triValue(miVision), pdf: triValue(miPdf), reasoning: triValue(miReason),
        reasoning_efforts: miEfforts.value.split(',').map((x) => x.trim()).filter(Boolean),
        default_reasoning_effort: miEffortDef.value.trim() || null,
        max_output_tokens: parseTokens(miMaxOut.value, '最大出力トークン'), base_model: miBase.value.trim() || null } };
  };
  const res = await modal(isNew ? 'エイリアスを追加' : `エイリアスを編集: ${a.name}`, body, [
    { label: 'キャンセル' },
    { label: '保存', class: 'primary', action: () => guard(() => {
      const body = payload();
      return isNew ? api('POST', '/aliases', body) : api('PATCH', `/aliases/${a.id}`, body);
    }) || false }], { wide: true });
  if (res) render();
}

// ------------------------------------------------------------- playground

const pgState = { messages: [], abort: null };

route('playground', async (aliasParam) => {
  const [aliases, keys] = await Promise.all([api('GET', '/aliases'), api('GET', '/keys')]);
  const format = h('select', {}, [['openai', 'OpenAI (/v1/chat/completions)'], ['ollama', 'Ollama (/api/chat)'], ['anthropic', 'Anthropic (/v1/messages)']]
    .map(([v, l]) => h('option', { value: v }, l)));
  const authMode = h('select', {}, h('option', { value: 'as' }, '管理者権限でキーとして実行'), h('option', { value: 'plain' }, '平文キーを入力'));
  const keySel = h('select', {}, h('option', { value: '0' }, '（キーなし・全エイリアス）'),
    keys.data.filter((k) => k.status === 'active').map((k) => h('option', { value: k.id }, k.name)));
  const keyPlain = h('input', { type: 'password', placeholder: 'sk-gw-…', autocomplete: 'off' });
  const keyBox = h('div', {}, keySel);
  authMode.addEventListener('change', () => keyBox.replaceChildren(authMode.value === 'as' ? keySel : keyPlain));
  const alias = h('select', {}, aliases.data.filter((a) => a.enabled).map((a) =>
    h('option', { value: a.name, selected: decodeURIComponent(aliasParam || '') === a.name ? 'selected' : null }, a.name)));
  const system = h('textarea', { rows: 3, placeholder: '（任意）' });
  const temp = h('input', { type: 'number', step: '0.1', min: 0, max: 2, placeholder: '既定' });
  const maxTok = h('input', { type: 'number', min: 1, placeholder: '既定', value: '' });
  const stream = h('input', { type: 'checkbox', checked: true });
  const think = h('select', {}, [['', '既定'], ['on', 'オン'], ['off', 'オフ']].map(([v, l]) => h('option', { value: v }, l)));
  const chat = h('div', { class: 'chat' });
  const input = h('textarea', { rows: 3, placeholder: 'メッセージ（Ctrl+Enter で送信）' });
  const reqPre = h('pre', {}, '');
  const resPre = h('pre', {}, '');
  const curlPre = h('pre', {}, '');
  const tabsEl = h('div', {});
  let tab = 'req';
  const tabBtns = [['req', '送信リクエスト'], ['res', '受信レスポンス'], ['curl', 'curl']].map(([k, l]) =>
    h('button', { class: k === tab ? 'active' : '', onclick: () => { tab = k; tabBtns.forEach((b) => b.classList.toggle('active', b.dataset.k === k)); showTab(); }, 'data-k': k }, l));
  const showTab = () => tabsEl.replaceChildren({ req: reqPre, res: resPre, curl: curlPre }[tab]);
  showTab();
  const sendBtn = h('button', { class: 'primary' }, '送信');
  const stopBtn = h('button', { disabled: true }, '停止');

  // Some models (e.g. Gemma) put their reasoning inline as <thought>…</thought>
  // instead of a separate reasoning field. Pull it out for display only, so
  // every model's thinking renders the same way; the stored content is untouched.
  // An unclosed tag (mid-stream) counts as thinking up to the end.
  const splitThink = (m) => {
    let thinking = m.thinking || '';
    const text = (m.content || '').replace(/<(think|thought|thinking)>([\s\S]*?)(?:<\/\1>|$)/g, (_, _t, body) => {
      thinking += (thinking ? '\n' : '') + body.trim();
      return '';
    });
    return { thinking, text: text.replace(/^\s+/, '') };
  };
  const msgNodes = (m, placeholder) => {
    const { thinking, text } = m.role === 'assistant' ? splitThink(m) : { thinking: m.thinking, text: m.content };
    return [h('div', { class: 'role' }, m.role), thinking ? h('div', { class: 'thinking' }, thinking) : null,
      text || (thinking ? '' : placeholder || '')].filter((n) => n != null);
  };
  const drawHistory = () => {
    chat.replaceChildren(...pgState.messages.map((m) => h('div', { class: 'msg ' + m.role }, msgNodes(m))));
    if (!pgState.messages.length) chat.append(h('p', { class: 'muted' }, 'メッセージを送信するとここに表示されます。'));
  };
  drawHistory();

  const buildRequest = () => {
    const f = format.value, msgs = pgState.messages.filter((m) => m.role === 'user' || m.role === 'assistant')
      .map((m) => ({ role: m.role, content: m.content }));
    const t = temp.value === '' ? undefined : parseFloat(temp.value);
    const mt = maxTok.value === '' ? undefined : parseInt(maxTok.value, 10);
    let path, body;
    if (f === 'openai') {
      path = '/v1/chat/completions';
      body = { model: alias.value, messages: system.value ? [{ role: 'system', content: system.value }, ...msgs] : msgs, stream: stream.checked };
      if (t !== undefined) body.temperature = t;
      if (mt !== undefined) body.max_tokens = mt;
      if (think.value) body.reasoning_effort = think.value === 'on' ? 'medium' : 'none';
      if (stream.checked) body.stream_options = { include_usage: true };
    } else if (f === 'ollama') {
      path = '/api/chat';
      body = { model: alias.value, messages: system.value ? [{ role: 'system', content: system.value }, ...msgs] : msgs, stream: stream.checked };
      const opts = {}; if (t !== undefined) opts.temperature = t; if (mt !== undefined) opts.num_predict = mt;
      if (Object.keys(opts).length) body.options = opts;
      if (think.value) body.think = think.value === 'on';
    } else {
      path = '/v1/messages';
      body = { model: alias.value, max_tokens: mt || 1024, messages: msgs, stream: stream.checked };
      if (system.value) body.system = system.value;
      if (t !== undefined) body.temperature = t;
      if (think.value === 'on') body.thinking = { type: 'enabled', budget_tokens: Math.max(1024, Math.floor((mt || 4096) / 2)) };
      else if (think.value === 'off') body.thinking = { type: 'disabled' };
    }
    return { path, body };
  };
  const curlFor = (path, body) => {
    const authH = format.value === 'anthropic' ? `-H "x-api-key: $LLMGW_KEY"` : `-H "Authorization: Bearer $LLMGW_KEY"`;
    return `curl ${body.stream ? '-N ' : ''}${location.origin}${path} \\\n  ${authH} \\\n  -H 'Content-Type: application/json' \\\n  -d '${JSON.stringify(body).replace(/'/g, "'\\''")}'`;
  };
  const refreshPreview = () => { const { path, body } = buildRequest(); curlPre.textContent = curlFor(path, body); };
  [format, alias, system, temp, maxTok, stream, think].forEach((el) => el.addEventListener('change', refreshPreview));

  // Extract text/thinking from one parsed stream event or full response.
  const extract = (f, obj) => {
    if (f === 'openai') {
      const c = (obj.choices || [])[0] || {};
      const d = c.delta || c.message || {};
      return { text: d.content || '', thinking: d.reasoning_content || d.reasoning || '',
        tools: (d.tool_calls || []).map((t) => (t.function || {}).name).filter(Boolean) };
    }
    if (f === 'ollama') {
      const m = obj.message || {};
      return { text: m.content || '', thinking: m.thinking || '', tools: (m.tool_calls || []).map((t) => t.function.name) };
    }
    if (obj.type === 'content_block_delta') {
      return { text: obj.delta.text || '', thinking: obj.delta.thinking || '', tools: [] };
    }
    if (obj.type === 'message') {
      let text = '', thinking = '';
      for (const b of obj.content || []) { if (b.type === 'text') text += b.text; if (b.type === 'thinking') thinking += b.thinking; }
      return { text, thinking, tools: (obj.content || []).filter((b) => b.type === 'tool_use').map((b) => b.name) };
    }
    return { text: '', thinking: '', tools: [] };
  };

  const send = async () => {
    const text = input.value.trim();
    if (!text || !alias.value) return;
    pgState.messages.push({ role: 'user', content: text });
    input.value = '';
    const { path, body } = buildRequest();
    reqPre.textContent = `POST ${path}\n\n` + JSON.stringify(body, null, 2);
    curlPre.textContent = curlFor(path, body);
    resPre.textContent = '';
    const reply = { role: 'assistant', content: '', thinking: '' };
    pgState.messages.push(reply);
    drawHistory();
    const bubble = chat.lastChild;
    // msgNodes drops nulls: replaceChildren would stringify them into "null".
    const update = () => bubble.replaceChildren(...msgNodes(reply, '…'));
    const headers = { 'Content-Type': 'application/json' };
    let url;
    if (authMode.value === 'as') {
      url = `/admin/api/playground${path}?key_id=${keySel.value}`;
      headers['X-CSRF-Token'] = state.csrf;
    } else {
      url = path;
      if (format.value === 'anthropic') headers['x-api-key'] = keyPlain.value; else headers.Authorization = 'Bearer ' + keyPlain.value;
    }
    pgState.abort = new AbortController();
    sendBtn.disabled = true; stopBtn.disabled = false;
    const f = format.value;
    try {
      const res = await fetch(url, { method: 'POST', headers, body: JSON.stringify(body), credentials: 'same-origin', signal: pgState.abort.signal });
      if (!res.ok || !res.body || !body.stream) {
        const raw = await res.text();
        resPre.textContent = `HTTP ${res.status}\n\n` + raw;
        let obj; try { obj = JSON.parse(raw); } catch { obj = null; }
        if (!res.ok) throw new Error((obj && (obj.error && (obj.error.message || obj.error))) || raw || res.statusText);
        const x = extract(f, obj || {});
        reply.content = x.text + (x.tools.length ? `\n[tool_use: ${x.tools.join(', ')}]` : '');
        reply.thinking = x.thinking;
        update();
      } else {
        resPre.textContent = `HTTP ${res.status}\n\n`;
        const reader = res.body.getReader();
        const dec = new TextDecoder();
        let buf = '';
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          const chunk = dec.decode(value, { stream: true });
          resPre.textContent += chunk;
          buf += chunk;
          let idx;
          while ((idx = buf.indexOf('\n')) >= 0) {
            const line = buf.slice(0, idx).trim(); buf = buf.slice(idx + 1);
            let payload = line;
            if (f !== 'ollama') { if (!line.startsWith('data:')) continue; payload = line.slice(5).trim(); }
            if (!payload || payload === '[DONE]') continue;
            let obj; try { obj = JSON.parse(payload); } catch { continue; }
            if (obj.error || obj.type === 'error') throw new Error(typeof obj.error === 'string' ? obj.error : obj.error.message);
            const x = extract(f, obj);
            reply.content += x.text + (x.tools.length ? `\n[tool_use: ${x.tools.join(', ')}]` : '');
            reply.thinking += x.thinking;
            update();
          }
        }
      }
    } catch (e) {
      if (e.name !== 'AbortError') { reply.role = 'error'; reply.content = (reply.content ? reply.content + '\n\n' : '') + 'エラー: ' + e.message; }
      drawHistory();
    } finally {
      sendBtn.disabled = false; stopBtn.disabled = true; pgState.abort = null;
    }
  };
  sendBtn.addEventListener('click', send);
  stopBtn.addEventListener('click', () => pgState.abort && pgState.abort.abort());
  input.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) send(); });
  refreshPreview();

  return h('div', {},
    h('h1', {}, 'Playground', h('span', { class: 'spacer' }),
      h('button', { onclick: () => { pgState.messages = []; drawHistory(); } }, '会話をクリア')),
    h('div', { class: 'pg' },
      h('div', { class: 'panel' },
        field('API形式', format), field('認証', authMode), field('キー', keyBox), field('エイリアス', alias),
        field('システムプロンプト', system),
        h('div', { class: 'grid2' }, field('温度', temp), field('最大トークン', maxTok)),
        field('思考（thinking）', think),
        h('label', { class: 'check' }, stream, 'ストリーミング')),
      h('div', {},
        chat,
        h('div', { class: 'panel mt12' }, input, h('div', { class: 'row mt8' }, sendBtn, stopBtn)),
        h('div', { class: 'tabs' }, tabBtns), tabsEl,
        h('div', { class: 'mt6' }, h('button', { class: 'small', onclick: () => copy(curlPre.textContent) }, 'curl をコピー')))));
});

// ------------------------------------------------------------------- logs

function logTable(rows, onMore) {
  const body = rows.map((l) => h('tr', { class: 'clickable', onclick: () => showLog(l.id) },
    h('td', { class: 'small' }, fmtTime(l.created_at)),
    h('td', {}, l.key_name || h('span', { class: 'muted' }, '—')),
    h('td', { class: 'mono small' }, l.alias || '—'),
    h('td', { class: 'small' }, l.endpoint, h('div', { class: 'muted' }, l.inbound_format, l.upstream_format ? ' → ' + l.upstream_format : '', l.passthrough ? '（パススルー）' : '')),
    h('td', {}, statusBadge(l.status_code), l.timeout_phase ? [' ', badge('timeout:' + l.timeout_phase, 'err')] : null,
      l.interrupted ? [' ', badge('中断', 'warn')] : null, l.cancelled_by_client ? [' ', badge('切断', 'warn')] : null),
    h('td', { class: 'small' }, fmtMs(l.latency_ms)),
    h('td', { class: 'small' }, fmtMs(l.ttft_ms)),
    h('td', { class: 'small' }, l.prompt_tokens !== null ? `${l.prompt_tokens} / ${l.completion_tokens}` : '—')));
  return h('div', {},
    h('table', {}, h('thead', {}, h('tr', {}, ['日時', 'キー', 'エイリアス', 'エンドポイント', 'ステータス', 'レイテンシ', 'TTFT', 'トークン(入/出)'].map((t) => h('th', {}, t)))),
      h('tbody', {}, body.length ? body : h('tr', {}, h('td', { colspan: 8, class: 'muted' }, 'ログがありません')))),
    onMore ? h('div', { class: 'mt10' }, onMore) : null);
}

async function showLog(id) {
  const [l, prov] = await Promise.all([guard(() => api('GET', `/logs/${id}`)), api('GET', '/providers').catch(() => ({ data: [] }))]);
  if (!l) return;
  const provName = (prov.data.find((p) => p.id === l.provider_id) || {}).name || l.provider_id || '—';
  const kv = [
    ['日時', fmtTime(l.created_at)], ['キー', l.key_name || '—'], ['エイリアス', l.alias || '—'],
    ['プロバイダ / モデル', `${provName} / ${l.upstream_model || '—'}`],
    ['エンドポイント', l.endpoint], ['形式', `${l.inbound_format} → ${l.upstream_format || '—'}${l.passthrough ? '（パススルー）' : ''}`],
    ['ストリーム', l.stream ? 'はい' : 'いいえ'], ['ステータス', String(l.status_code)],
    ['レイテンシ / TTFT / キュー', `${fmtMs(l.latency_ms)} / ${fmtMs(l.ttft_ms)} / ${fmtMs(l.queue_ms)}`],
    ['トークン(入/出)', l.prompt_tokens !== null ? `${l.prompt_tokens} / ${l.completion_tokens}` : '—'],
    ['タイムアウト段階', l.timeout_phase || '—'], ['中断 / 切断', `${l.interrupted ? '中断' : '—'} / ${l.cancelled_by_client ? 'クライアント切断' : '—'}`],
    ['エラー', l.error || '—'], ['クライアント', `${l.client_ip || '—'}  ${l.user_agent || ''}`],
    ['セッションID', h('span', { class: 'mono' }, l.session_id || '—')],
  ];
  const attempts = (l.attempts || []).length ? h('table', {}, h('thead', {}, h('tr', {}, ['#', 'プロバイダ', 'モデル', '結果', 'ステータス', '所要', 'エラー'].map((t) => h('th', {}, t)))),
    h('tbody', {}, l.attempts.map((a, i) => h('tr', {}, h('td', {}, i + 1), h('td', {}, a.provider, a.via_alias ? h('div', { class: 'muted small' }, `${a.via_alias} 経由`) : null), h('td', { class: 'mono small' }, a.upstream_model),
      h('td', {}, badge(a.result, a.result === 'ok' ? 'ok' : a.result === 'busy' ? 'warn' : 'err')), h('td', {}, a.status || '—'), h('td', {}, fmtMs(a.duration_ms)),
      h('td', { class: 'small' }, a.error || ''))))) : h('p', { class: 'muted' }, 'なし');
  await modal(`ログ #${l.id}`, h('div', {},
    h('dl', { class: 'kv' }, kv.map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)])),
    l.body_truncated ? h('p', { class: 'warn-text' }, '本文はサイズ上限で切り詰められています') : null,
    h('h2', {}, '試行履歴'), attempts,
    h('h2', {}, 'リクエスト'), h('pre', {}, pretty(l.request_body)),
    h('h2', {}, 'レスポンス'), h('pre', {}, pretty(l.response_body)),
    l.upstream_request_body ? [h('h2', {}, '上流へのリクエスト'), h('pre', {}, pretty(l.upstream_request_body))] : null), null, { wide: true });
}

route('logs', async () => {
  const [keys, aliases] = await Promise.all([api('GET', '/keys'), api('GET', '/aliases')]);
  const from = h('input', { type: 'datetime-local' });
  const to = h('input', { type: 'datetime-local' });
  const key = h('select', {}, h('option', { value: '' }, 'すべてのキー'), keys.data.map((k) => h('option', { value: k.id }, k.name)));
  const alias = h('select', {}, h('option', { value: '' }, 'すべてのエイリアス'), aliases.data.map((a) => h('option', { value: a.name }, a.name)));
  const status = h('select', {}, [['', 'すべて'], ['2xx', '2xx'], ['4xx', '4xx'], ['5xx', '5xx'], ['error', 'エラーのみ']].map(([v, l]) => h('option', { value: v }, l)));
  const session = h('input', { class: 'mono', placeholder: 'セッションID', title: 'x-opencode-session の値（完全一致）' });
  const q = h('input', { placeholder: '本文の部分一致' });
  const result = h('div', {});
  const params = () => {
    const p = new URLSearchParams();
    if (from.value) p.set('from', toISO(from.value));
    if (to.value) p.set('to', toISO(to.value));
    if (key.value) p.set('key_id', key.value);
    if (alias.value) p.set('alias', alias.value);
    if (status.value) p.set('status', status.value);
    if (session.value.trim()) p.set('session_id', session.value.trim());
    if (q.value.trim()) p.set('q', q.value.trim());
    return p;
  };
  let rows = [];
  const load = async (before) => {
    const p = params(); p.set('limit', '100'); if (before) p.set('before_id', before);
    const res = await guard(() => api('GET', '/logs?' + p));
    if (!res) return;
    rows = before ? rows.concat(res.data) : res.data;
    const more = res.data.length === 100 ? h('button', { onclick: () => load(res.next_before_id) }, 'さらに読み込む') : null;
    result.replaceChildren(logTable(rows, more));
  };
  const exportLink = h('a', { class: 'btn', href: '#', onclick: (e) => { e.preventDefault(); location.href = '/admin/api/logs/export?' + params(); } }, 'JSONL エクスポート');
  await load();
  return h('div', {},
    h('h1', {}, 'リクエストログ', h('span', { class: 'spacer' }), exportLink),
    h('form', { class: 'panel row', onsubmit: (e) => { e.preventDefault(); load(); } },
      h('span', { class: 'small muted' }, '期間'), from, '〜', to, key, alias, status, session, h('div', { class: 'grow' }, q),
      h('button', { class: 'primary', type: 'submit' }, '検索')),
    result);
});

// -------------------------------------------------------------- endpoints

// endpointGroups mirrors the public routes registered in internal/server and
// internal/api/*. auth: true means a virtual key is required.
const endpointGroups = [
  { title: 'OpenAI 互換', base: '/v1', note: '/v1 を付けないパス（例 /chat/completions）でも受け付けます。', rows: [
    ['POST', '/v1/chat/completions', 'チャット（stream 対応）', true],
    ['POST', '/v1/completions', 'テキスト補完', true],
    ['POST', '/v1/embeddings', '埋め込み', true],
    ['GET', '/v1/models', 'キーで使えるエイリアスの一覧', true],
    ['GET', '/v1/models/{model}', 'エイリアス1件', true]] },
  { title: 'Ollama 互換', base: '', note: 'モデル管理系（/api/pull、/api/push、/api/create、/api/copy、/api/delete、/api/blobs/）は常に 403 です。', rows: [
    ['POST', '/api/chat', 'チャット', true],
    ['POST', '/api/generate', 'テキスト生成', true],
    ['POST', '/api/embed', '埋め込み', true],
    ['POST', '/api/embeddings', '埋め込み（旧形式）', true],
    ['GET', '/api/tags', 'キーで使えるエイリアスの一覧', true],
    ['POST', '/api/show', 'モデル情報', true],
    ['GET', '/api/ps', 'ロード中のモデル', true],
    ['GET', '/api/version', 'バージョン', false],
    ['GET', '/', '「Ollama is running」を返す', false]] },
  { title: 'Anthropic 互換', base: '', note: 'Claude Code などでは ANTHROPIC_BASE_URL にこのベース URL を指定します。', rows: [
    ['POST', '/v1/messages', 'Messages API（stream 対応）', true],
    ['POST', '/v1/messages/count_tokens', 'トークン数', true]] },
  { title: 'LM Studio 互換', base: '', note: 'モデル一覧のみです（OpenCode の lmstudio プロバイダ向け）。', rows: [
    ['GET', '/api/v1/models', 'キーで使えるエイリアスの一覧', true]] },
  { title: 'LiteLLM 互換', base: '', note: 'モデル情報のみです（OpenCode の litellm プロバイダ向け。PDF 入力も伝えられます）。', rows: [
    ['GET', '/v1/model/info', 'キーで使えるエイリアスと対応機能の一覧', true]] },
  { title: 'その他', base: null, rows: [
    ['GET', '/healthz', 'ヘルスチェック', false],
    ['—', '/admin/', '管理画面', false],
    ['—', '/admin/api/...', '管理 REST API（ログインセッションが必要）', false]] },
];

// copyable shows text with a button that copies value (text itself by default).
function copyable(text, value = text) {
  return [h('code', { class: 'mono' }, text), h('button', { class: 'small', title: `${value} をコピー`, onclick: () => copy(value) }, 'コピー')];
}

route('endpoints', async () => {
  const origin = location.origin;
  const groups = endpointGroups.map((g) => h('div', { class: 'panel' },
    h('h2', { class: 'mt0' }, g.title),
    g.base !== null ? h('div', { class: 'row' }, h('span', { class: 'small muted' }, 'ベース URL:'), copyable(origin + g.base)) : null,
    g.note ? h('p', { class: 'muted small' }, g.note) : null,
    h('table', {}, h('thead', {}, h('tr', {}, ['メソッド', 'パス', '内容', '認証'].map((t) => h('th', {}, t)))),
      h('tbody', {}, g.rows.map(([m, path, desc, auth]) => h('tr', {},
        h('td', {}, badge(m)),
        h('td', {}, h('div', { class: 'row' }, copyable(path, origin + path.replace(/\.\.\.$/, '')))),
        h('td', {}, desc),
        h('td', {}, auth ? badge('キー必須', 'warn') : h('span', { class: 'muted small' }, '不要'))))))));
  const curl = [`curl ${origin}/v1/chat/completions`, '-H "Authorization: Bearer $LLMGW_KEY"',
    "-H 'Content-Type: application/json'",
    `-d '{"model":"<エイリアス名>","messages":[{"role":"user","content":"hello"}]}'`].join(' \\\n  ');
  return h('div', {},
    h('h1', {}, 'エンドポイント'),
    h('div', { class: 'panel' },
      h('p', { class: 'mt0' }, 'キーは ', h('code', { class: 'mono' }, 'Authorization: Bearer <key>'), ' または ',
        h('code', { class: 'mono' }, 'x-api-key: <key>'), ' ヘッダで送ります。model には', h('a', { href: '#/aliases' }, 'エイリアス'), '名を指定します。'),
      h('p', { class: 'muted small' }, 'URL はこの管理画面を開いているアドレスから作っています。リバースプロキシ経由などで利用者側のアドレスが異なる場合は読み替えてください。'),
      h('pre', {}, curl), h('div', { class: 'mt6' }, h('button', { class: 'small', onclick: () => copy(curl) }, 'curl をコピー'))),
    groups);
});

// --------------------------------------------------------------- settings

const settingDefs = [
  ['タイムアウト（全体デフォルト）', [
    ['connect_timeout_ms', '接続（秒）', 'sec'], ['queue_timeout_ms', 'キュー待ち（秒）', 'sec'],
    ['ttft_timeout_ms', '初回トークン TTFT（秒）', 'sec'], ['idle_timeout_ms', '無通信（秒）', 'sec'],
    ['max_duration_ms', '全体上限（秒）', 'sec'], ['keepalive_interval_ms', 'keepalive 間隔（秒）', 'sec'],
    ['fallback_on_ttft_timeout', 'TTFT タイムアウト時にフォールバック', 'bool']]],
  ['ログ', [
    ['log_retention_days', '保持期間（日、0=無期限）', 'int'], ['log_body_max_bytes', '本文サイズ上限（バイト）', 'int'],
    ['log_upstream_request', '上流へのリクエストも保存（デバッグ用）', 'bool']]],
  ['ヘルスチェック', [['health_check_interval_ms', '間隔（秒）', 'sec']]],
];

route('settings', async () => {
  const s = await api('GET', '/settings');
  const inputs = {};
  const sections = settingDefs.map(([title, defs]) => h('div', { class: 'panel' }, h('h2', { class: 'mt0' }, title),
    h('div', { class: 'grid2' }, defs.map(([key, label, kind]) => {
      const v = s.values[key], d = s.defaults[key];
      let inp;
      if (kind === 'bool') inp = h('input', { type: 'checkbox', checked: v });
      else inp = h('input', { type: 'number', min: 0, step: kind === 'sec' ? 'any' : '1', value: kind === 'sec' ? msToSec(v) : v });
      inputs[key] = { inp, kind };
      const hint = `既定: ${kind === 'sec' ? fmtDur(d) : kind === 'bool' ? (d ? 'オン' : 'オフ') : d}`;
      return kind === 'bool' ? h('label', { class: 'check field' }, inp, label, h('span', { class: 'muted small' }, hint)) : field(label, inp, hint);
    }))));
  const save = h('button', { class: 'primary', onclick: () => guard(async () => {
    const body = {};
    for (const [k, { inp, kind }] of Object.entries(inputs)) {
      if (kind === 'bool') body[k] = inp.checked;
      else if (inp.value !== '') body[k] = kind === 'sec' ? secToMs(inp.value) : parseInt(inp.value, 10);
    }
    await api('PATCH', '/settings', body);
    toast('保存しました');
  }) }, '設定を保存');
  const cur = h('input', { type: 'password', autocomplete: 'current-password' });
  const nw = h('input', { type: 'password', autocomplete: 'new-password' });
  const nw2 = h('input', { type: 'password', autocomplete: 'new-password' });
  const pw = state.mode === 'session' ? h('div', { class: 'panel' }, h('h2', { class: 'mt0' }, '管理者パスワード変更'),
    h('div', { class: 'grid2' }, field('現在のパスワード', cur), field('新しいパスワード（12文字以上）', nw), field('新しいパスワード（確認）', nw2)),
    h('button', { onclick: () => guard(async () => {
      if (nw.value !== nw2.value) throw new Error('確認用パスワードが一致しません');
      await api('POST', '/password', { current_password: cur.value, new_password: nw.value });
      cur.value = nw.value = nw2.value = ''; toast('パスワードを変更しました（他のセッションは失効）');
    }) }, '変更')) : h('p', { class: 'muted' }, '信頼ヘッダ経由でログインしているため、パスワード変更はできません。');
  const backup = h('div', { class: 'panel' }, h('h2', { class: 'mt0' }, 'バックアップ'),
    h('p', { class: 'muted small' }, '稼働中のまま、データベース全体（設定・キー・ログ）の一貫したコピーをダウンロードします。CLI では llmgw backup <path>。'),
    h('a', { class: 'btn', href: '/admin/api/backup' }, 'バックアップをダウンロード'));
  return h('div', {}, h('h1', {}, '設定', h('span', { class: 'spacer' }), save), sections, backup, pw,
    state.mode === 'session' ? passkeyPanel() : null);
});

// ----------------------------------------------------------------- admins

async function addAdmin() {
  const user = h('input', { autocomplete: 'off' });
  const pw = h('input', { type: 'password', autocomplete: 'new-password' });
  const pw2 = h('input', { type: 'password', autocomplete: 'new-password' });
  const ok = await modal('管理者を追加', h('div', {},
    field('ユーザー名', user, '空白を含まない64文字以内'), field('パスワード（12文字以上）', pw), field('パスワード（確認）', pw2)), [
    { label: 'キャンセル', value: false },
    { label: '追加', class: 'primary', action: () => guard(async () => {
      if (pw.value !== pw2.value) throw new Error('確認用パスワードが一致しません');
      await api('POST', '/admins', { username: user.value.trim(), password: pw.value });
      return true;
    }) }]);
  if (ok) { toast('管理者を追加しました'); render(); }
}

async function resetAdminPassword(u) {
  const pw = h('input', { type: 'password', autocomplete: 'new-password' });
  const pw2 = h('input', { type: 'password', autocomplete: 'new-password' });
  const ok = await modal(`「${u.username}」のパスワードを再設定`, h('div', {},
    h('p', { class: 'muted small' }, 'この管理者のログイン中のセッションはすべて無効になります。'),
    field('新しいパスワード（12文字以上）', pw), field('新しいパスワード（確認）', pw2)), [
    { label: 'キャンセル', value: false },
    { label: '再設定', class: 'primary', action: () => guard(async () => {
      if (pw.value !== pw2.value) throw new Error('確認用パスワードが一致しません');
      await api('POST', `/admins/${u.id}/password`, { new_password: pw.value });
      return true;
    }) }]);
  if (ok) toast('パスワードを再設定しました');
}

route('admins', async () => {
  const res = await api('GET', '/admins');
  const only = res.data.length <= 1;
  const rows = res.data.map((u) => {
    const self = state.mode === 'session' && u.username === state.user;
    return h('tr', {},
      h('td', {}, h('strong', {}, u.username), self ? [' ', badge('自分', 'ok')] : null),
      h('td', { class: 'small' }, fmtTime(u.created_at)),
      h('td', { class: 'small' }, fmtTime(u.updated_at)),
      h('td', {}, u.passkeys || '—'),
      h('td', { class: 'actions' },
        self ? h('a', { href: '#/settings', class: 'small' }, 'パスワード・パスキーは設定から') : [
          h('button', { class: 'small', onclick: () => resetAdminPassword(u) }, 'パスワード再設定'), ' ',
          u.passkeys ? [h('button', { class: 'small', onclick: async () => {
            if (await confirmDialog(`「${u.username}」のパスキー ${u.passkeys} 件をすべて削除し、ログイン中のセッションも無効にします。`, '削除')) {
              await guard(() => api('DELETE', `/admins/${u.id}/passkeys`)); render();
            } } }, 'パスキー削除'), ' '] : null,
          h('button', { class: 'small danger', disabled: only, title: only ? '最後の管理者は削除できません' : null, onclick: async () => {
            if (await confirmDialog(`管理者「${u.username}」を削除します。元に戻せません。`, '削除')) {
              await guard(() => api('DELETE', `/admins/${u.id}`)); render();
            } } }, '削除')]));
  });
  return h('div', {},
    h('h1', {}, '管理者', h('span', { class: 'spacer' }), h('button', { class: 'primary', onclick: addAdmin }, '+ 管理者を追加')),
    h('p', { class: 'muted small' }, '管理者はすべて同じ権限を持ちます。自分自身と最後の1人は削除できません。'),
    h('table', {}, h('thead', {}, h('tr', {}, ['ユーザー名', '作成', '更新', 'パスキー', ''].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows)));
});

// ------------------------------------------------------------------ audit

route('audit', async () => {
  const result = h('div', {});
  let rows = [];
  const load = async (before) => {
    const res = await api('GET', '/audit-logs?limit=100' + (before ? '&before_id=' + before : ''));
    rows = before ? rows.concat(res.data) : res.data;
    const more = res.data.length === 100 ? h('button', { onclick: () => guard(() => load(rows[rows.length - 1].id)) }, 'さらに読み込む') : '';
    result.replaceChildren(h('table', {}, h('thead', {}, h('tr', {}, ['日時', '操作者', '操作', '対象', '詳細', 'IP'].map((t) => h('th', {}, t)))),
      h('tbody', {}, rows.map((e) => h('tr', {}, h('td', { class: 'small' }, fmtTime(e.created_at)), h('td', {}, e.actor),
        h('td', {}, badge(e.action, e.action.includes('failure') ? 'err' : '')), h('td', { class: 'small' }, e.target_type ? `${e.target_type} #${e.target_id || ''}` : '—'),
        h('td', { class: 'mono small' }, e.detail ? JSON.stringify(e.detail) : ''), h('td', { class: 'small' }, e.client_ip || ''))))), more);
  };
  await load();
  return h('div', {}, h('h1', {}, '監査ログ'), result);
});

// ------------------------------------------------------------------- boot

window.addEventListener('hashchange', render);
document.addEventListener('DOMContentLoaded', async () => {
  document.getElementById('logout').addEventListener('click', async () => {
    await guard(() => api('POST', '/logout')); state.csrf = ''; showLogin();
  });
  try {
    setSession(await api('GET', '/session'));
    render();
  } catch (e) {
    if (!(e instanceof APIError && e.status === 401)) toast(e.message, true);
  }
});

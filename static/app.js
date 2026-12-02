'use strict';
/* =========================================================================
   Task Crumb frontend — talks to the local server over JSON.
   Sections:
     1. utils            6. drag & drop          11. flip display
     2. api / refresh    7. capture + heuristic  12. focus timer + mindful clock
     3. rendering        8. decomposer modal     13. overlay UI
     4. task actions     9. settings/sql/data    14. keyboard
     5. undo + toasts   10. audio engine         15. boot
   ========================================================================= */

// -------------------------------------------------------------------------
// 1. UTILS
// -------------------------------------------------------------------------
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const COLS = ['inbox', 'next', 'focus', 'done'];
const COLORS = ['amber', 'cyan', 'emerald', 'violet', 'rose'];
const THEMES = ['coral', 'amber', 'cyan', 'mint', 'violet', 'mono'];
const ESC_MAP = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ESC_MAP[c]);
const pad = n => String(n).padStart(2, '0');
const nowIso = () => new Date().toISOString();
const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));

const state = {
  board: null,
  settings: null,
  groups: { inbox: [], quick: [], next: [], focus: [], done: [], someday: [] },
  selectedId: null,
  color: 'amber',
  quickCapture: false, // capture toggle: new stickies go to Quick Wins
  modalTaskId: null,
  shrinkIdx: 0,
  undo: null,
  serverDown: false,
  prompt: null, // overlay prompt after time-up / step-done
  historyScope: 'archived',
};

function fmtDur(sec) {
  sec = Math.round(sec || 0);
  if (sec <= 0) return '0m';
  if (sec < 60) return '<1m';
  const m = Math.round(sec / 60);
  return m < 60 ? `${m}m` : `${Math.floor(m / 60)}h ${pad(m % 60)}m`;
}

function fmtWhen(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  const day = new Date(d); day.setHours(0, 0, 0, 0);
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const diff = Math.round((today - day) / 86400000);
  if (diff === 0) return `Today ${time}`;
  if (diff === 1) return `Yesterday ${time}`;
  return `${d.toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short' })} ${time}`;
}

function fmtAgo(iso) {
  const s = (Date.now() - new Date(iso).getTime()) / 1000;
  if (s < 90) return 'just now';
  if (s < 3600) return `${Math.round(s / 60)}m ago`;
  if (s < 172800) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

function fmtBytes(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1048576) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1048576).toFixed(1)} MB`;
}

const reducedMotion = () =>
  !!state.settings?.reduce_motion || matchMedia('(prefers-reduced-motion: reduce)').matches;

const findTask = id => state.board?.tasks.find(t => t.id === id) || null;
const firstOpenStep = t => t?.steps.find(s => !s.is_done) || null;
const isQuick = id => findTask(id)?.status === 'quick';
const daysSince = iso => Math.max(0, (Date.now() - new Date(iso).getTime()) / 86400000);

/** Quick Wins that have waited longest come first — that's the whole point of the strip. */
const oldestQuick = (excludeId = null) =>
  [...state.groups.quick].filter(t => t.id !== excludeId)
    .sort((a, b) => a.status_changed_at.localeCompare(b.status_changed_at))[0] || null;

/** Age level of a Quick Win: '' (fresh) → 'warm' (≥ nag days) → 'hot' (≥ 2× nag days). */
function quickAge(t) {
  const nag = state.settings?.quick_nag_days ?? 2;
  const d = daysSince(t.status_changed_at);
  return { days: d, level: d >= nag * 2 ? 'hot' : d >= nag ? 'warm' : '' };
}

/** Wrap async handlers so a failed request never becomes an unhandled rejection. */
const safe = fn => (...args) => Promise.resolve(fn(...args)).catch(err => { if (!err?.shown) console.error(err); });

// -------------------------------------------------------------------------
// 2. API / REFRESH
// -------------------------------------------------------------------------
async function api(method, path, body) {
  const init = { method, headers: {} };
  if (method !== 'GET') init.headers['X-Task-Crumb'] = '1';
  if (body instanceof ArrayBuffer) {
    init.body = body;
    init.headers['Content-Type'] = 'application/octet-stream';
  } else if (body !== undefined) {
    init.body = JSON.stringify(body);
    init.headers['Content-Type'] = 'application/json';
  }
  let res;
  try {
    res = await fetch(path, init);
  } catch (err) {
    setServerDown(true);
    err.shown = true;
    throw err;
  }
  setServerDown(false);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    const err = new Error(data.error || `${res.status} ${res.statusText}`);
    err.shown = true;
    toast(`⚠ ${err.message}`, 'rose');
    throw err;
  }
  return data;
}

let retryTimer = null;
function setServerDown(down) {
  if (down === state.serverDown) return;
  state.serverDown = down;
  $('#server-banner').classList.toggle('hidden', !down);
  if (down && !retryTimer) {
    retryTimer = setInterval(() => safe(refresh)(), 4000);
  } else if (!down && retryTimer) {
    clearInterval(retryTimer);
    retryTimer = null;
  }
}

async function refresh() {
  const data = await api('GET', '/api/board');
  state.board = data;
  applySettings(data.settings);
  if (data.auto_someday?.length) {
    const ids = data.auto_someday.map(t => t.id);
    toast(`🌙 ${ids.length} untouched brain-dump item${ids.length > 1 ? 's' : ''} drifted to Someday. Parked, not failed.`, 'sky', {
      label: 'Undo',
      fn: () => moveMany(ids, 'inbox'),
    });
  }
  render();
}

/** Mutate then re-render from the server's truth. */
async function act(method, path, body) {
  const r = await api(method, path, body);
  await refresh();
  return r;
}

async function moveMany(ids, status) {
  for (const id of ids) await api('POST', `/api/tasks/${id}/move`, { status });
  await refresh();
}

// -------------------------------------------------------------------------
// 3. RENDERING
// -------------------------------------------------------------------------
function render() {
  const b = state.board;
  if (!b) return;
  const g = { inbox: [], quick: [], next: [], focus: [], done: [], someday: [] };
  for (const t of b.tasks) (g[t.status] ||= []).push(t);
  state.groups = g;
  if (state.selectedId && !findTask(state.selectedId)) state.selectedId = null;

  const cap = b.settings.next_cap;
  $('#count-inbox').textContent = g.inbox.length;
  const nextCount = $('#count-next');
  nextCount.textContent = `${g.next.length} / ${cap}`;
  nextCount.classList.toggle('over', g.next.length > cap);
  $('#cap-note').textContent = `WIP cap ${cap}`;
  $('#wip-warning').classList.toggle('hidden', g.next.length <= cap);
  $('#count-focus').textContent = `${g.focus.length} / 1`;
  $('#count-done').textContent = g.done.length;

  const empties = {
    inbox: 'Brain clear. Dump noisy thoughts above whenever they pop up.',
    next: `Drag up to ${cap} tiny-step stickies here for today's queue.`,
    focus: 'Drop ONE sticky here, then hit ▶ on its first step.',
    done: 'Completed stickies land here. Feed the dopamine pile.',
  };
  for (const col of COLS) {
    const el = $(`#col-${col}`);
    el.innerHTML = g[col].length ? g[col].map(cardHtml).join('') : `<div class="empty">${empties[col]}</div>`;
  }
  renderQuick(g.quick);
  renderSomeday(g.someday);
  renderUpcoming(b.upcoming || []);
  renderStats(b.stats, b.status);
  updateMini();
  if (state.modalTaskId) renderDecomp();
  if (!$('#modal-review').classList.contains('hidden')) safe(loadReview)();
  if (!$('#modal-history').classList.contains('hidden')) safe(loadHistory)();
  if (!$('#flip-overlay').classList.contains('hidden')) renderOverlay();
}

function cardHtml(t) {
  const isDone = t.status === 'done';
  const steps = t.steps;
  const doneN = steps.filter(s => s.is_done).length;
  const total = steps.length;
  const open = steps.filter(s => !s.is_done);
  const first = open[0];
  const pct = total ? Math.round((doneN / total) * 100) : 0;
  const tilt = `tilt-${(t.id % 4) + 1}`;
  const cls = [
    'card', `sticky-${t.color}`, isDone ? 'is-done' : tilt,
    state.selectedId === t.id ? 'selected' : '',
    T.taskId === t.id && (T.running || T.sessionStart) ? 'timing' : '',
  ].join(' ');
  const mins = state.settings?.timer_minutes ?? 5;

  const moves = isDone
    ? `<button class="mv" data-action="move" data-to="inbox" title="Reopen">↩ Reopen</button>`
    : [
        t.status !== 'next' ? `<button class="mv" data-action="move" data-to="next" title="Queue in Next Tiny Step (2)">→ Next</button>` : '',
        t.status !== 'focus' ? `<button class="mv mv-focus" data-action="move" data-to="focus" title="Make this THE task (3)">⚡ Focus</button>` : '',
        `<button class="mv mv-done" data-action="move" data-to="done" title="Complete (4)">✓ Done</button>`,
      ].join('');

  let body;
  if (isDone) {
    body = `<div class="done-line">✓ ${esc(fmtWhen(t.completed_at))}${total ? ` · ${doneN}/${total} steps` : ''}</div>`;
  } else {
    const knob = first
      ? `<div class="doorknob-body">
           <p>${esc(first.step_text)}</p>
           <button class="play" data-action="timer-step" data-step="${first.id}" title="Start ${mins}m flip timer for this step">▶ ${mins}m</button>
           <button class="mv mv-done" data-action="step-done" data-step="${first.id}" title="Tick off (X)">✓</button>
         </div>`
      : total
        ? `<p class="none">All micro-steps done 🎉 — hit ✓ Done to bank it.</p>`
        : `<p class="none">No step yet. <button class="linkish" data-action="open">Add a tiny one</button></p>`;
    const then = open.slice(1, 4);
    body = `
      <div class="doorknob">
        <div class="doorknob-head"><span>⚡ First 2-min step</span><button class="linkish" data-action="open">Stuck? Shrink</button></div>
        ${knob}
      </div>
      ${total > 1 ? `
        <div class="progress-meta"><span>Micro-steps ${doneN}/${total}</span><span>${pct}%</span></div>
        <div class="bar"><i style="width:${pct}%"></i></div>` : ''}
      ${then.length ? `<div class="steps-preview">
        ${then.map(s => `
          <div class="step-line">
            <label><input type="checkbox" data-step-toggle="${s.id}" /><span>${esc(s.step_text)}</span></label>
            <button class="play sm" data-action="timer-step" data-step="${s.id}" title="Start timer for this step">▶</button>
          </div>`).join('')}
        ${open.length > 4 ? `<button class="more" data-action="open">+ ${open.length - 4} more…</button>` : ''}
      </div>` : ''}`;
  }

  return `
    <article class="${cls}" draggable="true" data-id="${t.id}">
      <div class="card-top"><span class="card-id">#${t.id}${t.repeat ? ` <span class="badge-repeat" title="Repeats ${esc(t.repeat)}">↻ ${esc(t.repeat)}</span>` : ''}</span><div class="card-moves">${moves}</div></div>
      <h3 class="card-title">${esc(t.title)}</h3>
      ${body}
      <div class="card-foot">
        <button data-action="open" title="Break down (S)">🪓 Break down (${total})</button>
        ${t.spent_seconds > 0 ? `<span class="spent" title="Focus time logged">⏱ ${esc(fmtDur(t.spent_seconds))}</span>` : ''}
        <button class="del" data-action="delete" title="Delete (Del) — undoable">✕</button>
      </div>
    </article>`;
}

function fmtDays(d) {
  if (d < 1) return 'today';
  const n = Math.floor(d);
  return `${n}d`;
}

function quickHtml(t) {
  const { days, level } = quickAge(t);
  const mins = state.settings?.quick_minutes ?? 5;
  const step = firstOpenStep(t);
  const ageText = level === 'hot' ? `🔥 waiting ${fmtDays(days)}` : level === 'warm' ? `waiting ${fmtDays(days)}` : fmtDays(days);
  const cls = [
    'card', 'qcard', level ? `q-${level}` : '',
    state.selectedId === t.id ? 'selected' : '',
    T.taskId === t.id && (T.running || T.sessionStart) ? 'timing' : '',
  ].join(' ');
  return `
    <article class="${cls}" draggable="true" data-id="${t.id}">
      <div class="q-row">
        <h3 class="q-title">${esc(t.title)}</h3>
        <button class="play" data-action="quick-start" title="Do the whole thing on a ${mins}-minute timer (T)">▶ ${mins}m</button>
        <button class="mv mv-done" data-action="move" data-to="done" title="Done (4)">✓</button>
      </div>
      <div class="q-meta">
        <span class="age ${level ? `age-${level}` : ''}" title="In Quick Wins since ${esc(fmtWhen(t.status_changed_at))}">${esc(ageText)}</span>
        ${t.repeat ? `<span class="badge-repeat" title="Repeats ${esc(t.repeat)}">↻ ${esc(t.repeat)}</span>` : ''}
        ${step ? `<span class="q-step" title="${esc(step.step_text)}">· ${esc(short(step.step_text, 40))}</span>` : ''}
        <span class="grow"></span>
        ${t.spent_seconds > 0 ? `<span class="spent" title="Time logged">⏱ ${esc(fmtDur(t.spent_seconds))}</span>` : ''}
        <button data-action="move" data-to="inbox" title="Turned out bigger than 10 minutes → Brain Dump (1)">↩ bigger</button>
        <button class="del" data-action="delete" title="Delete (Del) — undoable">✕</button>
      </div>
    </article>`;
}

function renderQuick(list) {
  const el = $('#col-quick');
  el.innerHTML = list.length
    ? list.map(quickHtml).join('')
    : `<div class="empty">No quick wins waiting. Tick “⚡ ≤10m” (or Shift+Enter) when you capture a 5-minute thing.</div>`;
  const ages = list.map(quickAge);
  const hot = ages.filter(a => a.level === 'hot').length;
  const oldest = list.length ? Math.max(...ages.map(a => a.days)) : 0;
  const count = $('#count-quick');
  count.textContent = list.length;
  count.classList.toggle('hot', hot > 0);
  $('#btn-blitz').disabled = !list.length;
  const mins = state.settings?.quick_minutes ?? 5;
  $('#quick-note').textContent = !list.length
    ? 'Whole task fits in one short timer. These never drift away — they get louder.'
    : oldest >= 1
      ? `Oldest has waited ${fmtDays(oldest)} — that's ${fmtDays(oldest)} of carrying a ${mins}-minute thing. Blitz it.`
      : `${list.length} × ~${mins}m ≈ ${list.length * mins} min to clear the strip.`;
}

function renderSomeday(list) {
  $('#count-someday').textContent = list.length;
  const days = state.settings?.someday_days ?? 7;
  $('#someday-note').textContent = days > 0
    ? `Brain-dump items untouched for ${days} days drift here. No guilt — they're parked, not failed.`
    : 'Auto-drift is off. Drag stickies here (or press 0) to park them.';
  const el = $('#someday-list');
  el.innerHTML = list.length
    ? list.map(t => `
        <div class="someday-item" data-id="${t.id}">
          <span class="t" title="${esc(t.title)}">${esc(t.title)}</span>
          <button data-action="move" data-to="inbox" title="Back to Brain Dump">↩ Dump</button>
          <button data-action="move" data-to="next" title="Queue in Next">→ Next</button>
          <button class="del" data-action="delete" title="Delete (undoable)">✕</button>
        </div>`).join('')
    : `<div class="dim small mono">Nothing parked.</div>`;
}

function renderUpcoming(list) {
  const wrap = $('#upcoming');
  wrap.classList.toggle('hidden', !list.length);
  $('#count-upcoming').textContent = list.length;
  $('#upcoming-list').innerHTML = list.map(t => `
    <div class="someday-item" data-id="${t.id}">
      <span class="upcoming-date">${esc(t.available_on)}</span>
      <span class="t" title="${esc(t.title)}">${esc(t.title)}</span>
      <span class="badge-repeat">↻ ${esc(t.repeat || '')}</span>
      <button data-action="surface" title="Bring onto the board today">↗ Now</button>
      <button class="del" data-action="delete" title="Delete (undoable)">✕</button>
    </div>`).join('');
}

function renderStats(s, status) {
  const streak = s.streak_days > 0
    ? `<span class="stat hot" title="Consecutive days with at least one completion">🔥 <b>${s.streak_days}</b>-day streak</span>`
    : `<span class="stat" title="Finish anything today to start a streak">🌱 fresh start</span>`;
  $('#stats').innerHTML = `
    ${streak}
    <span class="stat good">✓ <b>${s.done_today}</b> today</span>
    <span class="stat"><b>${s.steps_today}</b> step${s.steps_today === 1 ? '' : 's'}</span>
    ${s.quick_today ? `<span class="stat" title="Quick Wins banked today">⚡ <b>${s.quick_today}</b> quick</span>` : ''}
    <span class="stat"><b>${s.done_week}</b> this week</span>
    <span class="stat" title="Focus timer time logged today">⏱ <b>${esc(fmtDur(s.focus_seconds_today))}</b> focused</span>`;

  const pill = $('#btn-backup-pill');
  if (!status.backup_dir) {
    $('#backup-text').textContent = '💾 in-memory';
    pill.classList.add('warn');
  } else if (!status.last_backup) {
    $('#backup-text').textContent = '💾 no backup yet';
    pill.classList.add('warn');
  } else {
    $('#backup-text').textContent = `💾 ${fmtAgo(status.last_backup)}`;
    pill.classList.toggle('warn', Date.now() - new Date(status.last_backup) > 48 * 3600 * 1000);
  }
}

function select(id, scroll = false) {
  state.selectedId = id;
  $$('.card.selected').forEach(c => c.classList.remove('selected'));
  const card = id && $(`.card[data-id="${id}"]`);
  if (card) {
    card.classList.add('selected');
    if (scroll) card.scrollIntoView({ block: 'nearest', behavior: reducedMotion() ? 'auto' : 'smooth' });
  }
}

// -------------------------------------------------------------------------
// 4. TASK ACTIONS
// -------------------------------------------------------------------------
async function createTask(title, firstStep, color, quick = false, repeat = '') {
  const clean = title.trim();
  if (!clean) return;
  // A quick win is already tiny: no auto-generated "first step" unless you typed one.
  const steps = quick ? (firstStep.trim() ? [firstStep.trim()] : []) : [firstStep.trim() || autoStart(clean)];
  const body = { title: clean, color, steps, status: quick ? 'quick' : 'inbox' };
  if (repeat) body.repeat = repeat;
  const r = await api('POST', '/api/tasks', body);
  state.selectedId = r.id;
  await refresh();
  toast(quick ? '⚡ Quick win added — it stays in sight until it’s done.' : '⚡ Sticky dropped into Brain Dump', quick ? 'emerald' : 'amber');
}

async function moveTask(id, status, index) {
  const t = findTask(id);
  if (!t) return;
  if (t.status === status && index === undefined) return;
  const r = await api('POST', `/api/tasks/${id}/move`, index === undefined ? { status } : { status, index });
  const undo = async () => {
    if (r.spawned_id) {
      await api('POST', `/api/tasks/${r.spawned_id}/delete`);
      await api('PATCH', `/api/tasks/${id}`, { repeat: r.repeat, repeat_target: r.repeat_target });
    }
    await api('POST', `/api/tasks/${id}/move`, { status: r.from, index: r.from_index });
    for (const b of r.bumped) await api('POST', `/api/tasks/${b}/move`, { status: 'focus' });
    await refresh();
  };
  setUndo(`move #${id}`, undo);
  await refresh();
  if (r.bumped.length) toast('Single-thread focus: the previous sticky went back to the top of Next.', 'sky');
  if (status === 'done' && r.from !== 'done') {
    const msg = r.spawned_id
      ? `🎉 Banked! Next ${r.repeat} routine scheduled for ${r.available_on}.`
      : `🎉 Dopamine hit! #${id} banked.`;
    toast(msg, 'emerald', { label: 'Undo', fn: undo });
    if (T.taskId === id) await finishSession(true);
  }
}

async function deleteTask(id) {
  const t = findTask(id) || state.board?.upcoming?.find(x => x.id === id) || null;
  if (!t) return;
  await api('POST', `/api/tasks/${id}/delete`);
  if (state.selectedId === id) state.selectedId = null;
  if (state.modalTaskId === id) closeModal('modal-decomp');
  const undo = () => act('POST', `/api/tasks/${id}/restore`);
  setUndo(`delete #${id}`, undo);
  await refresh();
  toast(`Deleted “${t.title.slice(0, 40)}”`, 'rose', { label: 'Undo', fn: undo });
}

async function archiveDone() {
  const r = await api('POST', '/api/tasks/archive-done');
  if (!r.ids.length) return toast('Nothing to archive.', 'sky');
  const undo = () => act('POST', '/api/tasks/unarchive', { ids: r.ids });
  setUndo('archive', undo);
  await refresh();
  toast(`Archived ${r.ids.length} — still counted in your stats.`, 'emerald', { label: 'Undo', fn: undo });
}

async function trimNext() {
  const r = await api('POST', '/api/tasks/trim-next');
  const undo = () => moveMany(r.ids, 'next');
  setUndo('trim', undo);
  await refresh();
  toast(`Moved ${r.ids.length} back to Brain Dump to protect focus.`, 'sky', { label: 'Undo', fn: undo });
}

async function setStepDone(stepId, done) {
  const r = await api('PATCH', `/api/steps/${stepId}`, { is_done: done });
  setUndo('step', () => act('PATCH', `/api/steps/${stepId}`, { is_done: !done }));
  if (done && T.stepId === stepId) await finishSession(true);
  await refresh();
  if (done && r.remaining === 0) {
    const t = findTask(r.task_id);
    if (t && t.status !== 'done') {
      toast('All micro-steps done! Bank the whole sticky?', 'emerald', { label: '✓ Move to Done', fn: () => moveTask(t.id, 'done') });
    }
  }
}

// -------------------------------------------------------------------------
// 5. UNDO + TOASTS
// -------------------------------------------------------------------------
function setUndo(label, fn) {
  state.undo = { label, fn };
}

async function runUndo() {
  const u = state.undo;
  if (!u) return toast('Nothing to undo.', 'sky');
  state.undo = null;
  await u.fn();
  toast(`↩ Undone (${u.label})`, 'sky');
}

function toast(message, tone = 'amber', action = null) {
  const el = document.createElement('div');
  el.className = `toast t-${tone}`;
  const span = document.createElement('span');
  span.textContent = message;
  el.append(span);
  if (action) {
    const btn = document.createElement('button');
    btn.textContent = action.label;
    btn.addEventListener('click', safe(async () => {
      el.remove();
      if (state.undo?.fn === action.fn) state.undo = null;
      await action.fn();
    }));
    el.append(btn);
  }
  $('#toasts').append(el);
  setTimeout(() => {
    el.classList.add('out');
    setTimeout(() => el.remove(), 300);
  }, action ? 8000 : 3200);
}

// -------------------------------------------------------------------------
// 6. DRAG & DROP (with in-column ordering)
// -------------------------------------------------------------------------
let dragId = null;
const marker = Object.assign(document.createElement('div'), { className: 'drop-marker' });

function dropIndex(list, x, y) {
  const cards = $$('.card:not(.dragging)', list);
  const grid = list.classList.contains('q-list'); // Quick Wins wrap in rows: use x within a row
  const idx = cards.findIndex(c => {
    const r = c.getBoundingClientRect();
    return grid ? y < r.top || (y <= r.bottom && x < r.left + r.width / 2) : y < r.top + r.height / 2;
  });
  return { idx: idx < 0 ? cards.length : idx, cards, grid };
}

function initDragDrop() {
  document.addEventListener('dragstart', e => {
    const card = e.target.closest?.('.card');
    if (!card) return;
    dragId = Number(card.dataset.id);
    card.classList.add('dragging');
    e.dataTransfer.setData('text/plain', String(dragId));
    e.dataTransfer.effectAllowed = 'move';
  });
  document.addEventListener('dragend', () => {
    dragId = null;
    $$('.dragging').forEach(c => c.classList.remove('dragging'));
    $$('.drag-over').forEach(c => c.classList.remove('drag-over'));
    marker.remove();
  });

  $$('.drop-col').forEach(col => {
    col.addEventListener('dragover', e => {
      if (dragId == null) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      col.classList.add('drag-over');
      const list = $('.col-list, .q-list', col);
      if (!list) return;
      const { idx, cards, grid } = dropIndex(list, e.clientX, e.clientY);
      if (grid) return; // a marker would become a grid cell; the strip highlight is enough
      if (cards[idx]) list.insertBefore(marker, cards[idx]);
      else list.append(marker);
    });
    col.addEventListener('dragleave', e => {
      if (!col.contains(e.relatedTarget)) {
        col.classList.remove('drag-over');
        marker.remove();
      }
    });
    col.addEventListener('drop', safe(async e => {
      e.preventDefault();
      col.classList.remove('drag-over');
      const id = Number(e.dataTransfer.getData('text/plain')) || dragId;
      const list = $('.col-list, .q-list', col);
      const index = list ? dropIndex(list, e.clientX, e.clientY).idx : undefined;
      marker.remove();
      if (id) await moveTask(id, col.dataset.col, index);
    }));
  });
}

// -------------------------------------------------------------------------
// 7. CAPTURE + FRICTION-BREAKER HEURISTIC
// -------------------------------------------------------------------------
const short = (s, n = 32) => (s.length > n ? `${s.slice(0, n)}…` : s);

// Whole-word matching: "prepare" no longer looks like a PR, "doctor" no longer looks like docs.
const START_RULES = [
  [/\b(write|blog|post|draft|essay|article|docs?|documentation|readme|outline)\b/i,
    t => `Create a blank file and write 1 terrible headline for “${short(t, 28)}”`],
  [/\b(fix|bug|debug|pr|review|investigate|error|incident|flaky)\b/i,
    () => 'Open the exact file/PR/log and read only the first 15 lines'],
  [/\b(e-?mail|reply|respond|message|slack|text|dm)\b/i,
    () => 'Open a draft, type “Hi — quick update:”, and stop there'],
  [/\b(call|phone|ring)\b/i,
    () => 'Find the number and put it on screen — dialling is step 2'],
  [/\b(clean|tidy|organi[sz]e|declutter|laundry|dishes)\b/i,
    () => 'Set a 2-minute timer and put away just 3 things'],
  [/\b(pay|bill|invoice|tax(es)?|bank|refund|insurance)\b/i,
    () => 'Open the portal/app and log in — nothing else'],
  [/\b(book|schedule|appointment|doctor|dentist|reservation)\b/i,
    t => `Open the booking page/contact for “${short(t, 24)}” and find one free slot`],
  [/\b(learn|study|read|course|watch)\b/i,
    () => 'Open the material and read/watch for 2 minutes only'],
  [/\b(deploy|terraform|kubectl|helm|ansible|upgrade|migrate)\b/i,
    () => 'Open a terminal in the repo and run the read-only command (plan/diff/status)'],
];

function autoStart(title) {
  for (const [rx, fn] of START_RULES) if (rx.test(title)) return fn(title);
  return `Open the single tool/tab needed for “${short(title)}” and do 30 seconds of setup`;
}

const SHRINK_PROMPTS = [
  "Don't do the task. Just open the file/app and put your cursor on line 1.",
  'Set a 120-second timer and write an intentionally messy rough draft.',
  'Name the file or create the folder — zero content required yet.',
  'Read only the first paragraph/error message and highlight 1 keyword.',
  'Put your phone in another room, take 1 sip of water, and do just the first 60 seconds.',
  'Say out loud what the very first physical movement is. Do only that.',
  'Stand up and walk to where the task happens. That counts.',
];

function initCapture() {
  renderSwatches($('#capture-swatches'), state.color, c => {
    state.color = c;
    renderSwatches($('#capture-swatches'), c, null);
  });
  const submit = safe(async quick => {
    const title = $('#in-title'), step = $('#in-step'), rep = $('#in-repeat');
    if (!title.value.trim()) return title.focus();
    await createTask(title.value, step.value, state.color, quick, rep.value); // throws → text is kept
    title.value = '';
    step.value = '';
    rep.value = '';
    title.focus();
  });
  $('#capture-form').addEventListener('submit', e => {
    e.preventDefault();
    submit(state.quickCapture);
  });
  // Shift+Enter = capture this one as a Quick Win, whatever the toggle says.
  $('#capture-form').addEventListener('keydown', e => {
    if (e.key === 'Enter' && e.shiftKey) {
      e.preventDefault();
      submit(true);
    }
  });
  $('#in-quick').addEventListener('click', () => setQuickCapture(!state.quickCapture));
}

function setQuickCapture(on) {
  state.quickCapture = on;
  $('#in-quick').setAttribute('aria-pressed', String(on));
  $('#in-title').placeholder = on
    ? 'Quick win — the WHOLE thing takes ≤10 minutes…'
    : 'Brain dump a daunting task… (/ or N)';
  $('#in-step').placeholder = on
    ? 'Optional: first move (quick wins don’t need one)'
    : 'Tiny 2-min physical action (blank = auto)';
}

function renderSwatches(el, current, onPick) {
  el.innerHTML = COLORS.map(c =>
    `<button type="button" class="swatch sw-${c} ${c === current ? 'on' : ''}" data-color="${c}" role="radio" aria-checked="${c === current}" title="${c}"></button>`).join('');
  if (onPick) {
    el.onclick = e => {
      const b = e.target.closest('[data-color]');
      if (b) onPick(b.dataset.color);
    };
  }
}

// -------------------------------------------------------------------------
// 8. DECOMPOSER MODAL
// -------------------------------------------------------------------------
const modalStack = [];

function openModal(id) {
  $(`#${id}`).classList.remove('hidden');
  if (!modalStack.includes(id)) modalStack.push(id);
}

function closeModal(id) {
  $(`#${id}`).classList.add('hidden');
  const i = modalStack.indexOf(id);
  if (i >= 0) modalStack.splice(i, 1);
  if (id === 'modal-decomp') state.modalTaskId = null;
}

function closeTopModal() {
  const id = modalStack.at(-1);
  if (!id) return false;
  closeModal(id);
  return true;
}

function openDecomp(id) {
  if (!findTask(id)) return;
  state.modalTaskId = id;
  state.shrinkIdx = 0;
  renderDecomp();
  openModal('modal-decomp');
  $('#add-step-input').focus();
}

function shrinkSuggestions(t) {
  return [autoStart(t.title), ...SHRINK_PROMPTS];
}

function renderDecomp() {
  const t = findTask(state.modalTaskId);
  if (!t) return closeModal('modal-decomp');
  const title = $('#decomp-title');
  if (document.activeElement !== title) title.value = t.title;
  const sugg = shrinkSuggestions(t);
  $('#shrink-text').textContent = `“${sugg[state.shrinkIdx % sugg.length]}”`;
  const first = firstOpenStep(t);
  const knob = $('#doorknob-input');
  if (document.activeElement !== knob) knob.value = first?.step_text || '';
  knob.placeholder = first ? '' : 'No open step — type one and press Update';
  const doneN = t.steps.filter(s => s.is_done).length;
  $('#decomp-progress').textContent = `${doneN}/${t.steps.length} done`;
  $('#decomp-steps').innerHTML = t.steps.length
    ? t.steps.map(s => `
        <div class="dstep ${s.is_done ? 'done' : ''} ${first && s.id === first.id ? 'first' : ''}" data-step="${s.id}">
          <input type="checkbox" ${s.is_done ? 'checked' : ''} data-dact="toggle" />
          <span class="txt" title="Double-click to edit">${esc(s.step_text)}</span>
          <div class="tools">
            ${s.is_done ? '' : `<button data-dact="play" title="Flip timer for this step">▶</button>`}
            <button data-dact="up" title="Move up">↑</button>
            <button data-dact="down" title="Move down">↓</button>
            <button class="del" data-dact="del" title="Delete step (undoable)">✕</button>
          </div>
        </div>`).join('')
    : `<p class="dim small mono">No steps yet. Add tiny 2-minute physical actions below.</p>`;
  renderSwatches($('#decomp-swatches'), t.color, safe(c => act('PATCH', `/api/tasks/${t.id}`, { color: c })));
  const rep = $('#decomp-repeat'), repTarget = $('#decomp-repeat-target');
  rep.value = t.repeat || '';
  repTarget.value = t.repeat_target || (t.status === 'quick' ? 'quick' : 'next');
  repTarget.disabled = !t.repeat;
}

function initDecomp() {
  $('#shrink-another').addEventListener('click', () => { state.shrinkIdx++; renderDecomp(); });
  $('#shrink-apply').addEventListener('click', safe(async () => {
    const t = findTask(state.modalTaskId);
    if (!t) return;
    const text = $('#shrink-text').textContent.replace(/^“|”$/g, '');
    const first = firstOpenStep(t);
    await act('POST', `/api/tasks/${t.id}/steps`, first ? { text, before_step_id: first.id } : { text });
    state.shrinkIdx++;
    toast('⚡ New microscopic first step inserted.', 'amber');
  }));
  $('#doorknob-form').addEventListener('submit', safe(async e => {
    e.preventDefault();
    const t = findTask(state.modalTaskId);
    const text = $('#doorknob-input').value.trim();
    if (!t || !text) return;
    const first = firstOpenStep(t);
    if (first) await act('PATCH', `/api/steps/${first.id}`, { text });
    else await act('POST', `/api/tasks/${t.id}/steps`, { text });
    $('#doorknob-input').blur();
    toast('Updated the 2-minute doorknob.', 'sky');
  }));
  $('#add-step-form').addEventListener('submit', safe(async e => {
    e.preventDefault();
    const input = $('#add-step-input');
    const text = input.value.trim();
    if (!text || !state.modalTaskId) return;
    input.value = '';
    await act('POST', `/api/tasks/${state.modalTaskId}/steps`, { text });
  }));
  $('#decomp-title').addEventListener('change', safe(async e => {
    const v = e.target.value.trim();
    if (v && state.modalTaskId) await act('PATCH', `/api/tasks/${state.modalTaskId}`, { title: v });
  }));
  $('#decomp-repeat').addEventListener('change', safe(async e => {
    if (!state.modalTaskId) return;
    await act('PATCH', `/api/tasks/${state.modalTaskId}`, { repeat: e.target.value });
  }));
  $('#decomp-repeat-target').addEventListener('change', safe(async e => {
    if (!state.modalTaskId) return;
    await act('PATCH', `/api/tasks/${state.modalTaskId}`, { repeat_target: e.target.value });
  }));
  $('#decomp-delete').addEventListener('click', safe(() => state.modalTaskId && deleteTask(state.modalTaskId)));

  const list = $('#decomp-steps');
  list.addEventListener('click', safe(async e => {
    const btn = e.target.closest('button[data-dact]');
    if (!btn) return;
    const sid = Number(btn.closest('.dstep').dataset.step);
    const tid = state.modalTaskId;
    switch (btn.dataset.dact) {
      case 'play':
        closeModal('modal-decomp');
        startStep(tid, sid);
        break;
      case 'up':
      case 'down':
        await act('POST', `/api/steps/${sid}/move`, { direction: btn.dataset.dact === 'up' ? -1 : 1 });
        break;
      case 'del': {
        const r = await api('DELETE', `/api/steps/${sid}`);
        const undo = () => act('POST', `/api/tasks/${tid}/steps`, { text: r.step.step_text, index: r.index, is_done: !!r.step.is_done });
        setUndo('delete step', undo);
        await refresh();
        toast('Step deleted.', 'rose', { label: 'Undo', fn: undo });
        break;
      }
    }
  }));
  list.addEventListener('change', safe(async e => {
    if (e.target.dataset.dact !== 'toggle') return;
    await setStepDone(Number(e.target.closest('.dstep').dataset.step), e.target.checked);
  }));
  list.addEventListener('dblclick', e => {
    const txt = e.target.closest('.txt');
    if (!txt) return;
    const row = txt.closest('.dstep');
    const sid = Number(row.dataset.step);
    const input = Object.assign(document.createElement('input'), { className: 'input edit', value: txt.textContent, maxLength: 500 });
    txt.replaceWith(input);
    input.focus();
    input.select();
    let done = false;
    const finish = safe(async save => {
      if (done) return;
      done = true;
      const v = input.value.trim();
      if (save && v && v !== txt.textContent) await act('PATCH', `/api/steps/${sid}`, { text: v });
      else renderDecomp();
    });
    input.addEventListener('keydown', ev => {
      if (ev.key === 'Enter') { ev.preventDefault(); finish(true); }
      if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); finish(false); }
    });
    input.addEventListener('blur', () => finish(true));
  });
}

// -------------------------------------------------------------------------
// 9. SETTINGS / SQL / DATA
// -------------------------------------------------------------------------
let firstSettings = true;
function applySettings(s) {
  state.settings = s;
  document.documentElement.dataset.motion = s.reduce_motion ? 'reduced' : '';
  audio.setVolume(s.volume);
  $('#flip-overlay').dataset.theme = s.theme;
  if (firstSettings) {
    firstSettings = false;
    if (!T.sessionStart && !T.running && !T.restored) setDuration(s.timer_minutes);
  }
}

async function saveSettings(patch) {
  const s = await api('PUT', '/api/settings', patch);
  applySettings(s);
  if (state.board) {
    state.board.settings = s;
    render();
  }
}

let settingsDebounce = null;
let pendingSettings = {};
function saveSettingsSoon(patch) {
  Object.assign(state.settings, patch);
  Object.assign(pendingSettings, patch);
  clearTimeout(settingsDebounce);
  settingsDebounce = setTimeout(() => {
    const p = pendingSettings;
    pendingSettings = {};
    safe(saveSettings)(p);
  }, 500);
}

function openSettings() {
  const s = state.settings;
  $$('[data-setting]').forEach(el => {
    const v = s[el.dataset.setting];
    if (el.type === 'checkbox') el.checked = !!v;
    else el.value = v;
  });
  renderDataInfo();
  openModal('modal-settings');
}

function renderDataInfo() {
  const st = state.board?.status;
  if (!st) return;
  $('#data-info').innerHTML = `
    <dt>database</dt><dd>${esc(st.db_path)} (${fmtBytes(st.db_bytes)})</dd>
    <dt>backups</dt><dd>${esc(st.backup_dir || '—')}</dd>
    <dt>last backup</dt><dd>${st.last_backup ? `${esc(fmtWhen(st.last_backup))} (${fmtAgo(st.last_backup)})` : 'none yet'}</dd>
    <dt>kept</dt><dd>${st.backup_count} of last ${st.backup_keep} · daily + before every import</dd>
    <dt>version</dt><dd>${esc(st.version)}</dd>`;
}

function initSettingsAndData() {
  $$('[data-setting]').forEach(el => el.addEventListener('change', safe(async () => {
    const key = el.dataset.setting;
    const val = el.type === 'checkbox' ? el.checked : Number(el.value);
    await saveSettings({ [key]: val });
    if (key === 'timer_minutes' && !T.running && !T.sessionStart) setDuration(val);
  })));
  $('#btn-backup-now').addEventListener('click', safe(async () => {
    const r = await api('POST', '/api/backup');
    await refresh();
    renderDataInfo();
    toast(`💾 Backed up to ${r.path}`, 'emerald');
  }));
  $('#import-file').addEventListener('change', safe(async e => {
    const file = e.target.files[0];
    e.target.value = '';
    if (!file) return;
    const r = await api('POST', '/api/import', await file.arrayBuffer());
    await refresh();
    renderDataInfo();
    toast(`Imported ${r.imported} sticky${r.imported === 1 ? '' : 'ies'} from ${file.name}.`, 'sky');
  }));

  $('#sql-run').addEventListener('click', safe(runSql));
  $('#sql-input').addEventListener('keydown', e => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); safe(runSql)(); }
  });
  $$('[data-sql]').forEach(b => b.addEventListener('click', () => {
    $('#sql-input').value = b.dataset.sql;
    safe(runSql)();
  }));
}

async function runSql() {
  const sql = $('#sql-input').value.trim();
  const out = $('#sql-out');
  if (!sql) return;
  let r;
  try {
    r = await api('POST', '/api/sql', { sql });
  } catch (err) {
    out.innerHTML = `<p class="rose">SQLite error: ${esc(err.message)}</p>`;
    return;
  }
  if (!r.columns.length) {
    out.innerHTML = '<p class="emerald">✓ Statement ran (no rows).</p>';
    return;
  }
  out.innerHTML = `
    <table><thead><tr>${r.columns.map(c => `<th>${esc(c)}</th>`).join('')}</tr></thead>
    <tbody>${r.rows.map(row => `<tr>${row.map(v => `<td title="${esc(v ?? 'NULL')}">${esc(v ?? 'NULL')}</td>`).join('')}</tr>`).join('')}</tbody></table>
    <p class="dim small">${r.rows.length} row(s)${r.truncated ? ' — truncated at 500' : ''}</p>`;
}

// -------------------------------------------------------------------------
// 10. AUDIO ENGINE (WebAudio, no files)
// -------------------------------------------------------------------------
const audio = {
  ctx: null,
  master: null,
  volume: 0.5,
  clickBuf: null,
  noiseSrc: null,
  noiseGain: null,

  /** Create/resume the AudioContext. Must be called from a user gesture at least once. */
  unlock() {
    try {
      if (!this.ctx) {
        this.ctx = new AudioContext();
        this.master = this.ctx.createGain();
        this.master.gain.value = this.volume;
        this.master.connect(this.ctx.destination);
      }
      if (this.ctx.state === 'suspended') this.ctx.resume();
    } catch { /* audio unavailable */ }
  },

  ready() {
    return this.ctx && this.ctx.state === 'running';
  },

  setVolume(v) {
    this.volume = clamp(Number(v) || 0, 0, 1);
    if (this.master) this.master.gain.setTargetAtTime(this.volume, this.ctx.currentTime, 0.02);
  },

  /** Tick/tock, optionally scheduled `delay` seconds ahead on the audio clock (sample-accurate). */
  tick(alt, delay = 0) {
    if (!this.ready()) return;
    const c = this.ctx, t = c.currentTime + Math.max(0, delay);
    if (!this.clickBuf) {
      const len = Math.floor(c.sampleRate * 0.04);
      this.clickBuf = c.createBuffer(1, len, c.sampleRate);
      const d = this.clickBuf.getChannelData(0);
      for (let i = 0; i < len; i++) d[i] = (Math.random() * 2 - 1) * Math.pow(1 - i / len, 6);
    }
    const src = c.createBufferSource();
    src.buffer = this.clickBuf;
    const bp = c.createBiquadFilter();
    bp.type = 'bandpass';
    bp.frequency.value = alt ? 3200 : 2300; // tick / tock
    bp.Q.value = 3.5;
    const g = c.createGain();
    g.gain.value = 0.9;
    src.connect(bp).connect(g).connect(this.master);
    src.start(t);
    // a soft low "body" so it sounds mechanical rather than digital
    this.tone(alt ? 1400 : 1100, t, 0.03, 0.05, 'triangle');
  },

  tone(freq, at, dur, peak, type = 'sine') {
    const c = this.ctx;
    const o = c.createOscillator();
    const g = c.createGain();
    o.type = type;
    o.frequency.value = freq;
    g.gain.setValueAtTime(0.0001, at);
    g.gain.exponentialRampToValueAtTime(peak, at + 0.008);
    g.gain.exponentialRampToValueAtTime(0.0001, at + dur);
    o.connect(g).connect(this.master);
    o.start(at);
    o.stop(at + dur + 0.05);
  },

  bell() {
    if (!this.ready()) return;
    const t = this.ctx.currentTime;
    [[523.25, 0], [659.25, 0.16], [783.99, 0.32], [1046.5, 0.48]].forEach(([f, d]) => {
      this.tone(f, t + d, 1.8, 0.32);
      this.tone(f * 2.76, t + d, 0.6, 0.04); // bell-ish partial
    });
  },

  chime() {
    if (!this.ready()) return;
    const t = this.ctx.currentTime;
    this.tone(659.25, t, 2.6, 0.2);
    this.tone(987.77, t + 0.3, 3.0, 0.16);
  },

  softDone() {
    if (!this.ready()) return;
    const t = this.ctx.currentTime;
    this.tone(880, t, 0.25, 0.15);
    this.tone(1318.5, t + 0.09, 0.4, 0.13);
  },

  noiseOn() {
    return !!this.noiseSrc;
  },

  toggleNoise() {
    this.unlock();
    if (!this.ctx) return false;
    if (this.noiseSrc) {
      const src = this.noiseSrc;
      this.noiseGain.gain.setTargetAtTime(0.0001, this.ctx.currentTime, 0.3);
      setTimeout(() => src.stop(), 1200);
      this.noiseSrc = null;
      return false;
    }
    const c = this.ctx;
    const len = c.sampleRate * 4;
    const buf = c.createBuffer(1, len, c.sampleRate);
    const d = buf.getChannelData(0);
    let last = 0;
    for (let i = 0; i < len; i++) { // brown noise: integrated white noise
      last = (last + 0.02 * (Math.random() * 2 - 1)) / 1.02;
      d[i] = last * 3.5;
    }
    const src = c.createBufferSource();
    src.buffer = buf;
    src.loop = true;
    this.noiseGain = c.createGain();
    this.noiseGain.gain.value = 0.0001;
    this.noiseGain.gain.setTargetAtTime(0.5, c.currentTime, 0.5);
    src.connect(this.noiseGain).connect(this.master);
    src.start();
    this.noiseSrc = src;
    return true;
  },
};

function notify(title, body) {
  if (!('Notification' in window) || Notification.permission !== 'granted') return;
  if (!document.hidden && document.hasFocus()) return;
  try {
    new Notification(title, { body, icon: '/icons/icon-192.png', tag: 'taskcrumb', renotify: true });
  } catch { /* some platforms need a SW for notifications */ }
}

function askNotifyPermission() {
  if ('Notification' in window && Notification.permission === 'default') Notification.requestPermission();
}

// -------------------------------------------------------------------------
// 11. FLIP DISPLAY
// -------------------------------------------------------------------------
class FlipCard {
  constructor(el) {
    this.el = el;
    el.innerHTML = `
      <div class="half top"><span></span></div>
      <div class="half bottom"><span></span></div>
      <div class="flap flap-top"><span></span></div>
      <div class="flap flap-bottom"><span></span></div>`;
    [this.top, this.bottom, this.flapTop, this.flapBottom] = $$('span', el);
    this.value = null;
    this.settleTimer = null;
    el.addEventListener('animationend', e => {
      if (e.target.classList.contains('flap-bottom')) this.settle();
    });
  }

  set(v, animate = true) {
    if (v === this.value) return;
    const old = this.value;
    this.value = v;
    clearTimeout(this.settleTimer);
    if (old === null || !animate || reducedMotion() || document.hidden) {
      this.top.textContent = this.bottom.textContent = v;
      this.el.classList.remove('flipping');
      return;
    }
    this.el.classList.remove('flipping');
    void this.el.offsetWidth; // restart animation
    this.flapTop.textContent = old;
    this.flapBottom.textContent = v;
    this.top.textContent = v;
    this.bottom.textContent = old;
    this.el.classList.add('flipping');
    // Safety net: if animationend never arrives (overlay hidden mid-flip, tab throttled, CSS
    // override), don't leave the old digit stuck on the bottom half.
    this.settleTimer = setTimeout(() => this.settle(), 800);
  }

  settle() {
    clearTimeout(this.settleTimer);
    this.bottom.textContent = this.value;
    this.el.classList.remove('flipping');
  }
}

// -------------------------------------------------------------------------
// 12. FOCUS TIMER + MINDFUL CLOCK (wall-clock based: no drift, survives reloads)
// -------------------------------------------------------------------------
// Retain the original storage key so an active timer survives an upgrade.
const T_KEY = 'ib.timer.v2';
const T = {
  durationSec: 300,
  remainingMs: 300000,
  endAt: 0,
  running: false,
  taskId: null,
  stepId: null,
  sessionStart: null, // ISO, first start of the current session
  runMs: 0,           // accumulated running time (pauses excluded)
  resumedAt: 0,
  restored: false,
};
const M = { running: false, start: 0, lastChime: 0 };
let overlayMode = 'focus';

function saveTimer() {
  try {
    localStorage.setItem(T_KEY, JSON.stringify({ T: { ...T, restored: undefined }, M, overlayMode }));
  } catch { /* storage unavailable: timer just won't survive reloads */ }
}

function loadTimer() {
  try {
    const raw = JSON.parse(localStorage.getItem(T_KEY) || 'null');
    if (!raw) return;
    Object.assign(T, raw.T || {});
    Object.assign(M, raw.M || {});
    overlayMode = raw.overlayMode === 'mindful' ? 'mindful' : 'focus';
    T.restored = true;
    if (M.running) {
      const chime = state.settings?.chime_minutes || 15;
      M.lastChime = Math.floor((Date.now() - M.start) / (chime * 60000));
    }
  } catch { /* ignore corrupt state */ }
}

const remainingMs = () => (T.running ? Math.max(0, T.endAt - Date.now()) : T.remainingMs);

function setDuration(minutes) {
  const ms = clamp(Math.round(minutes), 1, 60) * 60000;
  if (!T.sessionStart && !T.running) {
    T.durationSec = ms / 1000;
    T.remainingMs = ms;
  } else {
    const elapsed = T.durationSec * 1000 - remainingMs();
    T.durationSec = ms / 1000;
    const rem = Math.max(0, ms - elapsed);
    if (T.running) T.endAt = Date.now() + rem;
    else T.remainingMs = rem;
  }
  saveTimer();
}

function startFocus() {
  audio.unlock();
  askNotifyPermission();
  if (T.running) return;
  if (T.remainingMs <= 0) T.remainingMs = T.durationSec * 1000;
  T.running = true;
  T.resumedAt = Date.now();
  T.endAt = T.resumedAt + T.remainingMs;
  T.sessionStart ||= nowIso();
  state.prompt = null;
  $('#flip-overlay').classList.remove('done-flash');
  saveTimer();
  refreshTimingCards();
}

function pauseFocus() {
  if (!T.running) return;
  const now = Date.now();
  T.remainingMs = Math.max(0, T.endAt - now);
  T.runMs += now - T.resumedAt;
  T.running = false;
  saveTimer();
}

/** Close the current session and log it (if it was at least 10s of real running time). */
async function finishSession(completed) {
  pauseFocus();
  if (!T.sessionStart) return;
  const payload = {
    kind: 'focus',
    task_id: T.taskId,
    step_id: T.stepId,
    started_at: T.sessionStart,
    ended_at: nowIso(),
    seconds: Math.round(T.runMs / 1000),
    planned_seconds: T.durationSec,
    completed: !!completed,
  };
  T.sessionStart = null;
  T.runMs = 0;
  saveTimer();
  refreshTimingCards();
  if (payload.seconds >= 10) {
    await api('POST', '/api/timelogs', payload).catch(() => {});
    await refresh().catch(() => {});
  }
}

async function resetFocus() {
  await finishSession(false);
  T.remainingMs = T.durationSec * 1000;
  state.prompt = null;
  $('#flip-overlay').classList.remove('done-flash');
  saveTimer();
}

function bindStep(taskId, stepId) {
  if (T.taskId === taskId && T.stepId === stepId) return Promise.resolve();
  const p = finishSession(false);
  T.taskId = taskId;
  T.stepId = stepId;
  T.remainingMs = T.durationSec * 1000;
  saveTimer();
  return p;
}

/** ▶ on a micro-step: bind, start immediately, show the big flip clock. */
const startStep = safe(async (taskId, stepId) => {
  await bindStep(taskId, stepId);
  if (!T.sessionStart && !T.running) setDuration(state.settings?.timer_minutes ?? 5);
  if (T.remainingMs <= 0) T.remainingMs = T.durationSec * 1000;
  startFocus();
  openOverlay('focus');
});

/** ▶ on a Quick Win: the whole task on one short timer (no step required). */
const startQuick = safe(async taskId => {
  const t = findTask(taskId);
  if (!t) return;
  state.prompt = null;
  await bindStep(taskId, firstOpenStep(t)?.id ?? null);
  if (!T.sessionStart && !T.running) setDuration(state.settings?.quick_minutes ?? 5);
  if (T.remainingMs <= 0) T.remainingMs = T.durationSec * 1000;
  startFocus();
  openOverlay('focus');
});

/** Blitz: start the Quick Win that has waited longest. Finishing it offers the next one. */
function blitz() {
  const t = oldestQuick();
  if (!t) return toast('No quick wins waiting. 🧹', 'sky');
  return startQuick(t.id);
}

/** Which setting the timer length belongs to right now. */
const durationKey = () => (isQuick(T.taskId) ? 'quick_minutes' : 'timer_minutes');

/** Finish a Quick Win from the timer, then offer the next-oldest one. */
async function quickDone(taskId) {
  await finishSession(true);
  await moveTask(taskId, 'done');
  audio.softDone();
  T.taskId = null;
  T.stepId = null;
  T.remainingMs = T.durationSec * 1000;
  const next = oldestQuick(taskId);
  state.prompt = next ? { kind: 'quicknext', taskId: next.id } : { kind: 'quickclear' };
  saveTimer();
  renderOverlay();
}

/** Bind to the in-flight task's first open step if nothing is bound. */
function autoBind() {
  if (T.taskId && findTask(T.taskId)) return;
  const focus = state.groups.focus[0];
  const step = firstOpenStep(focus);
  if (focus) bindStep(focus.id, step?.id ?? null);
}

function toggleFocus() {
  if (T.running) pauseFocus();
  else {
    autoBind();
    startFocus();
  }
}

async function completeFocus() {
  if (!T.running) return;
  // Count running time only up to the scheduled end — not the overshoot (e.g. laptop asleep).
  T.runMs += Math.max(0, Math.min(Date.now(), T.endAt) - T.resumedAt);
  T.running = false;
  T.remainingMs = 0;
  saveTimer();
  audio.bell();
  const step = stepById(T.taskId, T.stepId);
  notify('⏰ Time!', step ? `Did “${step.step_text}” happen?` : 'Focus block finished. Keep riding or take a guilt-free break.');
  state.prompt = { kind: 'timeup' };
  const ov = $('#flip-overlay');
  ov.classList.remove('done-flash');
  void ov.offsetWidth;
  if (!reducedMotion()) {
    ov.classList.add('done-flash');
    setTimeout(() => ov.classList.remove('done-flash'), 3200); // 3 × 1s flash, then gone
  }
  if (ov.classList.contains('hidden')) {
    toast('🔥 Timer done! Keep riding the momentum or take a guilt-free break.', 'amber', { label: 'Open', fn: () => openOverlay('focus') });
  }
  await finishSession(true);
  renderOverlay();
}

function stepById(taskId, stepId) {
  return findTask(taskId)?.steps.find(s => s.id === stepId) || null;
}

async function overlayStepDone() {
  const taskId = T.taskId, stepId = T.stepId;
  if (isQuick(taskId)) return quickDone(taskId); // a quick win is one unit: done = whole task
  if (!stepId) return;
  await finishSession(true);
  await api('PATCH', `/api/steps/${stepId}`, { is_done: true });
  setUndo('step', () => act('PATCH', `/api/steps/${stepId}`, { is_done: false }));
  await refresh();
  audio.softDone();
  const next = firstOpenStep(findTask(taskId));
  T.remainingMs = T.durationSec * 1000;
  if (next) {
    await bindStep(taskId, next.id);
    state.prompt = { kind: 'next', taskId, stepId: next.id };
  } else {
    T.stepId = null;
    state.prompt = { kind: 'alldone', taskId };
  }
  saveTimer();
  renderOverlay();
}

function toggleMindful() {
  audio.unlock();
  if (M.running) stopMindful();
  else {
    M.running = true;
    M.start = Date.now();
    M.lastChime = 0;
    saveTimer();
  }
  renderOverlay();
}

function stopMindful() {
  if (!M.running) return;
  const seconds = Math.round((Date.now() - M.start) / 1000);
  const started = new Date(M.start).toISOString();
  M.running = false;
  saveTimer();
  if (seconds >= 30) {
    api('POST', '/api/timelogs', { kind: 'mindful', started_at: started, ended_at: nowIso(), seconds }).catch(() => {});
  }
}

const LOOP_MS = 200;
let lastTickAt = 0;  // wall-clock ms of the last second-boundary we scheduled a tick for
let lastLoopAt = 0;  // background tabs throttle setInterval to ~1s: look ahead by the real gap

/**
 * Ticks are scheduled on the audio clock at the exact second boundary instead of "whenever the
 * 200ms loop notices": the loop looks one interval ahead and books the next tick precisely.
 * Focus boundaries are aligned to endAt; mindful boundaries to the wall clock's whole seconds.
 */
function scheduleTick(now) {
  let boundary;
  if (T.running) {
    const rem = T.endAt - now;
    boundary = now + (rem % 1000);
    if (boundary >= T.endAt - 1) return; // the end itself gets the bell, not a tick
  } else if (M.running) {
    boundary = Math.ceil(now / 1000) * 1000;
  } else {
    lastTickAt = 0;
    return;
  }
  const gap = clamp(now - (lastLoopAt || now - LOOP_MS), LOOP_MS, 1100);
  if (boundary - now > gap + 30) return; // the next loop run will get it
  if (Math.abs(boundary - lastTickAt) < 500) return; // already booked
  lastTickAt = boundary;
  if (state.settings?.tick) audio.tick(Math.round(boundary / 1000) % 2, (boundary - now) / 1000);
}

function loop() {
  const now = Date.now();
  if (T.running && now >= T.endAt) safe(completeFocus)();

  // Ticking: focus countdown has priority; otherwise the mindful clock ticks.
  scheduleTick(now);
  lastLoopAt = now;

  // Mindful re-orientation chime.
  const chime = state.settings?.chime_minutes || 0;
  if (M.running && chime > 0) {
    const idx = Math.floor((now - M.start) / (chime * 60000));
    if (idx > M.lastChime) {
      M.lastChime = idx;
      saveTimer();
      audio.chime();
      notify('🌊 Re-orient', `${idx * chime} minutes have passed. What are you doing right now?`);
    }
  }

  updateMini();
  if (!$('#flip-overlay').classList.contains('hidden')) updateOverlayDisplay();
  const rem = Math.ceil(remainingMs() / 1000);
  document.title = T.running ? `▶ ${pad(Math.floor(rem / 60))}:${pad(rem % 60)} · Task Crumb` : 'Task Crumb';
}

function refreshTimingCards() {
  $$('.card').forEach(c => c.classList.toggle('timing', Number(c.dataset.id) === T.taskId && (T.running || !!T.sessionStart)));
}

function timerLabel() {
  const step = stepById(T.taskId, T.stepId);
  if (step) return { id: T.taskId, text: step.step_text };
  const t = findTask(T.taskId);
  if (t) return { id: t.id, text: t.title };
  return null;
}

function updateMini() {
  const rem = Math.ceil(remainingMs() / 1000);
  $('#mini-display').textContent = `${pad(Math.floor(rem / 60))}:${pad(rem % 60)}`;
  $('#mini-toggle').textContent = T.running ? 'PAUSE' : rem <= 0 ? 'RESTART' : T.sessionStart ? 'RESUME' : 'START';
  $('#mini-timer').classList.toggle('running', T.running);
  $('#focus-dot').classList.toggle('live', T.running);
  const lbl = timerLabel();
  $('#mini-label').textContent = lbl ? `#${lbl.id} · ${lbl.text}` : '';
  $('#mini-label').title = lbl?.text || '';
  const durMin = T.durationSec / 60;
  $$('.mini-presets button').forEach(b => b.classList.toggle('on', Number(b.dataset.min) === durMin));
}

function initMini() {
  $('#mini-timer').addEventListener('click', safe(async e => {
    const b = e.target.closest('button');
    if (!b) return;
    if (b.dataset.min) {
      setDuration(Number(b.dataset.min));
      if (!T.sessionStart) T.remainingMs = T.durationSec * 1000;
      saveSettingsSoon({ timer_minutes: Number(b.dataset.min) });
    } else if (b.dataset.mini === 'toggle') toggleFocus();
    else if (b.dataset.mini === 'reset') await resetFocus();
    else if (b.dataset.mini === 'open') { autoBind(); openOverlay('focus'); }
    updateMini();
  }));
}

// -------------------------------------------------------------------------
// 13. OVERLAY UI
// -------------------------------------------------------------------------
let flipA, flipB, wakeLock = null, idleTimer = null;
const ICON_PLAY = '<svg viewBox="0 0 24 24"><path d="M7 4.5v15l12-7.5z" /></svg>';
const ICON_PAUSE = '<svg viewBox="0 0 24 24"><path d="M8 5v14M16 5v14" /></svg>';
const hour12 = (() => {
  try {
    const hc = new Intl.DateTimeFormat(undefined, { hour: 'numeric' }).resolvedOptions().hourCycle;
    return hc === 'h11' || hc === 'h12';
  } catch { return false; }
})();

function openOverlay(mode = overlayMode) {
  audio.unlock();
  overlayMode = mode;
  saveTimer();
  const ov = $('#flip-overlay');
  ov.classList.remove('hidden');
  flipA.value = flipB.value = null; // draw immediately, no flip from stale value
  renderOverlay();
  updateOverlayDisplay();
  requestWakeLock();
  pokeIdle();
}

function closeOverlay() {
  const ov = $('#flip-overlay');
  ov.classList.add('hidden');
  ov.classList.remove('done-flash');
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
  wakeLock?.release().catch(() => {});
  wakeLock = null;
  clearTimeout(idleTimer);
}

async function requestWakeLock() {
  try {
    if ('wakeLock' in navigator && !wakeLock) {
      wakeLock = await navigator.wakeLock.request('screen');
      wakeLock.addEventListener('release', () => { wakeLock = null; });
    }
  } catch { /* not allowed right now */ }
}

function pokeIdle() {
  const ov = $('#flip-overlay');
  ov.classList.remove('idle');
  clearTimeout(idleTimer);
  idleTimer = setTimeout(() => {
    if (T.running || M.running) ov.classList.add('idle');
  }, 3500);
}

function renderOverlay() {
  const ov = $('#flip-overlay');
  ov.dataset.mode = overlayMode;
  $$('.ov-tabs button').forEach(b => b.classList.toggle('on', b.dataset.mode === overlayMode));
  const running = overlayMode === 'focus' ? T.running : M.running;
  $('#ov-toggle').innerHTML = running ? ICON_PAUSE : ICON_PLAY;
  $('#ov-minutes').value = Math.min(60, Math.round(T.durationSec / 60));
  $('#ov-volume').value = Math.round((state.settings?.volume ?? 0.5) * 100);
  $('#ov-tick').classList.toggle('off', !state.settings?.tick);
  $('#ov-noise').classList.toggle('on', audio.noiseOn());
  const quickBound = isQuick(T.taskId);
  $('#ov-stepdone').classList.toggle('hidden', !T.stepId && !quickBound);
  $('#ov-stepdone').textContent = quickBound ? '✓ Done' : '✓ Step done';
  const chime = state.settings?.chime_minutes ?? 15;
  $$('#ov-chimes button').forEach(b => b.classList.toggle('on', Number(b.dataset.chime) === chime));

  const label = $('#ov-label');
  if (overlayMode === 'mindful') {
    label.textContent = new Date().toLocaleDateString([], { weekday: 'long', day: 'numeric', month: 'long' });
  } else {
    const lbl = timerLabel();
    const pre = quickBound ? '⚡ Quick win · ' : '';
    label.innerHTML = lbl ? `${pre}#${lbl.id} · <b>${esc(lbl.text)}</b>` : 'Free focus — no step bound (▶ a step on a sticky to bind one)';
  }
  renderPrompt();
}

function renderPrompt() {
  const el = $('#ov-prompt');
  const p = overlayMode === 'focus' ? state.prompt : null;
  if (!p) {
    el.classList.add('hidden');
    el.innerHTML = '';
    return;
  }
  el.classList.remove('hidden');
  if (p.kind === 'timeup') {
    const quick = isQuick(T.taskId);
    el.innerHTML = `<span class="txt">⏰ Time! ${quick ? 'Did it get done?' : 'Did the step happen?'}</span>
      ${quick ? '<button class="ov-chip solid" data-ov="stepdone">✓ Done</button>'
        : T.stepId ? '<button class="ov-chip solid" data-ov="stepdone">✓ Step done</button>' : ''}
      <button class="ov-chip" data-ov="plus5">+5m keep going</button>
      <button class="ov-chip" data-ov="dismiss">Guilt-free break</button>`;
  } else if (p.kind === 'next') {
    const s = stepById(p.taskId, p.stepId);
    el.innerHTML = `<span class="txt">✓ Nice. Next: <b>${esc(s?.step_text || '')}</b></span>
      <button class="ov-chip solid" data-ov="startnext">▶ Start next</button>
      <button class="ov-chip" data-ov="dismiss">Stop here</button>`;
  } else if (p.kind === 'alldone') {
    el.innerHTML = `<span class="txt">🎉 All micro-steps done.</span>
      <button class="ov-chip solid" data-ov="taskdone">✓ Move sticky to Done</button>
      <button class="ov-chip" data-ov="addstep">+ Add another step</button>`;
  } else if (p.kind === 'quicknext') {
    const t = findTask(p.taskId);
    el.innerHTML = `<span class="txt">⚡ Banked. Next quick win: <b>${esc(t?.title || '')}</b>${t ? ` <span class="dim">(waiting ${esc(fmtDays(daysSince(t.status_changed_at)))})</span>` : ''}</span>
      <button class="ov-chip solid" data-ov="quickstart">▶ Keep blitzing</button>
      <button class="ov-chip" data-ov="dismiss">Stop here</button>`;
  } else if (p.kind === 'quickclear') {
    el.innerHTML = `<span class="txt">🧹 Quick Wins strip is clear. That’s a lot of weight off.</span>
      <button class="ov-chip" data-ov="dismiss">Nice</button>`;
  }
}

function updateOverlayDisplay() {
  if (overlayMode === 'focus') {
    const rem = Math.ceil(remainingMs() / 1000);
    flipA.set(pad(Math.floor(rem / 60)));
    flipB.set(pad(rem % 60));
    const sub = T.running
      ? `ends at ${new Date(T.endAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`
      : rem <= 0 ? 'done' : T.sessionStart ? 'paused — that\'s allowed'
        : isQuick(T.taskId) ? `${Math.round(T.durationSec / 60)}-minute quick win. The whole thing, then it's gone.`
          : `${Math.round(T.durationSec / 60)}-minute just-start. You only owe the first 2 minutes.`;
    setText('#ov-sub', sub);
  } else {
    const d = new Date();
    let h = d.getHours();
    if (hour12) h = h % 12 || 12;
    flipA.set(pad(h));
    flipB.set(pad(d.getMinutes()));
    let sub;
    if (M.running) {
      const mins = Math.floor((Date.now() - M.start) / 60000);
      const chime = state.settings?.chime_minutes || 0;
      const nextIn = chime ? chime - (mins % chime) : 0;
      sub = `here for ${mins}m${chime ? ` · next chime in ${nextIn}m` : ''} · :${pad(d.getSeconds())}`;
    } else {
      sub = `:${pad(d.getSeconds())} · ▶ to start a mindful session — or just watch the minutes flip`;
    }
    setText('#ov-sub', sub);
  }
  const running = overlayMode === 'focus' ? T.running : M.running;
  const btn = $('#ov-toggle');
  if (btn.dataset.running !== String(running)) {
    btn.dataset.running = String(running);
    btn.innerHTML = running ? ICON_PAUSE : ICON_PLAY;
  }
}

function setText(sel, text) {
  const el = $(sel);
  if (el.textContent !== text) el.textContent = text;
}

function cycleTheme() {
  const cur = state.settings?.theme || 'coral';
  const next = THEMES[(THEMES.indexOf(cur) + 1) % THEMES.length];
  $('#flip-overlay').dataset.theme = next;
  saveSettingsSoon({ theme: next });
}

function toggleFullscreen() {
  const ov = $('#flip-overlay');
  if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
  else ov.requestFullscreen?.().catch(() => {});
}

function initOverlay() {
  flipA = new FlipCard($('#flip-a'));
  flipB = new FlipCard($('#flip-b'));
  const ov = $('#flip-overlay');
  ov.addEventListener('mousemove', pokeIdle);
  ov.addEventListener('click', safe(async e => {
    pokeIdle();
    const b = e.target.closest('[data-ov]');
    if (!b) return;
    switch (b.dataset.ov) {
      case 'close': closeOverlay(); break;
      case 'mode': overlayMode = b.dataset.mode; saveTimer(); flipA.value = flipB.value = null; break;
      case 'toggle':
        if (overlayMode === 'focus') toggleFocus();
        else toggleMindful();
        break;
      case 'reset':
        if (overlayMode === 'focus') await resetFocus();
        else if (M.running) { stopMindful(); toggleMindful(); }
        break;
      case 'plus5':
        if (T.running) T.endAt += 300000;
        else {
          T.remainingMs = (T.remainingMs > 0 ? T.remainingMs : 0) + 300000;
          startFocus();
        }
        T.durationSec += 300;
        state.prompt = null;
        saveTimer();
        break;
      case 'stepdone': await overlayStepDone(); break;
      case 'startnext':
        state.prompt = null;
        startFocus();
        break;
      case 'quickstart': {
        const id = state.prompt?.taskId;
        state.prompt = null;
        if (id) await startQuick(id);
        break;
      }
      case 'dismiss':
        state.prompt = null;
        T.remainingMs = T.durationSec * 1000;
        saveTimer();
        break;
      case 'taskdone': {
        const id = state.prompt?.taskId;
        state.prompt = null;
        closeOverlay();
        if (id) await moveTask(id, 'done');
        return;
      }
      case 'addstep': {
        const id = state.prompt?.taskId;
        state.prompt = null;
        closeOverlay();
        if (id) openDecomp(id);
        return;
      }
      case 'tick': saveSettingsSoon({ tick: !state.settings.tick }); break;
      case 'theme': cycleTheme(); break;
      case 'noise': audio.toggleNoise(); break;
      case 'fullscreen': toggleFullscreen(); break;
    }
    renderOverlay();
    updateOverlayDisplay();
  }));
  $('#ov-minutes').addEventListener('input', e => {
    setDuration(Number(e.target.value));
    updateOverlayDisplay();
  });
  $('#ov-minutes').addEventListener('change', e => saveSettingsSoon({ [durationKey()]: Math.min(Number(e.target.value), durationKey() === 'quick_minutes' ? 15 : 60) }));
  $('#ov-volume').addEventListener('input', e => {
    audio.unlock();
    audio.setVolume(Number(e.target.value) / 100);
  });
  $('#ov-volume').addEventListener('change', e => {
    saveSettingsSoon({ volume: Number(e.target.value) / 100 });
    if (state.settings.tick) audio.tick(0);
  });
  $('#ov-chimes').addEventListener('click', e => {
    const b = e.target.closest('[data-chime]');
    if (!b) return;
    saveSettingsSoon({ chime_minutes: Number(b.dataset.chime) });
    if (M.running) M.lastChime = Math.floor((Date.now() - M.start) / (Number(b.dataset.chime || 1) * 60000));
    renderOverlay();
  });
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && !ov.classList.contains('hidden')) requestWakeLock();
  });
}

// -------------------------------------------------------------------------
// 14. KEYBOARD
// -------------------------------------------------------------------------
function navigate(dx, dy) {
  const g = state.groups;
  const cols = COLS.filter(c => g[c].length);
  const cur = findTask(state.selectedId);
  // Quick Wins strip sits above the board: ←/→ walk the strip, ↓ drops into the board.
  if (cur?.status === 'quick') {
    const qi = g.quick.findIndex(t => t.id === cur.id);
    if (dx) {
      const j = qi + dx;
      if (j >= 0 && j < g.quick.length) select(g.quick[j].id, true);
    } else if (dy > 0 && cols.length) select(g[cols[0]][0].id, true);
    return;
  }
  if (!cols.length) return g.quick.length ? select(g.quick[0].id, true) : undefined;
  if (!cur || !COLS.includes(cur.status)) return select(g[cols[0]][0].id, true);
  let col = cur.status;
  let idx = g[col].findIndex(t => t.id === cur.id);
  if (dy < 0 && idx === 0 && g.quick.length) return select(g.quick[0].id, true); // ↑ from the top → strip
  if (dy) idx = clamp(idx + dy, 0, g[col].length - 1);
  if (dx) {
    let ci = COLS.indexOf(col);
    do { ci += dx; } while (ci >= 0 && ci < COLS.length && !g[COLS[ci]].length);
    if (ci < 0 || ci >= COLS.length) return;
    col = COLS[ci];
    idx = Math.min(idx, g[col].length - 1);
  }
  select(g[col][idx].id, true);
}

async function reorderSelected(dir) {
  const t = findTask(state.selectedId);
  if (!t) return;
  const list = state.groups[t.status];
  const idx = list.findIndex(x => x.id === t.id);
  const to = idx + dir;
  if (to < 0 || to >= list.length) return;
  await moveTask(t.id, t.status, to);
  select(t.id, true);
}

function overlayKey(e) {
  pokeIdle();
  const k = e.key.toLowerCase();
  if (e.key === 'Escape') { e.preventDefault(); closeOverlay(); return; }
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  if (e.target.closest?.('input[type=range]') && (k === 'arrowleft' || k === 'arrowright')) return;
  const go = fn => { e.preventDefault(); safe(fn)().then(() => { renderOverlay(); updateOverlayDisplay(); }); };
  switch (k) {
    case ' ': go(() => (overlayMode === 'focus' ? toggleFocus() : toggleMindful())); break;
    case 'd': go(overlayStepDone); break;
    case 'r': go(() => (overlayMode === 'focus' ? resetFocus() : null)); break;
    case 'f': go(toggleFullscreen); break;
    case 'tab': go(() => { overlayMode = overlayMode === 'focus' ? 'mindful' : 'focus'; flipA.value = flipB.value = null; saveTimer(); }); break;
    case 'm': go(() => { overlayMode = 'mindful'; flipA.value = flipB.value = null; saveTimer(); }); break;
    case 't': go(() => { overlayMode = 'focus'; flipA.value = flipB.value = null; saveTimer(); }); break;
    case 'arrowleft': case 'arrowright':
      if (overlayMode === 'focus') go(() => {
        setDuration(T.durationSec / 60 + (k === 'arrowright' ? 1 : -1));
        saveSettingsSoon({ [durationKey()]: Math.min(T.durationSec / 60, durationKey() === 'quick_minutes' ? 15 : 60) });
      });
      break;
  }
}

function initKeyboard() {
  document.addEventListener('keydown', e => {
    audio.unlock();
    if (!$('#flip-overlay').classList.contains('hidden')) return overlayKey(e);

    const typing = !!e.target.closest?.('input, textarea, select, [contenteditable]');
    const k = e.key;
    const lower = k.toLowerCase();
    if (k === 'Escape') {
      if (!closeTopModal()) document.activeElement?.blur();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && lower === 'k') {
      e.preventDefault();
      $('#in-title').focus();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && lower === 'z' && !typing) {
      e.preventDefault();
      safe(runUndo)();
      return;
    }
    if (typing || modalStack.length || e.ctrlKey || e.metaKey || e.altKey) return;

    const sel = state.selectedId;
    const run = fn => { e.preventDefault(); safe(fn)(); };
    if (k === '/' || lower === 'n') return run(() => $('#in-title').focus());
    if (k === '?') return run(() => openModal('modal-keys'));
    if (k === ' ') return run(toggleFocus);
    if (lower === 'm') return run(() => openOverlay('mindful'));
    if (lower === 'r') return run(openReview);
    if (lower === 'f') return run(openHistory);
    if (lower === 'u') return run(runUndo);
    if (e.shiftKey && (k === 'ArrowUp' || k === 'K')) return run(() => reorderSelected(-1));
    if (e.shiftKey && (k === 'ArrowDown' || k === 'J')) return run(() => reorderSelected(1));
    if (k === 'ArrowUp' || lower === 'k') return run(() => navigate(0, -1));
    if (k === 'ArrowDown' || lower === 'j') return run(() => navigate(0, 1));
    if (k === 'ArrowLeft' || lower === 'h') return run(() => navigate(-1, 0));
    if (k === 'ArrowRight' || lower === 'l') return run(() => navigate(1, 0));
    if (lower === 'b') return run(blitz);
    if (lower === 't') {
      const t = findTask(sel);
      const step = firstOpenStep(t);
      if (t?.status === 'quick') return run(() => startQuick(t.id));
      return run(() => (t && step ? startStep(t.id, step.id) : (autoBind(), openOverlay('focus'))));
    }
    if (!sel) return;
    const map = { 1: 'inbox', 2: 'next', 3: 'focus', 4: 'done', 5: 'quick', q: 'quick', 0: 'someday' };
    if (lower in map) return run(() => moveTask(sel, map[lower]));
    if (lower === 's' || k === 'Enter') return run(() => openDecomp(sel));
    if (lower === 'x') {
      const t = findTask(sel);
      const step = firstOpenStep(t);
      if (step) return run(() => setStepDone(step.id, true));
      if (t?.status === 'quick') return run(() => moveTask(sel, 'done')); // step-less quick win: X = done
    }
    if (k === 'Delete' || k === 'Backspace') return run(() => deleteTask(sel));
  });
}

// -------------------------------------------------------------------------
// 15. BOOT
// -------------------------------------------------------------------------
function initBoard() {
  const handle = safe(async e => {
    const card = e.target.closest('.card, .someday-item');
    const btn = e.target.closest('[data-action]');
    if (card?.classList.contains('card') && state.selectedId !== Number(card.dataset.id)) select(Number(card.dataset.id));
    if (!btn) return;
    const id = card ? Number(card.dataset.id) : null;
    switch (btn.dataset.action) {
      case 'move': await moveTask(id, btn.dataset.to); break;
      case 'open': openDecomp(id); break;
      case 'delete': await deleteTask(id); break;
      case 'timer-step': startStep(id, Number(btn.dataset.step)); break;
      case 'quick-start': await startQuick(id); break;
      case 'blitz': await blitz(); break;
      case 'step-done': await setStepDone(Number(btn.dataset.step), true); break;
      case 'trim': await trimNext(); break;
      case 'archive': await archiveDone(); break;
      case 'surface': await act('POST', `/api/tasks/${id}/surface`); break;
      case 'history': safe(openHistory)(); break;
    }
  });
  $('#board').addEventListener('click', handle);
  $('#quick').addEventListener('click', handle);
  $('#someday-list').addEventListener('click', handle);
  $('#upcoming-list').addEventListener('click', handle);
  $('#quick').addEventListener('dblclick', e => {
    const card = e.target.closest('.card');
    if (card && !e.target.closest('button')) openDecomp(Number(card.dataset.id));
  });
  $('#board').addEventListener('change', safe(async e => {
    const sid = e.target.dataset.stepToggle;
    if (sid) await setStepDone(Number(sid), e.target.checked);
  }));
  $('#board').addEventListener('dblclick', e => {
    const card = e.target.closest('.card');
    if (card && !e.target.closest('button, input, label')) openDecomp(Number(card.dataset.id));
  });

  const toggle = $('#someday-toggle');
  const setOpen = open => {
    toggle.setAttribute('aria-expanded', String(open));
    $('#someday-list').classList.toggle('hidden', !open);
    try { localStorage.setItem('ib.someday.open', open ? '1' : '0'); } catch { /* ignore */ }
  };
  let open = false;
  try { open = localStorage.getItem('ib.someday.open') === '1'; } catch { /* ignore */ }
  setOpen(open);
  toggle.addEventListener('click', () => setOpen(toggle.getAttribute('aria-expanded') !== 'true'));

  const upToggle = $('#upcoming-toggle');
  upToggle.addEventListener('click', () => {
    const next = upToggle.getAttribute('aria-expanded') !== 'true';
    upToggle.setAttribute('aria-expanded', String(next));
    $('#upcoming-list').classList.toggle('hidden', !next);
  });

  // modals: backdrop + [data-close]
  $$('.modal').forEach(m => m.addEventListener('click', e => {
    if (e.target === m || e.target.closest('[data-close]')) closeModal(m.id);
  }));

  $('#btn-review').addEventListener('click', safe(openReview));
  $('#btn-history').addEventListener('click', safe(openHistory));
  $('#btn-mindful').addEventListener('click', () => openOverlay('mindful'));
  $('#btn-flip').addEventListener('click', () => { autoBind(); openOverlay('focus'); });
  $('#btn-settings').addEventListener('click', openSettings);
  $('#btn-backup-pill').addEventListener('click', openSettings);
  $('#btn-shortcuts').addEventListener('click', () => openModal('modal-keys'));
  $('#btn-sql').addEventListener('click', () => { openModal('modal-sql'); safe(runSql)(); });

  document.addEventListener('pointerdown', () => audio.unlock());
}

// -------------------------------------------------------------------------
// 15b. DAILY REVIEW, HISTORY SEARCH & LIVE SYNC
// -------------------------------------------------------------------------
async function openReview() {
  openModal('modal-review');
  await loadReview();
}

async function loadReview() {
  const data = await api('GET', '/api/review');
  const s = data.stats;
  const doneList = data.completed_today || [];
  const focus = data.current_focus;
  const candidates = data.candidates || [];
  $('#review-body').innerHTML = `
    <div class="review-stats">
      <div class="rstat"><b class="emerald">${s.done_today}</b><span>task${s.done_today === 1 ? '' : 's'} today</span></div>
      <div class="rstat"><b>${s.steps_today}</b><span>step${s.steps_today === 1 ? '' : 's'} ticked</span></div>
      <div class="rstat"><b>${esc(fmtDur(s.focus_seconds_today))}</b><span>focused</span></div>
      <div class="rstat"><b class="amber">${s.streak_days}d</b><span>streak</span></div>
    </div>

    <div class="review-sec">
      <div class="review-head">
        <h4>Completed today (${doneList.length})</h4>
        ${data.done_unarchived > 0 ? `<button class="btn btn-ghost btn-xs emerald" data-rev="archive">Archive ${data.done_unarchived} done</button>` : ''}
      </div>
      <div class="review-list">
        ${doneList.length ? doneList.map(t => `
          <div class="review-item">
            <span class="emerald">✓</span>
            <div class="grow">
              <span class="title">${esc(t.title)}</span>
              <span class="sub">${esc(fmtWhen(t.completed_at))}${t.spent_seconds > 0 ? ` · ⏱ ${esc(fmtDur(t.spent_seconds))}` : ''}${t.archived_at ? ' · archived' : ''}</span>
            </div>
          </div>`).join('') : '<p class="dim small mono">Nothing banked today yet — even one 2-minute step counts.</p>'}
      </div>
    </div>

    <div class="review-sec">
      <div class="review-head"><h4>Next doorknob (In Flight)</h4></div>
      ${focus ? `
        <div class="review-item">
          <span class="amber">🔥</span>
          <div class="grow">
            <span class="title">${esc(focus.title)}</span>
            <span class="sub">${focus.first_step ? `⚡ ${esc(focus.first_step)}` : 'No open step yet'}</span>
          </div>
          <span class="review-tag amber">In Flight</span>
        </div>` : '<p class="dim small mono">Nothing in Flight right now — pick one below so tomorrow starts easy.</p>'}
      ${candidates.length ? `
        <div class="review-list mt">
          ${candidates.map(c => `
            <div class="review-item">
              <span class="review-tag">${esc(c.status)}</span>
              <div class="grow">
                <span class="title">${esc(c.title)}</span>
                ${c.first_step ? `<span class="sub">⚡ ${esc(c.first_step)}</span>` : ''}
              </div>
              <button class="btn btn-amber btn-xs" data-rev="focus" data-id="${c.id}">⚡ Set In Flight</button>
            </div>`).join('')}
        </div>` : ''}
    </div>`;
}

function initReview() {
  $('#review-body').addEventListener('click', safe(async e => {
    const btn = e.target.closest('[data-rev]');
    if (!btn) return;
    if (btn.dataset.rev === 'archive') {
      await archiveDone();
      await loadReview();
    } else if (btn.dataset.rev === 'focus') {
      await moveTask(Number(btn.dataset.id), 'focus');
      await loadReview();
    }
  }));
}

async function openHistory() {
  openModal('modal-history');
  await loadHistory();
  requestAnimationFrame(() => $('#history-search').focus());
}

async function loadHistory() {
  const q = $('#history-search').value.trim();
  const scope = state.historyScope;
  const params = new URLSearchParams({ q, scope, limit: '100' });
  const data = await api('GET', `/api/history?${params}`);
  const rows = data.tasks || [];
  $('#history-meta').textContent = `${data.total} matching${data.total > rows.length ? ` (showing ${rows.length})` : ''}`;
  $('#history-list').innerHTML = rows.length ? rows.map(t => {
    const when = fmtWhen(t.archived_at || t.completed_at || t.updated_at);
    const actBtn = t.archived_at
      ? `<button class="btn btn-ghost btn-xs emerald" data-hact="unarchive" data-id="${t.id}">↩ Restore to Done</button>`
      : t.status === 'done'
        ? `<button class="btn btn-ghost btn-xs sky" data-hact="reopen" data-id="${t.id}">↩ Reopen</button>`
        : `<button class="btn btn-ghost btn-xs" data-hact="open" data-id="${t.id}">Open</button>`;
    return `
      <div class="history-item">
        <div class="grow">
          <div class="title">#${t.id} ${esc(t.title)}</div>
          <div class="meta">
            <span>${esc(t.archived_at ? 'archived' : t.status)}</span>
            <span>${esc(when)}</span>
            ${t.step_count ? `<span>${t.step_done_count}/${t.step_count} steps</span>` : ''}
            ${t.spent_seconds > 0 ? `<span>⏱ ${esc(fmtDur(t.spent_seconds))}</span>` : ''}
            ${t.repeat ? `<span class="badge-repeat">↻ ${esc(t.repeat)}</span>` : ''}
          </div>
        </div>
        ${actBtn}
      </div>`;
  }).join('') : `<p class="dim small mono">${q ? 'No stickies match that search.' : 'Nothing here yet.'}</p>`;
}

function initHistory() {
  let timer = null;
  $('#history-search').addEventListener('input', () => {
    clearTimeout(timer);
    timer = setTimeout(() => safe(loadHistory)(), 180);
  });
  $('#history-scope').addEventListener('click', safe(async e => {
    const btn = e.target.closest('button[data-scope]');
    if (!btn) return;
    state.historyScope = btn.dataset.scope;
    $$('#history-scope button').forEach(b => b.classList.toggle('on', b === btn));
    await loadHistory();
  }));
  $('#history-list').addEventListener('click', safe(async e => {
    const btn = e.target.closest('[data-hact]');
    if (!btn) return;
    const id = Number(btn.dataset.id);
    switch (btn.dataset.hact) {
      case 'unarchive':
        await act('POST', '/api/tasks/unarchive', { ids: [id] });
        toast(`Restored #${id} to Dopamine Pile.`, 'emerald');
        break;
      case 'reopen':
        await moveTask(id, 'inbox');
        await loadHistory();
        break;
      case 'open':
        closeModal('modal-history');
        openDecomp(id);
        break;
    }
  }));
}

function initLiveSync() {
  if (typeof EventSource === 'undefined') return;
  let syncTimer = null;
  let stale = false;
  const trigger = () => {
    if (document.hidden) { stale = true; return; }
    clearTimeout(syncTimer);
    syncTimer = setTimeout(() => safe(refresh)(), 150);
  };
  const es = new EventSource('/api/events');
  es.addEventListener('board', trigger);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden && stale) {
      stale = false;
      safe(refresh)();
    }
  });
}

async function boot() {
  loadTimer();
  initBoard();
  initDragDrop();
  initCapture();
  initDecomp();
  initSettingsAndData();
  initReview();
  initHistory();
  initMini();
  initOverlay();
  initKeyboard();
  initLiveSync();
  setInterval(loop, LOOP_MS);
  setInterval(() => { if (!state.serverDown) safe(refresh)(); }, 5 * 60 * 1000); // keep stats/someday fresh

  await safe(refresh)();

  const params = new URLSearchParams(location.search);
  if (params.has('mindful')) openOverlay('mindful');
  else if (params.has('timer')) { autoBind(); openOverlay('focus'); }

  if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('/sw.js').catch(err => console.warn('SW registration failed', err));
  }
}

boot();

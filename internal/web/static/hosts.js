// Hosts pages: live host metrics, charts, and the dialogs that add and remove a host.
//
// Samples are kept in this page's memory only. Nothing here writes a metric, a join
// command or a join address to storage, a URL or a log. Staleness is judged from when
// this page received a sample, never from the host's clock; the host's sampled_at only
// spaces points on the time axis.
(function () {
  'use strict';

  const WINDOW_MS = 15 * 60 * 1000;
  const HOUR_MS = 60 * 60 * 1000;
  const MAX_POINTS = 900;
  const SVG_NS = 'http://www.w3.org/2000/svg';
  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));

  const page = $('[data-hosts-page]');
  if (!page) return;
  const detail = page.dataset.hostsPage === 'detail';

  // ------------------------------------------------------------ preferences

  const prefs = () => BrineUI.live.read();
  // A host page on a wide window reads more: its containers.
  const wide = matchMedia('(min-width: 1441px)');

  // ------------------------------------------------------------ formatting

  const pad = n => String(n).padStart(2, '0');
  const clock = ms => { const d = new Date(ms); return `${pad(d.getHours())}:${pad(d.getMinutes())}`; };
  const clockSeconds = ms => `${clock(ms)}:${pad(new Date(ms).getSeconds())}`;
  function bytes(n) {
    const gib = 1 << 30, mib = 1 << 20;
    if (n >= gib) return String(Number((n / gib).toFixed(n / gib >= 100 ? 0 : 1))) + ' GiB';
    if (n >= mib) return Math.round(n / mib) + ' MiB';
    return n + ' B';
  }
  const percentText = v => (v == null ? '—' : v.toFixed(v < 10 && v > 0 ? 1 : 0) + '%');

  // ------------------------------------------------------------ series

  // Each metric reads a sample into a number or null (not reported), plus the raw
  // numbers behind it for the tooltip.
  const METRICS = {
    cpu: { label: 'CPU', unit: '%', max: 100, read: s => (s.cpu == null ? null : { v: s.cpu * 100 }) },
    mem: { label: 'Memory', unit: '%', max: 100, read: s => (s.memory_total > 0 && s.memory_available != null && s.memory_total != null
      ? { v: (s.memory_total - s.memory_available) / s.memory_total * 100, raw: `${bytes(s.memory_total - s.memory_available)} of ${bytes(s.memory_total)} used` } : null) },
    disk: { label: 'Disk', unit: '%', max: 100, read: s => (s.disk_total > 0 && s.disk_available != null
      ? { v: (s.disk_total - s.disk_available) / s.disk_total * 100, raw: `${bytes(s.disk_total - s.disk_available)} of ${bytes(s.disk_total)} used` } : null) },
    load: { label: 'Load per core', unit: '', max: 1, read: s => (s.load == null ? null : { v: s.load }) },
  };

  const hosts = new Map(); // id -> state
  function host(id) {
    if (!hosts.has(id)) hosts.set(id, { id, points: [], lastRecv: 0, notice: '', engineMissing: false, dead: '' });
    return hosts.get(id);
  }

  function ingest(id, s) {
    const st = host(id);
    const recv = Date.now();
    if (s.engine_changed) {
      st.points = [];
      st.recorded = [];
      st.since = recv;
      st.notice = `The engine on this host changed at ${clockSeconds(recv)}. Earlier readings were from a different engine and were cleared.`;
    }
    st.engineMissing = !s.engine_set;
    st.dead = '';
    const point = { t: s.sampled_at || recv, r: recv, s };
    st.points.push(point);
    st.anchor = point;
    st.lastRecv = recv;
    if (st.points.length > MAX_POINTS) st.points.splice(0, st.points.length - MAX_POINTS);
  }

  // Where a point sits in time, anchored on the newest sample's arrival so that the
  // host's own clock only spaces points.
  const displayTime = (st, p) => st.anchor.r - (st.anchor.t - p.t);

  function windowed(st, now) {
    if (!st.anchor) return [];
    return st.points.map(p => ({ ...p, x: displayTime(st, p) })).filter(p => p.x >= now - WINDOW_MS - 60000 && p.x <= now + 5000);
  }

  // What a host page's live charts draw: the live samples and the recorded minutes where there is no
  // sample. gap is how far the next point may be before the line is broken.
  function series(st, now, interval) {
    const liveGap = Math.max(2.5 * interval * 1000, 15000);
    const live = windowed(st, now).map(p => ({ ...p, gap: liveGap }));
    if (!detail || !st.recorded?.length) return live;
    const half = st.step / 2;
    const recorded = st.recorded
      .filter(p => p.x >= now - WINDOW_MS && p.x <= now && !(st.since && p.x - half < st.since) && !live.some(l => Math.abs(l.x - p.x) < half))
      .map(p => ({ ...p, t: p.x, gap: st.step * 1.5, recorded: true }));
    return [...recorded, ...live].sort((a, b) => a.x - b.x);
  }

  function stale(st, interval, now) {
    return st.lastRecv > 0 && now - st.lastRecv > Math.max(3 * interval * 1000, 15000);
  }

  // What the figure of a metric says. A live host's first sample has no CPU share, which needs two: until a second one
  // the newest recorded value stands for it, with its time (at), or none yet (waiting).
  function figure(st, key) {
    const metric = METRICS[key], gone = key === 'disk' && st.engineMissing;
    const live = !gone && st.anchor ? metric.read(st.anchor.s) : null;
    const sampled = st.points.length > 0;
    if (live || gone || st.points.length >= 2) return { reading: live, sampled };
    for (const p of [...(st.recorded || [])].reverse()) {
      const reading = metric.read(p.s);
      if (reading) return { reading, at: p.x };
    }
    // With Live updates off no sample is on its way, unless one was asked for.
    return { reading: null, sampled, waiting: !st.dead && (prefs().enabled || oneOff) };
  }

  // ------------------------------------------------------------ drawing

  function el(name, attrs = {}, parent) {
    const node = document.createElementNS(SVG_NS, name);
    for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, v);
    if (parent) parent.append(node);
    return node;
  }

  // Splits points into runs; a hole longer than gapMs, or a missing value, ends a run.
  function runs(points, metric, gapMs) {
    const out = [];
    let run = [], prev = null;
    for (const p of points) {
      const reading = metric.read(p.s);
      if (!reading || (prev && p.x - prev.x > (p.gap ? Math.max(p.gap, prev.gap) : gapMs))) { if (run.length) out.push(run); run = []; }
      if (reading) run.push({ x: p.x, v: reading.v });
      prev = reading ? p : null;
    }
    if (run.length) out.push(run);
    return out;
  }

  // A list's sparkline: the recorded hour, when Brine has it, then the live samples.
  // Without a value yet there is none.
  function sparkline(st, key, interval, now, isStale) {
    const metric = METRICS[key], w = 96, h = 22;
    const live = windowed(st, now);
    const first = live.length ? live[0].x : Infinity;
    const recorded = st.recorded?.length;
    const span = recorded ? HOUR_MS : WINDOW_MS;
    const pts = [...(st.recorded || []).filter(p => p.x >= now - span && p.x < first), ...live];
    if (!isStale && !st.dead && !pts.some(p => metric.read(p.s))) return null;
    const svg = el('svg', { class: 'ui-spark', width: w, height: h, viewBox: `0 0 ${w} ${h}` });
    const xs = x => (x - (now - span)) / span * w;
    // Scaled to its own range, so the line sits on the number's midline.
    const values = pts.map(p => metric.read(p.s)?.v).filter(v => v != null);
    const low = Math.min(...values), high = Math.max(...values), room = Math.max(10, high - low);
    const ys = v => h / 2 - (v - (low + high) / 2) / room * (h - 8);
    let last = null;
    for (const run of runs(pts, metric, recorded ? Math.max(st.step * 1.5, 15000) : Math.max(2.5 * interval * 1000, 15000))) {
      const d = run.map((p, i) => `${i ? 'L' : 'M'}${xs(p.x).toFixed(1)} ${ys(p.v).toFixed(1)}`).join('');
      el('path', { class: 'ui-chart-line', d }, svg);
      last = run[run.length - 1];
    }
    if (last) el('circle', { class: 'ui-chart-dot', cx: xs(last.x).toFixed(1), cy: ys(last.v).toFixed(1), r: 1.5 }, svg);
    const text = last ? percentText(last.v) : 'no value reported';
    const sentence = `${metric.label} ${text}${isStale ? ', last reported' : ''}, the last ${recorded ? 'hour' : '15 minutes'}`;
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', sentence);
    svg.dataset.tip = sentence;
    return svg;
  }

  // The recorded hour of a host, for the sparklines of a list. It is asked again
  // before the live samples kept no longer reach back to it.
  const RECORD_MS = 10 * 60 * 1000;
  // The recorded points that say something, without the steps that are only holes.
  const measured = st => (st.recorded || []).filter(p => p.s.cpu != null || p.s.memory_available != null);
  async function record(st) {
    st.recordedAt = Date.now();
    st.recorded ||= [];
    try {
      const response = await fetch(`/web/hosts/${encodeURIComponent(st.id)}/history?range=1h`, { credentials: 'same-origin', cache: 'no-store' });
      if (!response.ok) return;
      const body = await response.json();
      st.step = body.step_ms;
      // A step with nothing recorded is kept: it breaks the line. The one still under way is not one yet.
      const now = Date.now(), share = v => (v == null ? {} : { total: 1, free: 1 - v });
      st.recorded = body.points.filter(p => p.cpu != null || p.memory != null || p.disk != null || p.load != null || Date.parse(p.start) + body.step_ms <= now).map(p => ({
        x: Date.parse(p.start) + body.step_ms / 2,
        s: { cpu: p.cpu, load: p.load, memory_total: share(p.memory).total, memory_available: share(p.memory).free, disk_total: share(p.disk).total, disk_available: share(p.disk).free },
      }));
      if (measured(st).length) render();
    } catch (_) { /* the live samples are enough */ }
  }

  function setMeter(fig, label, { reading, at, waiting, sampled }, isStale) {
    const meter = $('[data-meter]', fig), wait = $('[data-wait]', fig);
    if (!meter) return;
    meter.hidden = !reading;
    wait.hidden = Boolean(reading);
    if (!reading) {
      $('[aria-hidden]', wait).textContent = waiting ? '…' : '—';
      $('.sr-only', wait).textContent = waiting ? `${label} not reported yet` : `${label} not ${sampled ? 'reported' : 'read'}`;
      return;
    }
    const text = percentText(reading.v);
    const sentence = `${label} ${text}${at ? `, last reported at ${clock(at)}` : isStale ? ', last reported' : ''}`;
    isStale ||= Boolean(at);
    meter.classList.toggle('ui-meter-hot', reading.v >= 90);
    meter.classList.toggle('ui-meter-stale', isStale);
    $('.ui-meter-value', meter).textContent = text;
    const bar = $('.ui-meter', meter);
    bar.setAttribute('aria-label', sentence);
    bar.dataset.tip = sentence;
    $('rect', bar).setAttribute('width', Math.min(100, Math.max(2, reading.v)));
  }

  function drawChart(box, st, key, interval, now, isStale) {
    const metric = METRICS[key];
    const W = Math.max(200, box.clientWidth), H = box.clientHeight || 132, L = 38, R = 8, T = 8, B = 20;
    const iw = W - L - R, ih = H - T - B;
    const pts = series(st, now, interval);
    let max = metric.max;
    if (key === 'load') {
      const top = Math.max(0, ...pts.map(p => metric.read(p.s)?.v ?? 0));
      max = Math.max(1, Math.ceil(top * 2) / 2);
    }
    const t0 = now - WINDOW_MS;
    const x = ms => L + (ms - t0) / WINDOW_MS * iw;
    const y = v => T + ih - Math.min(1, v / max) * ih;
    const svg = el('svg', { width: W, height: H, viewBox: `0 0 ${W} ${H}` });
    for (const g of [0, 0.5, 1]) {
      const gy = y(g * max);
      el('line', { class: 'ui-chart-gridline', x1: L, x2: W - R, y1: gy, y2: gy }, svg);
      const label = el('text', { class: 'ui-chart-axis', x: L - 6, y: gy + 3, 'text-anchor': 'end' }, svg);
      label.textContent = metric.unit === '%' ? `${g * max}%` : String(g * max);
    }
    const runList = runs(pts, metric);
    if (isStale && st.anchor) {
      const from = Math.min(W - R, x(st.anchor.r)), id = `hatch-${key}`;
      const defs = el('defs', {}, svg);
      const pattern = el('pattern', { id, width: 6, height: 6, patternUnits: 'userSpaceOnUse', patternTransform: 'rotate(45)' }, defs);
      el('line', { class: 'ui-chart-hatch', x1: 0, y1: 0, x2: 0, y2: 6 }, pattern);
      el('rect', { x: from, y: T, width: Math.max(0, W - R - from), height: ih, fill: `url(#${id})` }, svg);
      const note = el('text', { class: 'ui-chart-axis', x: (from + W - R) / 2, y: T + ih / 2, 'text-anchor': 'middle' }, svg);
      note.textContent = `no data since ${clock(st.lastRecv)}`;
    }
    for (const run of runList) {
      const first = run[0], last = run[run.length - 1];
      if (run.length > 1) {
        const area = `M${x(first.x)} ${T + ih}` + run.map(p => `L${x(p.x)} ${y(p.v)}`).join('') + `L${x(last.x)} ${T + ih}Z`;
        el('path', { class: 'ui-chart-area', d: area }, svg);
      }
      const d = run.map((p, i) => `${i ? 'L' : 'M'}${x(p.x).toFixed(1)} ${y(p.v).toFixed(1)}`).join('');
      el('path', { class: 'ui-chart-line', d }, svg);
    }
    const lastRun = runList[runList.length - 1];
    const lastPoint = lastRun && lastRun[lastRun.length - 1];
    if (lastPoint) el('circle', { class: 'ui-chart-dot', cx: x(lastPoint.x), cy: y(lastPoint.v), r: 3.5 }, svg);
    const startLabel = el('text', { class: 'ui-chart-axis', x: L, y: H - 4 }, svg);
    startLabel.textContent = clock(t0);
    const endLabel = el('text', { class: 'ui-chart-axis', x: W - R, y: H - 4, 'text-anchor': 'end' }, svg);
    endLabel.textContent = clock(now);

    // Crosshair, tooltip and keyboard reading.
    const cross = el('line', { class: 'ui-chart-cross', y1: T, y2: T + ih, display: 'none' }, svg);
    const dot = el('circle', { class: 'ui-chart-dot', r: 4, display: 'none' }, svg);
    const tip = document.createElement('div');
    tip.className = 'ui-chart-tip';
    tip.hidden = true;
    box.replaceChildren(svg, tip);
    const usable = pts;
    const show = index => {
      if (!usable.length) return;
      index = Math.max(0, Math.min(usable.length - 1, index));
      box._i = index;
      const p = usable[index], reading = metric.read(p.s);
      cross.setAttribute('display', ''); cross.setAttribute('x1', x(p.x)); cross.setAttribute('x2', x(p.x));
      if (reading) { dot.setAttribute('display', ''); dot.setAttribute('cx', x(p.x)); dot.setAttribute('cy', y(reading.v)); } else dot.setAttribute('display', 'none');
      const value = reading ? (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2)) : p.recorded ? 'Not recorded' : 'Not reported';
      tip.replaceChildren();
      const strong = document.createElement('b');
      // A recorded minute has no byte counts.
      strong.textContent = value + (!p.recorded && reading?.raw ? ` · ${reading.raw}` : '');
      const when = document.createElement('span');
      when.textContent = `${clockSeconds(p.t)}`;
      tip.append(strong, when);
      tip.hidden = false;
      tip.style.left = Math.min(W - 190, Math.max(0, x(p.x) + 10)) + 'px';
      box.setAttribute('aria-valuetext', `${value} at ${clockSeconds(p.t)}`);
    };
    const hide = () => { cross.setAttribute('display', 'none'); dot.setAttribute('display', 'none'); tip.hidden = true; };
    follow(box, svg, show, hide, {
      timeAt: px => t0 + (px - L) / iw * WINDOW_MS,
      nearest: ms => usable.reduce((best, p, i) => (Math.abs(p.x - ms) < Math.abs(usable[best].x - ms) ? i : best), 0),
      timeOf: i => usable[i].x,
      count: usable.length,
    });
  }

  // Reading a chart by mouse or by the arrow keys. A chart is drawn again with every sample: what is being read stays.
  // The box is the same one each time, so it is what hears the mouse.
  function follow(box, svg, show, hide, { timeAt, nearest, timeOf, count }) {
    const again = () => { if (count) show(nearest(box._read.ms ?? timeAt(box._read.x - svg.getBoundingClientRect().left))); };
    const stop = () => { box._read = null; hide(); };
    box.onmousemove = event => { box._read = { x: event.clientX }; again(); };
    box.onmouseleave = stop;
    box.onblur = stop;
    box.onkeydown = event => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
      event.preventDefault(); event.stopPropagation();
      if (!count) return;
      show((box._i ?? count - 1) + (event.key === 'ArrowLeft' ? -1 : 1));
      box._read = { ms: timeOf(box._i) };
    };
    if (box._read) again();
  }

  function valuesTable(wrap, st, key, now) {
    const metric = METRICS[key];
    const pts = series(st, now, liveInterval).slice(-12).reverse();
    if (!pts.length) { wrap.replaceChildren(); return; }
    const table = document.createElement('table');
    table.className = 'ui-mini-table';
    const body = document.createElement('tbody');
    for (const p of pts) {
      const reading = metric.read(p.s);
      const row = body.insertRow();
      row.insertCell().textContent = clockSeconds(p.t);
      row.insertCell().textContent = reading ? (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2)) + (!p.recorded && reading.raw ? ` · ${reading.raw}` : '') : p.recorded ? 'not recorded' : 'not reported';
    }
    table.append(body);
    wrap.replaceChildren(table);
  }

  // ------------------------------------------------------------ history

  // A host page's 1 h, 24 h and 7 d charts read what Brine recorded, one point a
  // step. A step with nothing recorded is drawn as a hatched "not recorded" band,
  // never as zero.
  const HISTORY = {
    cpu: p => (p.cpu == null ? null : p.cpu * 100),
    mem: p => (p.memory == null ? null : p.memory * 100),
    disk: p => (p.disk == null ? null : p.disk * 100),
    load: p => p.load,
  };
  const RANGE_TEXT = { '1h': 'last hour', '24h': 'last 24 hours', '7d': 'last 7 days' };
  let range = 'live', history = null, historyTimer = 0, historyGeneration = 0;
  const day = ms => new Date(ms).toLocaleDateString(undefined, { weekday: 'short' });
  // Ranges over a day name the day too, so that both ends of the axis differ.
  const historyClock = ms => (range === '1h' ? clock(ms) : `${day(ms)} ${clock(ms)}`);
  const valueText = (key, v, p) => (v == null ? (p && p.t + history.step > Date.now() ? 'Not recorded yet' : 'Not recorded') : (METRICS[key].unit === '%' ? percentText(v) : v.toFixed(2)));

  async function loadHistory() {
    const want = range, generation = ++historyGeneration;
    if (want === 'live') return;
    try {
      const response = await fetch(`/web/hosts/${encodeURIComponent(page.dataset.host)}/history?range=${want}`, { credentials: 'same-origin', cache: 'no-store' });
      if (!response.ok) throw new Error(String(response.status));
      const body = await response.json();
      if (generation !== historyGeneration || range !== want) return;
      history = { from: Date.parse(body.from), to: Date.parse(body.to), step: body.step_ms, points: body.points.map(p => ({ ...p, t: Date.parse(p.start) })), error: body.error || '' };
      setLive(history.error);
    } catch (_) {
      if (generation !== historyGeneration) return;
      setLive('Could not read the recorded history. What is shown may be out of date.');
    }
    render();
  }

  function drawHistory(box, key) {
    const metric = METRICS[key], read = HISTORY[key];
    const W = Math.max(200, box.clientWidth), H = box.clientHeight || 132, L = 38, R = 8, T = 8, B = 20;
    const iw = W - L - R, ih = H - T - B;
    const { from, to, step, points } = history;
    let max = metric.max;
    if (key === 'load') max = Math.max(1, Math.ceil(Math.max(0, ...points.map(p => read(p) ?? 0)) * 2) / 2);
    const x = ms => L + (ms - from) / (to - from) * iw;
    const y = v => T + ih - Math.min(1, v / max) * ih;
    const mid = p => p.t + step / 2;
    const svg = el('svg', { width: W, height: H, viewBox: `0 0 ${W} ${H}` });
    for (const g of [0, 0.5, 1]) {
      const gy = y(g * max);
      el('line', { class: 'ui-chart-gridline', x1: L, x2: W - R, y1: gy, y2: gy }, svg);
      const label = el('text', { class: 'ui-chart-axis', x: L - 6, y: gy + 3, 'text-anchor': 'end' }, svg);
      label.textContent = metric.unit === '%' ? `${g * max}%` : String(g * max);
    }
    // Steps with nothing recorded, merged into bands.
    const id = `history-hatch-${key}`;
    const pattern = el('pattern', { id, width: 6, height: 6, patternUnits: 'userSpaceOnUse', patternTransform: 'rotate(45)' }, el('defs', {}, svg));
    el('line', { class: 'ui-chart-hatch', x1: 0, y1: 0, x2: 0, y2: 6 }, pattern);
    const runs = [];
    let band = null, run = [];
    // The step still under way has nothing yet; it is left blank, not hatched.
    const now = Date.now();
    for (const p of points) {
      const v = read(p);
      if (v == null && p.t + step > now) { if (band) { drawBand(band); band = null; } if (run.length) { runs.push(run); run = []; } continue; }
      if (v == null) {
        if (run.length) { runs.push(run); run = []; }
        if (!band) band = { start: p.t, end: p.t + step }; else band.end = p.t + step;
        continue;
      }
      if (band) { drawBand(band); band = null; }
      run.push({ x: mid(p), v });
    }
    if (band) drawBand(band);
    if (run.length) runs.push(run);
    function drawBand(b) {
      const bx = x(b.start), bw = Math.max(1, x(b.end) - bx);
      el('rect', { x: bx, y: T, width: bw, height: ih, fill: `url(#${id})` }, svg);
      if (bw > 80) {
        const t = el('text', { class: 'ui-chart-axis', x: bx + bw / 2, y: T + ih / 2, 'text-anchor': 'middle' }, svg);
        t.textContent = 'not recorded';
      }
    }
    for (const r of runs) {
      const first = r[0], last = r[r.length - 1];
      if (r.length > 1) el('path', { class: 'ui-chart-area', d: `M${x(first.x)} ${T + ih}` + r.map(p => `L${x(p.x)} ${y(p.v)}`).join('') + `L${x(last.x)} ${T + ih}Z` }, svg);
      const d = r.map((p, i) => `${i ? 'L' : 'M'}${x(p.x).toFixed(1)} ${y(p.v).toFixed(1)}`).join('');
      el('path', { class: 'ui-chart-line', d }, svg);
      if (r.length === 1) el('circle', { class: 'ui-chart-dot', cx: x(first.x), cy: y(first.v), r: 2.5 }, svg);
    }
    el('text', { class: 'ui-chart-axis', x: L, y: H - 4 }, svg).textContent = historyClock(from);
    el('text', { class: 'ui-chart-axis', x: W - R, y: H - 4, 'text-anchor': 'end' }, svg).textContent = historyClock(to);

    const cross = el('line', { class: 'ui-chart-cross', y1: T, y2: T + ih, display: 'none' }, svg);
    const dot = el('circle', { class: 'ui-chart-dot', r: 4, display: 'none' }, svg);
    const tip = document.createElement('div');
    tip.className = 'ui-chart-tip';
    tip.hidden = true;
    box.replaceChildren(svg, tip);
    box.setAttribute('aria-label', `${metric.label}, ${RANGE_TEXT[range]}, one point every ${Math.round(step / 60000)} minutes. Use the left and right arrow keys to read values.`);
    const show = index => {
      if (!points.length) return;
      index = Math.max(0, Math.min(points.length - 1, index));
      box._i = index;
      const p = points[index], v = read(p);
      cross.setAttribute('display', ''); cross.setAttribute('x1', x(mid(p))); cross.setAttribute('x2', x(mid(p)));
      if (v != null) { dot.setAttribute('display', ''); dot.setAttribute('cx', x(mid(p))); dot.setAttribute('cy', y(v)); } else dot.setAttribute('display', 'none');
      const strong = document.createElement('b');
      strong.textContent = valueText(key, v, p);
      const when = document.createElement('span');
      when.textContent = `${historyClock(p.t)}–${clock(p.t + step)}`;
      tip.replaceChildren(strong, when);
      tip.hidden = false;
      tip.style.left = Math.min(W - 190, Math.max(0, x(mid(p)) + 10)) + 'px';
      box.setAttribute('aria-valuetext', `${strong.textContent}, ${when.textContent}`);
    };
    const hide = () => { cross.setAttribute('display', 'none'); dot.setAttribute('display', 'none'); tip.hidden = true; };
    follow(box, svg, show, hide, {
      timeAt: px => from + (px - L) / iw * (to - from),
      nearest: ms => Math.floor((ms - from) / step),
      timeOf: i => mid(points[i]),
      count: points.length,
    });
  }

  function historyTable(wrap, key) {
    const read = HISTORY[key];
    const table = document.createElement('table');
    table.className = 'ui-mini-table';
    const body = document.createElement('tbody');
    for (const p of history.points.slice(-12).reverse()) {
      const row = body.insertRow();
      row.insertCell().textContent = historyClock(p.t);
      row.insertCell().textContent = valueText(key, read(p)).replace('Not recorded', 'not recorded');
    }
    table.append(body);
    wrap.replaceChildren(table);
  }

  // A chart's heading is the reading of now, whatever range the chart shows.
  const headed = st => page.dataset.hostMetrics === 'live' || Boolean(st?.anchor);
  function headline(card, st, now) {
    const key = card.dataset.chartCard, metric = METRICS[key], { reading, at, waiting } = figure(st, key);
    $('[data-value]', card).textContent = reading ? (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2)) : waiting ? '…' : '';
    $('[data-sub]', card).textContent = at ? `last reported ${clock(at)}` : !reading ? (waiting ? '' : st.points.length ? 'not reported' : 'not read') : stale(st, liveInterval, now) ? 'last reported' : '';
  }

  function renderHistory(now) {
    const notice = $('[data-chart-notice]'), st = host(page.dataset.host);
    if (notice) notice.hidden = true;
    for (const card of $$('[data-chart-card]')) {
      const key = card.dataset.chartCard;
      const sub = $('[data-sub]', card), box = $('[data-chart]', card);
      if (headed(st)) headline(card, st, now);
      else { $('[data-value]', card).textContent = ''; sub.textContent = ''; }
      if (!history) { sub.textContent = 'reading'; box.replaceChildren(); continue; }
      if (!headed(st) && history.points.every(p => HISTORY[key](p) == null)) sub.textContent = 'not recorded';
      drawHistory(box, key);
      historyTable($('[data-values]', card), key);
    }
  }

  for (const button of $$('[data-range]')) {
    button.addEventListener('click', () => {
      if (button.disabled || range === button.dataset.range) return;
      range = button.dataset.range;
      for (const b of $$('[data-range]')) b.setAttribute('aria-pressed', String(b === button));
      history = null;
      clearTimeout(historyTimer); historyTimer = 0;
      if (range === 'live') {
        historyGeneration++;
        for (const card of $$('[data-chart-card]')) { $('[data-chart]', card).replaceChildren(); $('[data-value]', card).textContent = ''; $('[data-sub]', card).textContent = ''; $('[data-chart]', card).setAttribute('aria-label', `${METRICS[card.dataset.chartCard].label}, last 15 minutes. Use the left and right arrow keys to read values.`); }
        setLive('');
      }
      render();
      if (range !== 'live') loadHistory().then(sync);
    });
  }

  // ------------------------------------------------------------ render

  let liveInterval = 5;

  function render() {
    const now = Date.now();
    if (detail && range !== 'live') renderHistory(now);
    else if (detail) renderDetail(now);
    else renderList(now);
  }

  function liveNote(st, isStale) {
    const bits = [];
    if (st.dead) bits.push(st.dead);
    else if (isStale) bits.push(`no reading since ${clock(st.lastRecv)}`);
    if (st.engineMissing && st.lastRecv && !st.dead) bits.push('engine unavailable');
    return bits.join(', ');
  }

  function renderList(now) {
    for (const row of $$('[data-host-rows] [data-host]')) {
      const live = row.dataset.hostMetrics === 'live';
      if (!live && !$('[data-last]', row)) continue;
      const st = host(row.dataset.host);
      if (!(now - st.recordedAt < RECORD_MS) && row.closest('[data-history]')) record(st);
      const note = $('[data-live-note]', row);
      if (!live) {
        // A silent host: what Brine recorded of it, drawn as old.
        if (!measured(st).length) continue;
        const end = measured(st).at(-1).x;
        const old = { recorded: st.recorded, step: st.step, points: [], dead: 'silent' };
        for (const cell of $$('[data-spark]', row)) {
          const line = sparkline(old, cell.dataset.spark, liveInterval, end, true);
          line.classList.add('ui-spark-stale');
          cell.replaceChildren(line);
        }
        continue;
      }
      const isStale = stale(st, liveInterval, now);
      for (const cell of st.anchor ? $$('[data-spark]', row) : []) {
        const line = sparkline(st, cell.dataset.spark, liveInterval, now, isStale);
        line?.classList.toggle('ui-spark-stale', isStale);
        cell.replaceChildren(...(line ? [line] : []));
      }
      for (const fig of $$('[data-fig]', row)) {
        const key = fig.dataset.fig;
        setMeter(fig, METRICS[key].label, figure(st, key), isStale);
      }
      // The words beside the name say it already where something is wrong.
      if (note && st.anchor) { const text = row.dataset.level === 'ok' ? liveNote(st, isStale) : ''; note.textContent = text; note.hidden = !text; }
    }
  }

  function renderDetail(now) {
    const notice = $('[data-chart-notice]');
    const seeds = page.hasAttribute('data-history') && $('[data-chart-card]');
    const st = host(page.dataset.host);
    if (headed(st)) for (const card of $$('[data-chart-card]')) headline(card, st, now);
    // The recorded minutes are read once, and again on Refresh and on coming back to the page.
    if (seeds && st.recordedAt === undefined && document.visibilityState === 'visible') record(st);
    if (!st.anchor && st.recorded?.length) {
      if (st.dead) setLive(st.dead);
      for (const card of $$('[data-chart-card]')) {
        const key = card.dataset.chartCard;
        drawChart($('[data-chart]', card), st, key, liveInterval, now, false);
        valuesTable($('[data-values]', card), st, key, now);
      }
      return;
    }
    if (!st.anchor) { if (st.dead) setLive(st.dead); return; }
    const isStale = stale(st, liveInterval, now);
    if (notice) { notice.textContent = st.notice; notice.hidden = !st.notice; }
    for (const card of $$('[data-chart-card]')) {
      const key = card.dataset.chartCard;
      drawChart($('[data-chart]', card), st, key, liveInterval, now, isStale);
      valuesTable($('[data-values]', card), st, key, now);
    }
    // The notice at the top says it already where the engine is gone.
    for (const note of $$('[data-live-note]')) { const text = liveNote($('[data-host-state="engine unavailable"]') ? { ...st, engineMissing: false } : st, isStale); note.textContent = text; note.hidden = !text; }
  }

  // ------------------------------------------------------------ live stream

  let source = null, oneOff = false, retry = 0, redrawTimer = 0, refreshTimer = 0, paused = false;
  const liveHosts = () => $$('[data-host-metrics="live"]').map(n => n.dataset.host).filter(Boolean);
  const eligible = () => document.visibilityState === 'visible' && !document.querySelector('dialog[open]');
  function setLive(text) { for (const n of $$('[data-hosts-live]')) n.textContent = text; }

  function closeStream() { source?.close(); source = null; oneOff = false; clearTimeout(retry); retry = 0; }

  function openStream({ once = false } = {}) {
    closeStream();
    const ids = liveHosts();
    if (!ids.length) return;
    const p = prefs();
    liveInterval = once ? 1 : p.interval;
    const query = new URLSearchParams();
    for (const id of ids) query.append('host', id);
    if (once) query.set('once', '1'); else query.set('interval', String(p.interval));
    const es = new EventSource('/web/hosts/stream?' + query);
    source = es;
    oneOff = once;
    es.addEventListener('sample', event => {
      try { const s = JSON.parse(event.data); ingest(s.host, s); } catch (_) { return; }
      render();
    });
    es.addEventListener('state', event => {
      let s; try { s = JSON.parse(event.data); } catch (_) { return; }
      const st = host(s.host);
      switch (s.state) {
        case 'streaming': st.dead = ''; break;
        case 'disconnected': st.dead = 'This host is not connected.'; break;
        case 'ended': st.dead = `The connection to this host ended${st.lastRecv ? ' after ' + clock(st.lastRecv) : ''}.`; break;
        case 'unavailable': st.dead = s.reason === 'ENGINE_UNAVAILABLE' ? 'Engine unavailable: the agent could not reach its engine.' : `The host did not start metrics${s.reason ? ' (' + s.reason.toLowerCase().replace(/_/g, ' ') + ')' : ''}.`; break;
        case 'unknown': case 'gone': st.dead = ''; break;
        case 'done': break;
      }
      render();
    });
    es.onerror = () => {
      // The browser would reconnect by itself; do it on our terms instead.
      if (source !== es) return;
      es.close(); source = null; oneOff = false;
      if (!once && eligible() && prefs().enabled) retry = setTimeout(sync, 10000);
    };
    es.addEventListener('state', event => {
      // A stream that ended or failed is tried again later, unless the host said no.
      try {
        const s = JSON.parse(event.data);
        if (['ended', 'disconnected', 'unavailable'].includes(s.state) && !once && s.reason !== 'ACCESS_DENIED' && s.reason !== 'UNSUPPORTED') {
          clearTimeout(retry); retry = setTimeout(() => { retry = 0; if (eligible() && prefs().enabled) openStream(); }, 10000);
        }
      } catch (_) { /* ignore */ }
    });
  }

  let lastNote = null;
  function note(text) { if (text !== lastNote) { lastNote = text; setLive(text); } }

  // sync brings the stream and the refresh timer in line with what may run now.
  function sync() {
    const p = prefs();
    const live = p.enabled && eligible() && !paused;
    if (!live || range === 'live') { clearTimeout(historyTimer); historyTimer = 0; }
    else if (!historyTimer) historyTimer = setTimeout(async () => { historyTimer = 0; await loadHistory(); sync(); }, 60000);
    if (!live) {
      clearTimeout(refreshTimer); refreshTimer = 0;
      if (!oneOff) closeStream();
      note(p.enabled === false ? 'Live updates are off. Use Refresh to read the hosts now.' : '');
      return;
    }
    note('');
    if (!source || oneOff) openStream();
    // The Dashboard reads its rows with the rest of the page.
    if (!page.hasAttribute('data-hosts-owned') && !refreshTimer) refreshTimer = setTimeout(async () => { refreshTimer = 0; await refreshRegion(); sync(); }, p.interval * 1000);
  }

  // ------------------------------------------------------------ region refresh

  // Re-reads the page and swaps only the part that shows state, so charts and
  // dialogs on the page are untouched.
  let lastRegion = '';
  async function refreshRegion() {
    // The settings that show what the host reports; Brine's own host has none.
    const selectors = detail ? ['#host-head', ...($('#host-reported') ? ['#host-reported'] : [])] : ['#hosts-head', '#hosts-region'];
    if (!selectors.every(selector => $(selector))) return false;
    try {
      const response = await fetch(location.href, { credentials: 'same-origin', headers: { Accept: 'text/html', 'X-Brine-Wait': 'all' }, cache: 'no-store' });
      if (!response.ok || new URL(response.url).pathname === '/login') throw new Error(String(response.status));
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      const next = selectors.map(selector => $(selector, doc));
      if (next.some(node => !node)) throw new Error('missing');
      const text = next.map(node => node.outerHTML).join('');
      // The same answer again is left alone, so nothing under the reader moves.
      if (text !== lastRegion) {
        lastRegion = text;
        const before = liveHosts().join(',');
        const focused = document.activeElement?.id;
        selectors.forEach((selector, i) => {
          $(selector).replaceWith(document.importNode(next[i], true));
          window.htmx?.process($(selector));
          document.dispatchEvent(new CustomEvent('htmx:afterSwap', { detail: { target: $(selector) } }));
        });
        if (focused && document.activeElement === document.body) document.getElementById(focused)?.focus({ preventScroll: true });
        if (detail) { const meta = $('[data-hosts-page]'); const fresh = $('[data-hosts-page]', doc); if (meta && fresh) meta.dataset.hostMetrics = fresh.dataset.hostMetrics; }
        render();
        if (liveHosts().join(',') !== before && source) openStream();
      }
      for (const selector of selectors) $(selector).removeAttribute('data-stale');
      return true;
    } catch (_) {
      for (const selector of selectors) $(selector)?.setAttribute('data-stale', '');
      setLive('Could not refresh. What is shown may be out of date.');
      return false;
    }
  }

  // The page was drawn before every host had answered: it is read once more.
  if ($('#hosts-region[data-still-reading]')) refreshRegion().then(() => render());

  // The Dashboard's rows arrive and change with the page's own reads.
  let watched = '';
  document.addEventListener('htmx:afterSwap', event => {
    if (event.detail.target?.id !== 'stack-inventory') return;
    const now = liveHosts().join(',');
    render();
    if (now !== watched) { watched = now; closeStream(); sync(); }
  });

  // What was recorded is read again where the live samples have a hole: after the page was away, and on Refresh.
  const rerecord = () => { const st = detail && hosts.get(page.dataset.host); if (st) st.recordedAt = undefined; };
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible' && prefs().enabled) { rerecord(); render(); } });

  // ------------------------------------------------------------ containers

  // The busiest containers below a wide host page's charts: read while the page is seen, and again as Live updates says,
  // but no more than every 15 seconds.
  const busy = $('[data-host-busy]');
  const EVERY = 15000;
  let busyAt = 0, busyReading = false;
  async function readBusy() {
    busyReading = true;
    busyAt = Date.now();
    try {
      const response = await fetch(`/web/hosts/${encodeURIComponent(page.dataset.host)}/usage`, { credentials: 'same-origin', cache: 'no-store', signal: AbortSignal.timeout(20000) });
      if (!response.ok || response.redirected) throw new Error(String(response.status));
      const part = new DOMParser().parseFromString(await response.text(), 'text/html').querySelector('[data-host-usage-result]');
      if (!part) throw new Error('missing');
      // The focus stays on its container, and the same answer again moves nothing.
      if (busy.innerHTML !== part.outerHTML) {
        const focused = busy.contains(document.activeElement) && document.activeElement.getAttribute('href');
        busy.replaceChildren(part);
        if (focused) [...busy.querySelectorAll('a')].find(a => a.getAttribute('href') === focused)?.focus({ preventScroll: true });
      }
      busy.removeAttribute('data-stale');
    } catch (_) {
      busy.setAttribute('data-stale', '');
      if (!busy.firstElementChild) busy.textContent = 'Containers not readable';
    }
    busyReading = false;
  }
  function busyDue() {
    if (busyReading || !wide.matches || !eligible()) return false;
    if (!busyAt) return true;
    const { enabled, interval } = prefs();
    return enabled && Date.now() - busyAt >= Math.max(interval * 1000, EVERY) - 500;
  }
  const checkBusy = () => { if (busyDue()) readBusy(); };
  if (busy) setInterval(checkBusy, 1000);
  wide.addEventListener('change', () => { render(); if (busy) checkBusy(); });

  document.addEventListener('click', async event => {
    if (!event.target.closest('[data-hosts-refresh]')) return;
    setLive('Refreshing…');
    rerecord();
    busyAt = 0;
    if (busy) checkBusy();
    if (!page.hasAttribute('data-hosts-owned')) await refreshRegion();
    if (!prefs().enabled || !source) openStream({ once: true });
    lastNote = null; sync();
  });
  for (const event of ['visibilitychange', 'focusin', 'focusout']) document.addEventListener(event, () => queueMicrotask(sync));
  window.addEventListener('storage', event => { if (event.key === BrineUI.live.key || event.key === null) sync(); });
  window.addEventListener('pagehide', () => { paused = true; closeStream(); });
  window.addEventListener('pageshow', () => { paused = false; sync(); });
  new MutationObserver(sync).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
  redrawTimer = setInterval(render, 5000);
  render();

  // ------------------------------------------------------------ add and edit dialog

  const dialog = $('[data-host-dialog]');
  let command = '', expiryTimer = 0, watchTimer = 0, generation = 0;
  if (dialog) {
    const form = $('[data-host-form]', dialog), steps = { form: $('[data-step="form"]', dialog), result: $('[data-step="result"]', dialog) };
    const errorLine = $('[data-host-error]', dialog), submit = $('[data-host-submit]', dialog);
    const urlInput = $('#host-brine-url', dialog), urlWarning = $('[data-url-warning]', dialog), addressOpens = $('[data-address-opens]', dialog), deployWarning = $('[data-deploy-warning]', dialog), rootlessNote = $('[data-rootless-note]', dialog), engineSwitch = $('[data-engine-switch]', dialog);
    const preview = $('[data-command]', dialog);
    const status = $('[data-result-status]', dialog), waitingText = status.textContent;
    const openAddress = () => { if (addressOpens.getAttribute('aria-expanded') !== 'true') addressOpens.click(); };

    const unreachable = value => {
      try {
        const host = new URL(value).hostname.replace(/^\[|\]$/g, '').toLowerCase();
        return host === 'localhost' || host.endsWith('.localhost') || /^127\./.test(host) || host === '::1' || host === '0.0.0.0';
      } catch (_) { return false; }
    };
    const refreshWarnings = () => {
      urlWarning.hidden = !unreachable(urlInput.value);
      $('[data-address]', addressOpens).textContent = urlInput.value;
      deployWarning.hidden = form.elements.access.value !== 'deploy';
      rootlessNote.hidden = form.elements.engine.value !== 'podman-rootless';
      // A console needs deploy access: a disabled box is not sent.
      const consoleBox = form.elements.console;
      if (consoleBox) {
        const offered = form.elements.access.value === 'deploy';
        consoleBox.disabled = $('[data-console-field]', dialog).hidden = !offered;
        if (!offered) consoleBox.checked = false;
      }
      // With deploy access an agent always upgrades by itself.
      const upgradeBox = form.elements.self_upgrade;
      if (upgradeBox) upgradeBox.disabled = $('[data-upgrade-field]', dialog).hidden = form.elements.access.value === 'deploy';
      if (engineSwitch) {
        // Edit: another engine leaves the running agent in place, and crossing
        // between rootful and rootless also changes the agent's key.
        const current = engineSwitch.dataset.currentEngine, chosen = form.elements.engine.value;
        engineSwitch.hidden = chosen === current;
        $('[data-identity-switch]', engineSwitch).hidden = (chosen === 'podman-rootless') === (current === 'podman-rootless');
      }
    };
    urlInput.addEventListener('input', refreshWarnings);
    form.addEventListener('change', refreshWarnings);
    urlInput.addEventListener('invalid', openAddress);
    refreshWarnings();

    function clearCommand() {
      generation++; // answers and timers of the previous command are ignored
      command = '';
      preview.textContent = '';
      clearTimeout(expiryTimer);
      clearInterval(watchTimer);
    }
    // Brine is not told when the command has been run, so the page looks for its
    // effect: a host of this name that used a join command since this one was
    // created, so a reconnect of the old agent does not count. Both times are
    // Brine's. An edit also waits for this host to be connected and showing the
    // name and access asked for.
    const pageOf = async path => {
      const response = await fetch(path, { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } });
      if (!response.ok) throw new Error('unavailable');
      return new DOMParser().parseFromString(await response.text(), 'text/html');
    };
    const joinedOf = (doc, edit, created, name) => {
      const found = edit ? [$('[data-hosts-page]', doc)] : $$('[data-host]', doc);
      // An edit reads this host's own page, so it needs no name to find it.
      return found.find(node => Date.parse(node?.dataset.joined || '') >= created && (edit || node.dataset.name === name));
    };
    function watch(created, name, access) {
      const edit = dialog.dataset.mode === 'edit', mine = generation;
      watchTimer = setInterval(async () => {
        try {
          const doc = await pageOf(edit ? location.pathname : '/hosts');
          if (mine !== generation || !dialog.open) return;
          const found = joinedOf(doc, edit, created, name);
          // A host on the engine Brine itself uses joins but is refused.
          const refused = found?.dataset.refused;
          if (!found || !refused && edit && !(found.hasAttribute('data-connected') && found.dataset.access === access)) return;
          clearInterval(watchTimer);
          $('[data-result-status]', dialog).textContent = refused ? `${name} connected but was refused: ${(refused[0].toLowerCase() + refused.slice(1)).replace(/\.$/, '')}. The host's page says what to do.` : `${name} ${edit ? 'updated' : 'added'}`;
        } catch (_) { /* try again */ }
      }, 3000);
    }
    function reset() {
      clearCommand();
      steps.form.hidden = false; steps.result.hidden = true;
      errorLine.hidden = true; submit.disabled = false;
      status.textContent = waitingText;
      const copy = $('[data-host-copy] span', dialog); if (copy) copy.textContent = 'Copy command';
    }
    function open() {
      reset();
      if (!urlInput.value) urlInput.value = location.origin;
      refreshWarnings();
      if (!urlWarning.hidden) openAddress();
      dialog.showModal();
      ($('#host-name', dialog) || $('input[name="access"]:checked', dialog)).focus();
    }
    // The buttons are in parts that a refresh replaces.
    document.addEventListener('click', event => { if (event.target.closest('[data-host-open]')) open(); });
    for (const button of $$('[data-host-close]', dialog)) button.addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', reset);

    form.addEventListener('submit', async event => {
      event.preventDefault();
      errorLine.hidden = true; submit.disabled = true;
      const mine = generation;
      let response, body = {};
      try {
        response = await fetch(form.action, {
          method: 'POST', credentials: 'same-origin', cache: 'no-store',
          headers: window.brineHeaders({ 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }),
          body: new URLSearchParams(new FormData(form)),
        });
        body = await response.json();
        if (mine !== generation) return; // the dialog was closed meanwhile
      } catch (_) {
        if (mine !== generation) return;
        BrineUI.tell(errorLine, "Couldn't create the command. Try again.");
        errorLine.hidden = false; submit.disabled = false;
        return;
      }
      if (!response.ok || !body.command) {
        BrineUI.tell(errorLine, body.error || "Couldn't create the command. Try again.");
        errorLine.hidden = false; submit.disabled = false;
        return;
      }
      command = body.command;
      preview.textContent = command;
      $('[data-result-name]', dialog).textContent = body.name;
      const expires = new Date(body.expires_at).getTime();
      $('[data-result-expiry]', dialog).textContent = `until ${clock(expires)}`;
      steps.form.hidden = true; steps.result.hidden = false;
      expiryTimer = setTimeout(() => {
        clearCommand();
        preview.textContent = 'This command has expired. Create another one.';
        $('[data-result-status]', dialog).textContent = 'Expired.';
      }, Math.max(0, expires - Date.now()));
      watch(Date.parse(body.created_at), body.name, form.elements.access.value);
      $('[data-command]', dialog).focus();
    });

    $('[data-host-copy]', dialog).addEventListener('click', async event => {
      const label = $('span', event.currentTarget);
      try {
        await navigator.clipboard.writeText(command);
        label.textContent = 'Copied';
      } catch (_) {
        const range = document.createRange();
        range.selectNodeContents(preview);
        const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
        label.textContent = 'Selected: copy it with your keyboard';
      }
    });
  }

  // ------------------------------------------------------------ remove dialog

  // The button is drawn again with the region, so it is caught at the page.
  document.addEventListener('click', async event => {
    const button = event.target.closest?.('[data-host-upgrade-run]');
    if (!button) return;
    const error = $('[data-host-upgrade-error]');
    button.disabled = true; error.hidden = true;
    let problem = "Couldn't start the upgrade. Refresh and look before trying again.";
    try {
      const response = await fetch(button.dataset.hostUpgradeRun, {
        method: 'POST', credentials: 'same-origin', cache: 'no-store',
        headers: window.brineHeaders({ Accept: 'application/json' }),
      });
      const body = await response.json().catch(() => ({}));
      if (response.ok && body.ok) { await refreshRegion(); return; }
      problem = body.error || problem;
    } catch (_) { /* what happened is not known: the words say to look */ }
    BrineUI.tell(error, problem);
    error.hidden = false; button.disabled = false;
  });

  const revoke = $('[data-revoke-dialog]');
  if (revoke) {
    const form = $('[data-revoke-form]', revoke), confirm = $('#host-revoke-confirm', revoke), go = $('[data-revoke-submit]', revoke), error = $('[data-revoke-error]', revoke);
    const name = revoke.dataset.hostName;
    confirm.addEventListener('input', () => { go.disabled = confirm.value !== name; });
    document.addEventListener('click', event => {
      if (!event.target.closest('[data-host-revoke-open]')) return;
      confirm.value = ''; go.disabled = true; error.hidden = true; revoke.showModal(); confirm.focus();
    });
    $('[data-revoke-close]', revoke).addEventListener('click', () => revoke.close());
    form.addEventListener('submit', async event => {
      event.preventDefault();
      if (confirm.value !== name) return;
      go.disabled = true; error.hidden = true;
      try {
        const response = await fetch(form.action, {
          method: 'POST', credentials: 'same-origin', cache: 'no-store',
          headers: window.brineHeaders({ 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }),
          body: new URLSearchParams({ confirm: confirm.value }),
        });
        const body = await response.json().catch(() => ({}));
        if (response.ok && body.ok) { location.assign(body.redirect || '/'); return; }
        BrineUI.tell(error, body.error || "Couldn't remove the host. Check the list before trying again.");
      } catch (_) {
        BrineUI.tell(error, "Couldn't remove the host. Check the list before trying again.");
      }
      error.hidden = false; go.disabled = confirm.value !== name;
    });
  }

  // Test hooks for the browser specs; they read state and change nothing.
  window.brineHosts = { state: () => hosts, render };

  // A host with nothing live opens on what was recorded.
  if (detail && page.dataset.hostMetrics !== 'live') $('[data-range="1h"]:not(:disabled)')?.click();
  render();
  sync();
  if (busy) checkBusy();
})();

// Hosts pages: live host metrics, charts, and the dialogs that add and revoke a host.
//
// Samples are kept in this page's memory only. Nothing here writes a metric, a join
// command or a join address to storage, a URL or a log. Staleness is judged from when
// this page received a sample, never from the host's clock; the host's sampled_at only
// spaces points on the time axis.
(function () {
  'use strict';

  const WINDOW_MS = 15 * 60 * 1000;
  const MAX_POINTS = 900;
  const SVG_NS = 'http://www.w3.org/2000/svg';
  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));

  const page = $('[data-hosts-page]');
  if (!page) return;
  const detail = page.dataset.hostsPage === 'detail';

  // ------------------------------------------------------------ preferences

  // The Live updates preference is the browser's, shared with the inventory pages.
  const PREF_KEY = 'brine-live-updates';
  const INTERVALS = [5, 10, 30, 60];
  function prefs() {
    try {
      const value = JSON.parse(localStorage.getItem(PREF_KEY));
      return {
        enabled: typeof value?.enabled === 'boolean' ? value.enabled : true,
        interval: INTERVALS.includes(value?.interval) ? value.interval : 5,
      };
    } catch (_) { return { enabled: true, interval: 5 }; }
  }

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
    disk: { label: 'Engine data disk', unit: '%', max: 100, read: s => (s.disk_total > 0 && s.disk_available != null
      ? { v: (s.disk_total - s.disk_available) / s.disk_total * 100, raw: `${bytes(s.disk_total - s.disk_available)} of ${bytes(s.disk_total)} used` } : null) },
    load: { label: 'Load per core', unit: '', max: 1, read: s => (s.load == null ? null : { v: s.load }) },
  };

  const hosts = new Map(); // id -> state
  function host(id) {
    if (!hosts.has(id)) hosts.set(id, { id, points: [], lastRecv: 0, notice: '', engineMissing: false, dead: '', stop: false });
    return hosts.get(id);
  }

  function ingest(id, s) {
    const st = host(id);
    const recv = Date.now();
    if (s.engine_changed) {
      st.points = [];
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

  function stale(st, interval, now) {
    return st.lastRecv > 0 && now - st.lastRecv > Math.max(3 * interval * 1000, 15000);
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
      if (!reading || (prev && p.x - prev.x > gapMs)) { if (run.length) out.push(run); run = []; }
      if (reading) run.push({ x: p.x, v: reading.v });
      prev = reading ? p : null;
    }
    if (run.length) out.push(run);
    return out;
  }

  // waiting stands in for a sparkline with nothing to draw yet: the first
  // sample has no CPU share, which needs two.
  function waiting() {
    const span = document.createElement('span');
    span.className = 'hosts-spark-wait';
    const bar = document.createElement('span');
    bar.className = 'ui-skeleton';
    bar.setAttribute('aria-hidden', 'true');
    const text = document.createElement('span');
    text.className = 'sr-only';
    text.textContent = 'Waiting for the next sample';
    span.append(bar, text);
    return span;
  }

  function sparkline(st, key, interval, now, isStale) {
    const metric = METRICS[key], w = 96, h = 22;
    if (!isStale && !st.dead && !windowed(st, now).some(p => metric.read(p.s))) return waiting();
    const svg = el('svg', { class: 'ui-spark', width: w, height: h, viewBox: `0 0 ${w} ${h}` });
    const pts = windowed(st, now);
    const xs = x => (x - (now - WINDOW_MS)) / WINDOW_MS * w;
    const ys = v => h - 2 - Math.min(1, v / metric.max) * (h - 4);
    let last = null;
    for (const run of runs(pts, metric, Math.max(2.5 * interval * 1000, 15000))) {
      const d = run.map((p, i) => `${i ? 'L' : 'M'}${xs(p.x).toFixed(1)} ${ys(p.v).toFixed(1)}`).join('');
      el('path', { class: 'ui-chart-line', d }, svg);
      last = run[run.length - 1];
    }
    if (last) el('circle', { class: 'ui-chart-dot', cx: xs(last.x).toFixed(1), cy: ys(last.v).toFixed(1), r: 2 }, svg);
    const text = last ? (metric.unit === '%' ? percentText(last.v) : last.v.toFixed(2)) : 'no value reported';
    svg.setAttribute('role', 'img');
    svg.setAttribute('aria-label', `${metric.label} ${text}${isStale ? ', last reported' : ''}, last 15 minutes`);
    el('title', {}, svg).textContent = `${metric.label}: ${text}${isStale ? ' (last reported)' : ''}`;
    return svg;
  }

  function drawChart(box, st, key, interval, now, isStale) {
    const metric = METRICS[key];
    const W = Math.max(200, box.clientWidth), H = 132, L = 38, R = 8, T = 8, B = 20;
    const iw = W - L - R, ih = H - T - B;
    const pts = windowed(st, now);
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
    const runList = runs(pts, metric, Math.max(2.5 * interval * 1000, 15000));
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
      const value = reading ? (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2)) : 'Not reported';
      tip.replaceChildren();
      const strong = document.createElement('b');
      strong.textContent = value + (reading?.raw ? ` · ${reading.raw}` : '');
      const when = document.createElement('span');
      when.textContent = `${clockSeconds(p.t)}`;
      tip.append(strong, when);
      tip.hidden = false;
      tip.style.left = Math.min(W - 190, Math.max(0, x(p.x) + 10)) + 'px';
      box.setAttribute('aria-valuetext', `${value} at ${clockSeconds(p.t)}`);
    };
    const hide = () => { cross.setAttribute('display', 'none'); dot.setAttribute('display', 'none'); tip.hidden = true; };
    svg.addEventListener('mousemove', event => {
      const r = svg.getBoundingClientRect();
      const ms = t0 + (event.clientX - r.left - L) / iw * WINDOW_MS;
      let best = 0, bestD = Infinity;
      usable.forEach((p, i) => { const d = Math.abs(p.x - ms); if (d < bestD) { best = i; bestD = d; } });
      show(best);
    });
    svg.addEventListener('mouseleave', hide);
    box.onkeydown = event => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
      event.preventDefault(); event.stopPropagation();
      show((box._i ?? usable.length - 1) + (event.key === 'ArrowLeft' ? -1 : 1));
    };
    box.onblur = hide;
  }

  function valuesTable(wrap, st, key, now) {
    const metric = METRICS[key];
    const pts = windowed(st, now).slice(-12).reverse();
    if (!pts.length) { wrap.innerHTML = ''; const p = document.createElement('p'); p.className = 'hosts-chart-hint'; p.textContent = 'No samples yet.'; wrap.append(p); return; }
    const table = document.createElement('table');
    table.className = 'ui-mini-table';
    const body = document.createElement('tbody');
    for (const p of pts) {
      const reading = metric.read(p.s);
      const row = body.insertRow();
      row.insertCell().textContent = clockSeconds(p.t);
      row.insertCell().textContent = reading ? (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2)) + (reading.raw ? ` · ${reading.raw}` : '') : 'not reported';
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
    const W = Math.max(200, box.clientWidth), H = 132, L = 38, R = 8, T = 8, B = 20;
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
      strong.textContent = valueText(key, v, p) + (v != null && step > 60000 ? ' average' : '');
      const when = document.createElement('span');
      when.textContent = `${historyClock(p.t)}–${clock(p.t + step)}`;
      tip.replaceChildren(strong, when);
      tip.hidden = false;
      tip.style.left = Math.min(W - 190, Math.max(0, x(mid(p)) + 10)) + 'px';
      box.setAttribute('aria-valuetext', `${strong.textContent}, ${when.textContent}`);
    };
    const hide = () => { cross.setAttribute('display', 'none'); dot.setAttribute('display', 'none'); tip.hidden = true; };
    svg.addEventListener('mousemove', event => {
      const rect = svg.getBoundingClientRect();
      const ms = from + (event.clientX - rect.left - L) / iw * (to - from);
      show(Math.floor((ms - from) / step));
    });
    svg.addEventListener('mouseleave', hide);
    box.onkeydown = event => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
      event.preventDefault(); event.stopPropagation();
      show((box._i ?? points.length - 1) + (event.key === 'ArrowLeft' ? -1 : 1));
    };
    box.onblur = hide;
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

  function renderHistory() {
    for (const n of $$('[data-live-only]')) n.hidden = true;
    const notice = $('[data-chart-notice]');
    if (notice) notice.hidden = true;
    for (const card of $$('[data-chart-card]')) {
      const key = card.dataset.chartCard;
      const value = $('[data-value]', card), sub = $('[data-sub]', card), box = $('[data-chart]', card);
      if (!history) { value.textContent = '—'; sub.textContent = ' reading…'; box.replaceChildren(); continue; }
      const values = history.points.map(HISTORY[key]).filter(v => v != null);
      const average = values.length ? values.reduce((a, b) => a + b, 0) / values.length : null;
      value.textContent = average == null ? '—' : valueText(key, average);
      value.title = average == null ? 'not recorded' : '';
      sub.textContent = average == null ? ' nothing recorded' : ' average';
      drawHistory(box, key);
      const details = $('.hosts-values', card);
      if (details?.open) historyTable($('[data-values]', card), key);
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
        for (const n of $$('[data-live-only]')) n.hidden = false;
        for (const card of $$('[data-chart-card]')) { $('[data-chart]', card).replaceChildren(); $('[data-value]', card).textContent = '—'; $('[data-sub]', card).textContent = ''; $('[data-chart]', card).setAttribute('aria-label', `${METRICS[card.dataset.chartCard].label}, last 15 minutes. Use the left and right arrow keys to read values.`); }
        setLive('');
      }
      render();
      if (range !== 'live') loadHistory().then(sync);
    });
  }

  // ------------------------------------------------------------ render

  let liveInterval = 5;

  // The host's own page says when its engine disk is 90% full or more. A reading
  // that is no longer current says so and never looks current.
  function diskAlert(now) {
    const alert = $('[data-disk-alert]');
    const st = hosts.get(page.dataset.host);
    if (!alert) return;
    const reading = st?.anchor && !st.engineMissing ? METRICS.disk.read(st.anchor.s) : null;
    alert.hidden = !reading || reading.v < 90;
    if (alert.hidden) return;
    const old = Boolean(st.dead) || stale(st, liveInterval, now);
    const level = old ? 'unknown' : 'wrong';
    alert.className = 'ui-alert ui-alert-' + level;
    $('.ui-mark', alert).className = 'ui-mark ui-mark-' + level;
    $('.ui-mark', alert).setAttribute('aria-label', old ? 'Not known' : 'Wrong');
    $('.ui-mark', alert).dataset.tip = old ? 'Not known' : 'Wrong';
    const text = `engine disk ${percentText(reading.v)} full${old ? `, last reported ${clock(st.lastRecv)}` : ''}`;
    const words = $('[data-disk-text]', alert);
    if (words.textContent !== text) words.textContent = text;
  }

  function render() {
    const now = Date.now();
    if (detail) diskAlert(now);
    if (detail && range !== 'live') renderHistory();
    else if (detail) renderDetail(now);
    else renderList(now);
  }

  function liveNote(st, isStale) {
    const bits = [];
    if (st.dead) bits.push(st.dead);
    else if (isStale) bits.push(`No sample since ${clock(st.lastRecv)}.`);
    if (st.engineMissing && st.lastRecv && !st.dead) bits.push('Engine unavailable in the latest sample.');
    return bits.join(' ');
  }

  function renderList(now) {
    for (const row of $$('tr[data-host]')) {
      const st = hosts.get(row.dataset.host);
      const note = $('[data-live-note]', row);
      if (row.dataset.hostMetrics !== 'live' || !st || !st.anchor) { if (note) note.hidden = true; continue; }
      const isStale = stale(st, liveInterval, now);
      for (const cell of $$('[data-spark]', row)) cell.replaceChildren(sparkline(st, cell.dataset.spark, liveInterval, now, isStale));
      const disk = $('[data-live="disk"]', row);
      if (disk) {
        const reading = METRICS.disk.read(st.anchor.s);
        disk.replaceChildren();
        const span = document.createElement('span');
        span.textContent = reading && !st.engineMissing ? percentText(reading.v) : '—';
        if (!reading || st.engineMissing) span.title = 'not reported';
        if (reading && reading.v > 85 && !st.engineMissing) span.className = 'hosts-readonly';
        if (isStale) span.title = 'last reported';
        disk.append(span);
      }
      if (note) { const text = liveNote(st, isStale); note.textContent = text; note.hidden = !text; }
    }
  }

  function renderDetail(now) {
    const st = hosts.get(page.dataset.host);
    const notice = $('[data-chart-notice]');
    if (!st || !st.anchor) { if (st?.dead) setLive(st.dead); return; }
    const isStale = stale(st, liveInterval, now);
    if (notice) { notice.textContent = st.notice; notice.hidden = !st.notice; }
    for (const card of $$('[data-chart-card]')) {
      const key = card.dataset.chartCard, metric = METRICS[key];
      const reading = metric.read(st.anchor.s);
      const value = $('[data-value]', card), sub = $('[data-sub]', card);
      const missing = !reading || (key === 'disk' && st.engineMissing);
      value.textContent = missing ? '—' : (metric.unit === '%' ? percentText(reading.v) : reading.v.toFixed(2));
      value.title = missing ? 'not reported' : '';
      sub.textContent = isStale ? ' last reported' : '';
      drawChart($('[data-chart]', card), st, key, liveInterval, now, isStale);
      const details = $('.hosts-values', card);
      if (details?.open) valuesTable($('[data-values]', card), st, key, now);
    }
    for (const note of $$('[data-live-note]')) { const text = liveNote(st, isStale); note.textContent = text; note.hidden = !text; }
  }

  // ------------------------------------------------------------ live stream

  let source = null, oneOff = false, retry = 0, redrawTimer = 0, refreshTimer = 0, paused = false;
  const liveHosts = () => $$('[data-host-metrics="live"]').map(n => n.dataset.host).filter(Boolean);
  const eligible = () => document.visibilityState === 'visible' && !document.querySelector('dialog[open]');
  const liveMessage = $('[data-hosts-live]');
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
        case 'off': case 'unknown': case 'gone': st.dead = ''; st.stop = true; break;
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
    if (!refreshTimer) refreshTimer = setTimeout(async () => { refreshTimer = 0; await refreshRegion(); sync(); }, p.interval * 1000);
  }

  // ------------------------------------------------------------ region refresh

  // Re-reads the page and swaps only the part that shows state, so charts and
  // dialogs on the page are untouched.
  async function refreshRegion() {
    const selector = detail ? '#host-head' : '#hosts-region';
    const current = $(selector);
    if (!current) return false;
    try {
      const response = await fetch(page.dataset.regionSrc || location.href, { credentials: 'same-origin', headers: { Accept: 'text/html' }, cache: 'no-store' });
      if (!response.ok || new URL(response.url).pathname === '/login') throw new Error(String(response.status));
      const doc = new DOMParser().parseFromString(await response.text(), 'text/html');
      // A source of its own answers the region's content, not a page.
      const next = page.dataset.regionSrc ? Object.assign(document.createElement('div'), { id: 'hosts-region', innerHTML: doc.body.innerHTML }) : $(selector, doc);
      if (!next) throw new Error('missing');
      const before = liveHosts().join(',');
      current.replaceWith(document.importNode(next, true));
      document.dispatchEvent(new CustomEvent('htmx:afterSwap', { detail: { target: $(selector) } }));
      if (detail) { const meta = $('[data-hosts-page]'); const fresh = $('[data-hosts-page]', doc); if (meta && fresh) meta.dataset.hostMetrics = fresh.dataset.hostMetrics; }
      render();
      if (liveHosts().join(',') !== before && source) openStream();
      return true;
    } catch (_) {
      setLive('Could not refresh. What is shown may be out of date.');
      return false;
    }
  }

  $('[data-hosts-refresh]')?.addEventListener('click', async () => {
    setLive('Refreshing…');
    await refreshRegion();
    if (!prefs().enabled || !source) openStream({ once: true });
    lastNote = null; sync();
  });
  // The detail page has no Refresh button of its own: the same hook lives in its header.

  for (const event of ['visibilitychange', 'focusin', 'focusout']) document.addEventListener(event, () => queueMicrotask(sync));
  window.addEventListener('storage', event => { if (event.key === PREF_KEY || event.key === null) sync(); });
  window.addEventListener('pagehide', () => { paused = true; closeStream(); });
  window.addEventListener('pageshow', () => { paused = false; sync(); });
  new MutationObserver(sync).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
  document.addEventListener('toggle', event => {
    const card = event.target.closest?.('[data-chart-card]');
    if (card && event.target.open && range !== 'live' && history) { historyTable($('[data-values]', card), card.dataset.chartCard); return; }
    if (card && event.target.open) { const st = hosts.get(page.dataset.host); if (st) valuesTable($('[data-values]', card), st, card.dataset.chartCard, Date.now()); }
  }, true);
  redrawTimer = setInterval(render, 5000);

  // ------------------------------------------------------------ add and edit dialog

  const dialog = $('[data-host-dialog]');
  let command = '', expiryTimer = 0, watchTimer = 0, generation = 0;
  if (dialog) {
    const form = $('[data-host-form]', dialog), steps = { form: $('[data-step="form"]', dialog), result: $('[data-step="result"]', dialog) };
    const errorLine = $('[data-host-error]', dialog), submit = $('[data-host-submit]', dialog);
    const urlInput = $('#host-brine-url', dialog), urlWarning = $('[data-url-warning]', dialog), deployWarning = $('[data-deploy-warning]', dialog), rootlessNote = $('[data-rootless-note]', dialog), engineSwitch = $('[data-engine-switch]', dialog);
    const preview = $('[data-command]', dialog);
    const status = $('[data-result-status]', dialog), waitingText = status.textContent;

    const unreachable = value => {
      try {
        const host = new URL(value).hostname.replace(/^\[|\]$/g, '').toLowerCase();
        return host === 'localhost' || host.endsWith('.localhost') || /^127\./.test(host) || host === '::1' || host === '0.0.0.0';
      } catch (_) { return false; }
    };
    const refreshWarnings = () => {
      urlWarning.hidden = !unreachable(urlInput.value);
      deployWarning.hidden = form.elements.access.value !== 'deploy';
      rootlessNote.hidden = form.elements.engine.value !== 'podman-rootless';
      // A console needs deploy access. Otherwise it is off, and a disabled box
      // is not sent.
      const consoleBox = form.elements.console;
      if (consoleBox) {
        const offered = form.elements.access.value === 'deploy';
        consoleBox.disabled = !offered;
        if (!offered) consoleBox.checked = false;
      }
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
    const accessOf = bar => /Deploy enabled/.test(bar) ? 'deploy' : /Read-only/.test(bar) ? 'read-only' : '';
    const pageOf = async path => {
      const response = await fetch(path, { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } });
      if (!response.ok) throw new Error('unavailable');
      return new DOMParser().parseFromString(await response.text(), 'text/html');
    };
    const applied = (doc, edit, created, name, access) => {
      const joined = node => Date.parse(node?.dataset.joined || '') >= created;
      if (!edit) return $$('tr[data-host]', doc).some(row => joined(row) && $('.hosts-name', row)?.textContent.trim() === name);
      const bar = $('.ui-statusline', doc)?.textContent || '';
      return joined($('[data-hosts-page]', doc)) && !!bar && !/Disconnected|\(last known\)/.test(bar)
        && $('h1', doc)?.textContent.trim() === name && accessOf(bar) === access;
    };
    // A host on the engine Brine itself uses joins but is refused: say so, with
    // the reason the page gives, rather than calling it paired.
    const refusalOf = (doc, edit, created, name) => {
      const joined = node => Date.parse(node?.dataset.joined || '') >= created;
      const scope = edit ? doc : $$('tr[data-host]', doc).find(row => joined(row) && $('.hosts-name', row)?.textContent.trim() === name);
      if (!scope || $('.ui-state', scope)?.textContent.trim() !== 'Refused') return '';
      return $(edit ? '.hosts-note-line' : '.hosts-note', scope)?.textContent.trim() || 'Brine refused it';
    };
    function watch(created, name, access) {
      const edit = dialog.dataset.mode === 'edit', mine = generation;
      watchTimer = setInterval(async () => {
        try {
          const doc = await pageOf(edit ? location.pathname : '/hosts');
          if (mine !== generation || !dialog.open) return;
          const refused = refusalOf(doc, edit, created, name);
          if (!refused && !applied(doc, edit, created, name, access)) return;
          clearInterval(watchTimer);
          $('[data-result-status]', dialog).textContent = refused ? `${name} connected but was refused: ${(refused[0].toLowerCase() + refused.slice(1)).replace(/\.$/, '')}. The host's page says what to do.` : `${edit ? 'Updated' : 'Paired'} ${name}.`;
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
      dialog.showModal();
      $('#host-name', dialog).focus();
    }
    for (const button of $$('[data-host-open]')) button.addEventListener('click', open);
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
      $('[data-result-name]', dialog).textContent = body.name || form.elements.name.value;
      const expires = new Date(body.expires_at).getTime();
      $('[data-result-expiry]', dialog).textContent = `at ${clock(expires)}`;
      steps.form.hidden = true; steps.result.hidden = false;
      expiryTimer = setTimeout(() => {
        clearCommand();
        preview.textContent = 'This command has expired. Create another one.';
        $('[data-result-status]', dialog).textContent = 'Expired.';
      }, Math.max(0, expires - Date.now()));
      watch(Date.parse(body.created_at), form.elements.name.value.trim(), form.elements.access.value);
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

  // ------------------------------------------------------------ revoke dialog

  const revoke = $('[data-revoke-dialog]');
  if (revoke) {
    const form = $('[data-revoke-form]', revoke), confirm = $('#host-revoke-confirm', revoke), go = $('[data-revoke-submit]', revoke), error = $('[data-revoke-error]', revoke);
    const name = revoke.dataset.hostName;
    confirm.addEventListener('input', () => { go.disabled = confirm.value !== name; });
    $('[data-host-revoke-open]')?.addEventListener('click', () => { confirm.value = ''; go.disabled = true; error.hidden = true; revoke.showModal(); confirm.focus(); });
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
        BrineUI.tell(error, body.error || "Couldn't revoke the host. Check the list before trying again.");
      } catch (_) {
        BrineUI.tell(error, "Couldn't revoke the host. Check the list before trying again.");
      }
      error.hidden = false; go.disabled = confirm.value !== name;
    });
  }

  // Test hooks for the browser specs; they read state and change nothing.
  window.brineHosts = { state: () => hosts, render };

  sync();
  void liveMessage;
})();

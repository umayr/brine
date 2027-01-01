// The one log viewer (ui/log-viewer): the log stream of one container or of a stack's containers together, followed
// or read once. It keeps at most the newest lines. A followed stream that is lost is opened again while the page is
// seen, from the newest line of each container. What a container printed is only ever set as text.
(() => {
  const viewer = document.getElementById('container-logs');
  if (!viewer) return;
  const maxLines = 5000;
  const maxBytes = 2 * 1024 * 1024;
  const byId = id => document.getElementById(id);
  const box = byId('log-container');
  const followToggle = byId('follow-toggle');
  const tailSelect = byId('tail-select');
  const timesSelect = byId('times-select');
  const wrapToggle = byId('wrap-toggle');
  const status = byId('log-status');
  const filter = byId('log-filter');
  const retention = byId('log-retention');
  const chips = byId('log-services');
  const saveForm = byId('log-save');
  const encoder = new TextEncoder();
  const prefs = window.brineLogPrefs;
  const hidden = new Set(); // services the reader turned off
  const hues = new Map();
  let url = viewer.dataset.logUrl || '';
  let bytes = 0;
  let source = null;
  let sources = [];
  let asked = []; // the services the open stream was asked not to read
  let pinned = true; // at the newest line, so it goes on being shown
  const marks = new Map(); // by container: the newest line's time and how many lines have it
  let lost = false; // the stream was cut and is not open again yet
  let tries = 0;
  let retry = 0;

  function setStatus(text, kind) {
    status.firstElementChild.className = 'ui-mark ui-mark-' + kind;
    status.lastElementChild.className = kind === 'ok' ? 'sr-only' : 'ui-word ui-word-' + kind;
    status.lastElementChild.textContent = text;
  }
  // A blank box says nothing: once a stream has answered without a line, say so.
  function noLines(text) {
    const empty = byId('log-empty');
    empty.textContent = text;
    empty.hidden = !text || box.childElementCount > 0;
  }
  function clear() {
    box.replaceChildren();
    bytes = 0;
    pinned = true;
    retention.hidden = true;
    noLines('');
  }
  const single = () => new URL(url, location.href).searchParams.has('container') || !chips;

  const pad = (n, width = 2) => String(n).padStart(width, '0');
  function timeText(at) {
    const mode = timesSelect.value;
    if (!at || mode === 'none') return '';
    const d = new Date(at);
    const part = name => d[(mode === 'utc' ? 'getUTC' : 'get') + name]();
    return `${pad(part('Hours'))}:${pad(part('Minutes'))}:${pad(part('Seconds'))}.${pad(part('Milliseconds'), 3)}${mode === 'utc' ? 'Z' : ''} `;
  }
  function span(className, text) {
    const el = document.createElement('span');
    el.className = className;
    el.textContent = text;
    return el;
  }
  function hue(service) {
    if (!hues.has(service)) hues.set(service, 1 + (hues.size % 4));
    return String(hues.get(service));
  }
  function row(from, at, text, note) {
    const line = document.createElement('div');
    line.className = note ? 'log-line log-note' : 'log-line';
    if (at) {
      line.dataset.at = at;
      line.dataset.day = dayText(at);
      const time = span('log-time', timeText(at));
      time.title = at;
      line.append(time);
    }
    if (from && !single()) {
      line.dataset.service = from.service;
      line.dataset.label = from.label;
      const name = span('log-name', from.label);
      name.dataset.hue = hue(from.service);
      line.append(name, ' ');
    }
    line.append(span('log-text', text));
    return line;
  }
  const off = line => hidden.has(line.dataset.service);
  // Days are the browser's own, or UTC's where the times beside them are.
  const written = { weekday: 'short', day: 'numeric', month: 'short', year: 'numeric' };
  const localDays = new Intl.DateTimeFormat(undefined, written);
  const utcDays = new Intl.DateTimeFormat(undefined, { ...written, timeZone: 'UTC' });
  const dayText = at => (timesSelect.value === 'utc' ? utcDays : localDays).format(new Date(at));
  // The first line shown of each day says its date, and so does the first line of all unless it is from today. CSS
  // draws it from the attribute, so it is no part of what is copied, saved or searched.
  function days() {
    let last = dayText(Date.now());
    for (const line of box.children) {
      if (line.hidden || !line.dataset.day) continue;
      line.toggleAttribute('data-new-day', line.dataset.day !== last);
      last = line.dataset.day;
    }
  }
  const refilter = () => { BrineUI.filterLogLines(box, filter.value, off); days(); };

  function append(rows) {
    if (!rows.length) return;
    const added = document.createDocumentFragment();
    for (const line of rows) {
      const size = encoder.encode(line.textContent).length;
      line.dataset.logBytes = String(size);
      bytes += size;
      added.append(line);
    }
    BrineUI.filterLogLines(added, filter.value, off);
    box.append(added);
    byId('log-empty').hidden = true;
    while (box.childElementCount > maxLines || (box.childElementCount > 1 && bytes > maxBytes)) {
      const oldest = box.firstElementChild;
      bytes -= Number(oldest.dataset.logBytes);
      oldest.remove();
      retention.hidden = false;
    }
    days();
    if (followToggle.checked && pinned) box.scrollTop = box.scrollHeight;
  }
  function received(data) {
    const rows = [];
    for (const [from, at, , note] of data.lines) if (at && !note) mark(sources[from]?.name || '', at);
    if (data.skipped) rows.push(row(null, '', `${data.skipped.toLocaleString('en-US')} lines skipped`, true));
    for (const [from, at, text, note] of data.lines) rows.push(row(sources[from], at, text, note));
    append(rows);
  }

  // Go leaves out the zeros at the end of a time.
  const nanos = at => at.slice(0, 19) + at.slice(20, -1).padEnd(9, '0');
  function mark(name, at) {
    const newest = marks.get(name);
    if (!newest || nanos(at) > nanos(newest.at)) marks.set(name, { at, lines: 1 });
    else if (at === newest.at) newest.lines++;
  }

  function services() {
    return [...new Set(sources.filter(item => !item.gone).map(item => item.service))].sort();
  }
  function described(data) {
    sources = data.sources;
    const left = sources.filter(item => item.unfollowed && !item.gone).map(item => item.label);
    const note = byId('log-unfollowed');
    note.hidden = !left.length;
    note.textContent = left.length ? `Not read: ${left.join(', ')}. At most 30 containers are followed at once on a host; hide services to read these instead.` : '';
    if (!chips) return;
    const names = [...new Set([...services(), ...hidden])].sort();
    chips.hidden = single() || names.length < 2;
    // Buttons stay where they are, so that focus does too.
    for (const button of [...chips.children]) if (!names.includes(button.dataset.service)) button.remove();
    names.forEach((name, index) => {
      let button = [...chips.children].find(item => item.dataset.service === name);
      if (!button) {
        button = document.createElement('button');
        button.type = 'button';
        button.className = 'cd-log-service';
        button.dataset.service = name;
        button.dataset.hue = hue(name);
        button.textContent = name;
        chips.insertBefore(button, chips.children[index] || null);
      }
      button.setAttribute('aria-pressed', String(!hidden.has(name)));
    });
    choosable(names);
  }

  function close() {
    clearTimeout(retry);
    lost = false;
    const open = source;
    source = null;
    open?.close();
  }
  function address(follow, again) {
    const next = new URL(url, location.href);
    next.searchParams.set('tail', tailSelect.value || '100');
    next.searchParams.set('follow', follow ? '1' : '0');
    asked = single() ? [] : [...hidden];
    for (const name of asked) next.searchParams.append('hide', name);
    if (again) for (const [name, at] of marks) next.searchParams.append('after', `${at.at}~${at.lines}~${name}`);
    // An event stream takes no header: see layout.html.
    const shown = document.querySelector('meta[name="brine-stack"]')?.content;
    if (shown) next.searchParams.set('_stack', shown);
    return next.pathname + next.search;
  }
  // again goes on after a stream that was lost.
  function connect(again = false) {
    close();
    noLines('');
    if (!url) return;
    const follow = followToggle.checked;
    if (again) lost = true;
    else setStatus(follow ? 'connecting' : 'reading', 'reading');
    const stream = new EventSource(address(follow, again));
    const began = Date.now();
    source = stream;
    const finish = (text, kind) => {
      if (source !== stream) return;
      close();
      setStatus(text, kind);
    };
    stream.onopen = () => {
      if (source !== stream || !follow) return;
      lost = false;
      setStatus('live', 'ok');
      noLines('No lines yet');
    };
    stream.addEventListener('sources', event => {
      if (source !== stream) return;
      const data = JSON.parse(event.data);
      // With no time seen there is no telling which lines are here already.
      if (again && !marks.size) clear();
      again = false;
      described(data);
    });
    stream.onmessage = event => { if (source === stream) received(JSON.parse(event.data)); };
    stream.addEventListener('done', () => {
      if (source === stream) noLines('No lines');
      // Nothing is followed any more, so the switch says so; pressing it is the way back.
      followToggle.checked = false;
      finish(follow ? 'ended' : '', 'off');
    });
    // Native EventSource retries from the beginning of the tail, which would
    // show lines twice.
    const cut = (text, kind) => {
      if (source !== stream) return;
      noLines('');
      if (!follow) return finish(text, kind);
      close();
      lost = true;
      setStatus('reconnecting', 'unknown');
      if (Date.now() - began > 30000) tries = 0; // it held for a while
      const wait = Math.min(1000 * 2 ** tries++, 30000);
      if (document.visibilityState === 'visible') retry = setTimeout(connect, wait, true);
    };
    stream.addEventListener('stream-error', () => cut('not readable', 'wrong'));
    stream.onerror = () => cut('not connected', 'unknown');
  }
  function restart() {
    marks.clear();
    tries = 0;
    clear();
    connect();
  }
  // A hidden page asks nothing: it goes on once it is seen.
  document.addEventListener('visibilitychange', () => {
    if (!lost || source) return;
    clearTimeout(retry);
    if (document.visibilityState === 'visible') connect(true);
  });

  function show() {
    const current = prefs.read();
    tailSelect.value = current.tail;
    timesSelect.value = current.times;
    wrapToggle.checked = current.wrap;
    box.classList.toggle('cd-log-nowrap', !current.wrap);
  }

  followToggle.addEventListener('change', () => {
    if (followToggle.checked) restart();
    else {
      close();
      setStatus('paused', 'off');
    }
  });
  viewer.querySelector('[data-log-reload]').addEventListener('click', restart);
  viewer.querySelector('[data-log-clear]').addEventListener('click', clear);
  tailSelect.addEventListener('change', () => { prefs.write({ tail: tailSelect.value }); restart(); });
  timesSelect.addEventListener('change', () => {
    prefs.write({ times: timesSelect.value });
    for (const time of box.querySelectorAll('.log-time')) time.textContent = timeText(time.title);
    for (const line of box.querySelectorAll('[data-at]')) line.dataset.day = dayText(line.dataset.at);
    zone();
    refilter();
  });
  wrapToggle.addEventListener('change', () => {
    prefs.write({ wrap: wrapToggle.checked });
    box.classList.toggle('cd-log-nowrap', !wrapToggle.checked);
  });
  filter.addEventListener('input', refilter);
  box.addEventListener('scroll', () => { pinned = box.scrollHeight - box.scrollTop - box.clientHeight < 8; }, { passive: true });
  chips?.addEventListener('click', event => {
    const button = event.target.closest('button');
    if (!button) return;
    const name = button.dataset.service;
    if (!hidden.delete(name)) hidden.add(name);
    button.setAttribute('aria-pressed', String(!hidden.has(name)));
    // Where not every container is read, the choice decides which are.
    if (sources.some(item => item.unfollowed) || asked.includes(name)) restart();
    else refilter();
  });

  // Saving.
  function zone() {
    const note = saveForm?.querySelector('.cd-log-zone');
    if (note) note.textContent = timesSelect.value === 'utc' ? 'UTC' : 'your time';
  }
  function choosable(names) {
    const set = saveForm?.querySelector('[data-log-chosen]');
    if (!set) return;
    const had = new Map([...set.querySelectorAll('input')].map(input => [input.value, input.checked]));
    if (had.size === names.length && names.every(name => had.has(name))) return;
    set.querySelectorAll('label').forEach(label => label.remove());
    for (const name of names) {
      const label = document.createElement('label');
      const input = document.createElement('input');
      input.type = 'checkbox';
      input.name = 'service';
      input.value = name;
      input.checked = had.get(name) ?? !hidden.has(name);
      label.append(input, ' ', name);
      set.append(label);
    }
  }
  function download(blob, name) {
    const link = document.createElement('a');
    link.href = URL.createObjectURL(blob);
    link.download = name;
    link.click();
    setTimeout(() => URL.revokeObjectURL(link.href), 1000);
  }
  async function save(event) {
    event.preventDefault();
    const note = byId('log-save-status');
    const button = saveForm.querySelector('[type="submit"]');
    const fields = saveForm.elements;
    const chosen = fields.span.value;
    const stack = saveForm.dataset.stack;
    const body = new URLSearchParams({ what: chosen === 'shown' ? 'shown' : 'span', span: chosen });
    // The lines on screen are taken now, not when the server has answered.
    const lines = [...box.children].filter(line => !line.hidden && !line.classList.contains('log-note'));
    const shown = lines.map(line => `${line.dataset.at || '-'} ${line.dataset.label || single() && picked() || ''} | ${line.querySelector('.log-text').textContent}\n`);
    if (chosen === 'range') {
      for (const end of ['from', 'to']) {
        const value = fields[end].value;
        const date = new Date(timesSelect.value === 'utc' ? value + 'Z' : value);
        if (!value || Number.isNaN(date.getTime())) { note.textContent = 'Give the start and the end of the span.'; return; }
        body.set(end, date.toISOString());
      }
    }
    if (chosen !== 'shown') {
      const boxes = [...saveForm.querySelectorAll('input[name="service"]')].filter(() => !single());
      if (single()) body.append('service', service());
      else {
        if (boxes.length && !boxes.some(input => input.checked)) { note.textContent = 'Choose a service.'; return; }
        for (const input of boxes) if (input.checked) body.append('service', input.value);
      }
    }
    button.disabled = true;
    note.textContent = 'Saving…';
    try {
      const response = await fetch(`/web/stacks/${stack}/logs/save`, {
        method: 'POST', body, headers: { 'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]')?.content || '' },
      });
      if (!response.ok || response.redirected) {
        const why = response.headers.get('Content-Type')?.startsWith('text/plain') ? (await response.text()).trim().slice(0, 300) : '';
        note.textContent = 'Not saved. ' + (why || 'Check your session and try again.');
        return;
      }
      if (chosen === 'shown') {
        shown.push(`# The ${shown.length} lines shown on the page.\n`);
        download(new Blob(shown, { type: 'text/plain' }), `${stack}-logs-shown.log`);
        note.textContent = `Saved ${lines.length} lines.`;
        return;
      }
      // Only a file that arrived to its last line is saved.
      const file = await response.blob();
      const last = (await file.slice(-600).text()).trimEnd().split('\n').pop();
      if (!last.startsWith('# ')) throw new Error('cut off');
      const name = /filename="([^"]+)"/.exec(response.headers.get('Content-Disposition') || '')?.[1] || `${stack.split('/').pop()}-logs.log`;
      download(file, name);
      note.textContent = last.startsWith('# NOT WHOLE') ? last.slice(2) : 'Saved. ' + last.slice(2);
    } catch (_) {
      note.textContent = 'Not saved: the file did not arrive whole.';
    } finally {
      button.disabled = false;
    }
  }
  // The one container shown, and its service.
  const picked = () => new URL(url, location.href).searchParams.get('container') || '';
  const service = () => sources.find(item => item.name === picked())?.service || picked();
  saveForm?.addEventListener('submit', save);
  saveForm?.elements.span.addEventListener('change', event => {
    saveForm.querySelector('[data-log-range]').hidden = event.target.value !== 'range';
    saveForm.querySelector('[data-log-chosen]').hidden = event.target.value === 'shown' || single();
  });

  window.addEventListener('pagehide', () => {
    close();
    marks.clear();
    clear();
    setStatus('closed', 'off');
  });

  window.brineLogs = {
    // Show the stream at next; '' stops and empties. The stream shown already
    // is left as it is, also once it has ended.
    show(next) {
      if (next === url) return;
      url = next;
      marks.clear();
      tries = 0;
      clear();
      sources = [];
      if (chips) chips.hidden = true;
      if (saveForm) saveForm.querySelector('[data-log-chosen]').hidden = saveForm.elements.span.value === 'shown' || single();
      connect();
      if (!url) setStatus('closed', 'off');
    },
    stop() {
      if (!source && !lost) return;
      close();
      setStatus('paused', 'off');
    },
  };
  show();
  zone();
  if (!viewer.hasAttribute('data-log-manual')) connect();
})();

// The line that says how a request to a host goes (ui/host-record), on the Overview and in History. It reads the
// host's own record of the request; nothing here infers how one ended.
const hostRecords = (() => {
  const slot = document.getElementById('stack-deploy');
  const recordOf = event => event.target.closest?.('[data-host-record]');
  const partOf = (record, name) => record.querySelector(`[data-host-${name}]`);

  // What the page does with a record it has just drawn. The rest of the page is read again when it began or ended, and
  // the containers at each step.
  const told = new Map(); // element ID to what its line said
  const sent = new Map(); // request to what sends it again, over a "not now"
  function drawn(record) {
    window.brineFormatTimes?.(record);
    showLines(record);
    tick();
    const { level, words, hostRecord: id, notNow } = record.dataset;
    // Asked once, of the page that sent it.
    const again = notNow && sent.get(id);
    if (again) {
      sent.delete(id);
      BrineUI.notNow(JSON.parse(notNow), again);
    }
    const before = told.get(record.id);
    told.set(record.id, { level, words });
    if (before?.level === level && before.words === words) return;
    if (slot.contains(record)) document.getElementById('stack-deploy-says').textContent = words;
    for (const copy of document.querySelectorAll(`[data-host-record="${CSS.escape(id)}"]`)) {
      if (copy !== record && copy.dataset.words !== words) htmx.trigger(copy, 'brine:ask');
    }
    if (before?.level !== level) document.body.dispatchEvent(new CustomEvent('brine:stack-changed'));
    htmx.trigger(document.getElementById('stack-containers'), 'stack-inventory');
  }
  document.addEventListener('htmx:afterSwap', event => {
    const record = event.target.matches?.('[data-host-record]') && event.target;
    if (record) drawn(record);
  });

  // Only a record on screen reads itself again, and none does while a dialog asks something.
  document.addEventListener('htmx:beforeRequest', event => {
    const { elt, requestConfig } = event.detail;
    if (!elt.matches('[data-host-record]') || requestConfig.triggeringEvent) return;
    if (document.hidden || document.querySelector('dialog[open]') || !elt.checkVisibility()) event.preventDefault();
  });

  // Brine did not answer: the line says so and goes on asking. A session that ended needs a person.
  function lost(record, status = 0, message = '') {
    const line = record.querySelector('.ui-alert');
    if (!line) return;
    const ended = status === 401 || status === 403;
    line.className = 'ui-alert ui-alert-unknown';
    line.querySelector('.ui-mark').className = 'ui-mark ui-mark-unknown';
    line.querySelector('.stack-record-clock')?.remove();
    record.dataset.level = 'unknown';
    record.dataset.words = partOf(record, 'outcome').textContent = ended ? 'Signed out' : status >= 400 && status < 500 ? 'Outcome unknown' : 'Connection lost, checking';
    const why = partOf(record, 'why') || document.createElement('p');
    why.dataset.hostWhy = '';
    why.textContent = ended ? 'The deploy goes on without you. Sign in to see how it ended.'
      : status >= 400 && status < 500 ? message.trim() || `Brine answered ${status}.`
        : 'Brine did not answer. A deploy that was sent goes on without it, and is never sent again.';
    record.querySelector('.stack-record-more').prepend(why);
    if (ended) {
      const link = Object.assign(document.createElement('a'), { className: 'ui-button ui-button-outline ui-button-sm', href: '/login?next=' + encodeURIComponent(location.pathname), textContent: 'Sign in' });
      line.querySelector('.ui-alert-actions').replaceChildren(link);
    } else {
      line.querySelector('.ui-alert-actions').replaceChildren();
    }
    told.set(record.id, record.dataset);
    if (slot.contains(record)) document.getElementById('stack-deploy-says').textContent = record.dataset.words;
  }
  for (const type of ['htmx:sendError', 'htmx:timeout', 'htmx:responseError']) {
    document.addEventListener(type, event => {
      const { elt, xhr } = event.detail;
      const record = recordOf({ target: elt });
      if (!record) return;
      if (elt.matches('[data-host-outputs]')) elt.textContent = 'The last output could not be read.';
      else lost(record, xhr?.status, xhr?.responseText);
    });
  }

  // The clock runs here between two reads.
  let ticking;
  function tick() {
    const clocks = document.querySelectorAll('[data-clock]');
    if (!clocks.length) ticking = clearInterval(ticking);
    else ticking ??= setInterval(tick, 1000);
    for (const clock of clocks) {
      clock.began ??= Date.now() - clock.dataset.clock * 1000;
      const s = Math.floor((Date.now() - clock.began) / 1000);
      const two = n => String(n).padStart(2, '0');
      clock.textContent = s < 3600 ? `${Math.floor(s / 60)}:${two(s % 60)}` : `${Math.floor(s / 3600)}:${two(Math.floor(s / 60) % 60)}:${two(s % 60)}`;
    }
  }

  // The lines the host writes while it works are kept here, as a record is drawn again at each read. A page that was
  // opened later reads them when Output is.
  const lines = new Map(); // request to its lines
  function showLines(record) {
    const text = lines.get(record.dataset.hostRecord);
    if (text) partOf(record, 'lines').hidden = false;
    const log = partOf(record, 'log');
    if (text === undefined || (log.shown ?? '') === text) return;
    // Only what is new is written; the whole text where it does not go on from what is there.
    if (log.shown && text.startsWith(log.shown)) log.append(text.slice(log.shown.length));
    else log.textContent = text;
    log.shown = text;
    log.scrollTop = log.scrollHeight;
  }
  async function keepLines(id, response) {
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    lines.set(id, '');
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      lines.set(id, lines.get(id) + decoder.decode(value, { stream: true }));
      document.querySelectorAll(`[data-host-record="${CSS.escape(id)}"]`).forEach(showLines);
    }
  }
  document.addEventListener('click', event => {
    const record = event.target.closest('[data-host-lines] > .ui-opens') && recordOf(event);
    const id = record?.dataset.hostRecord;
    if (!id || lines.has(id)) return;
    lines.set(id, '');
    const stack = document.querySelector('[data-stack-ref]').dataset.stackRef;
    fetch(`/web/stacks/${stack}/host/output?request=${encodeURIComponent(id)}`)
      .then(response => response.ok ? keepLines(id, response) : Promise.reject())
      .catch(() => { lines.set(id, 'The output could not be read.'); showLines(document.getElementById(record.id)); });
  });

  // The place of a request that was just sent, until its record is read: at once, and again for as long as Brine does
  // not answer.
  function start(stack, id) {
    const record = document.createElement('section');
    record.id = `host-record-${id}`;
    record.className = 'stack-record';
    record.tabIndex = -1;
    Object.assign(record.dataset, { hostRecord: id, level: 'running', words: 'Sending', blocks: 'A deploy is being sent. Wait for it to finish.' });
    record.setAttribute('hx-get', `/web/stacks/${stack}/host/status?request=${encodeURIComponent(id)}`);
    record.setAttribute('hx-trigger', 'load, brine:ask, every 3s');
    record.setAttribute('hx-swap', 'outerHTML');
    record.setAttribute('hx-sync', 'this:drop');
    const { box, text } = BrineUI.alert(document, 'running');
    text.innerHTML = `<button type="button" class="ui-opens" aria-expanded="false" aria-controls="${record.id}-more"><span><b data-host-outcome>Sending</b></span></button>`;
    const actions = document.createElement('div');
    actions.className = 'ui-alert-actions';
    box.append(actions);
    const more = document.createElement('div');
    more.className = 'stack-record-more';
    more.id = `${record.id}-more`;
    more.hidden = true;
    more.innerHTML = '<div data-host-lines hidden><pre data-host-log hidden></pre></div>';
    record.append(box, more);
    slot.replaceChildren(record);
    htmx.process(record);
    record.focus({ preventScroll: true });
    slot.scrollIntoView({ block: 'nearest' });
    document.getElementById('stack-deploy-says').textContent = 'Sending';
  }

  for (const record of slot?.querySelectorAll('[data-host-record]') || []) {
    told.set(record.id, { ...record.dataset });
    tick();
  }
  return {
    start, keepLines,
    sent: (id, again) => sent.set(id, again),
    ask: id => { const record = document.getElementById(`host-record-${id}`); if (record) htmx.trigger(record, 'brine:ask'); },
    lost: id => { const record = document.getElementById(`host-record-${id}`); if (record) lost(record); },
  };
})();

// What waits at the stack for runs of its jobs (ui/stack-waits). It is read again only while something does, at the
// Live Updates setting of this browser, and turns into the request's progress once that is sent.
const hostWaits = (() => {
  const box = () => document.getElementById('stack-waits');
  if (!box()) return { read: async () => {}, focus() {} };
  const panel = document.getElementById('panel-Overview');
  // since is the wait the page knows of. Automatic work is taken from the list a moment before its request is
  // recorded, so the page goes on asking a few times after a wait it saw.
  let since = box().dataset.since, settle = 0, timer = 0, reading;

  const shown = () => !panel.hidden && document.visibilityState === 'visible' && !document.querySelector('dialog[open]');
  function schedule() {
    const { enabled, interval } = BrineUI.live.read();
    if (!enabled || !shown() || !(since || settle > 0)) {
      clearTimeout(timer);
      timer = 0;
      return;
    }
    timer ||= setTimeout(() => {
      timer = 0;
      if (settle > 0) settle--;
      read();
    }, interval * 1000);
  }

  function draw(html) {
    const part = document.createElement('template');
    part.innerHTML = html;
    const next = part.content.querySelector('#stack-waits');
    if (!next) return;
    const now = box();
    const record = part.content.querySelector('[data-waits-record]')?.content.querySelector('[data-host-record]');
    const known = since;
    if (next.dataset.key !== now.dataset.key) {
      const at = now.contains(document.activeElement) ? document.activeElement.id : null;
      const open = now.querySelector('#stack-waits-line')?.getAttribute('aria-expanded') === 'true';
      now.replaceWith(next);
      window.brineFormatTimes?.(next);
      if (open && next.querySelector('#stack-waits-line')) {
        next.querySelector('#stack-waits-line').setAttribute('aria-expanded', 'true');
        next.querySelector('#stack-waits-more').hidden = false;
      }
      if (at !== null) (document.getElementById(at) || next).focus({ preventScroll: true });
    }
    if (next.dataset.since) {
      since = next.dataset.since;
      settle = 0;
      return;
    }
    if (!known) return;
    if (record) {
      settle = 0;
      since = '';
      const slot = document.getElementById('stack-deploy');
      slot.replaceChildren(record);
      window.brineFormatTimes?.(record);
      htmx.process(record);
      document.body.dispatchEvent(new CustomEvent('brine:stack-changed'));
    } else if (next.querySelector('[data-waits-ended]')) {
      settle = 0;
      since = '';
    } else if (!settle) {
      settle = 6;
    } else if (settle === 1) {
      since = '';
    }
  }

  function read() {
    // One read at a time, and one more where something was said meanwhile.
    if (reading) return reading.then(read);
    const { stack } = box().dataset;
    reading = fetch(`/web/stacks/${stack}/host/waits?since=${encodeURIComponent(since)}`)
      .then(response => response.ok && !response.redirected ? response.text().then(draw) : null)
      .catch(() => {}) // what is shown stays, and is asked for again
      .finally(() => { reading = undefined; schedule(); });
    return reading;
  }

  document.addEventListener('click', async event => {
    const button = event.target.closest('[data-waits-cancel]');
    if (button) {
      button.disabled = true;
      let said = 'Brine did not answer, so whether it was cancelled is not known.';
      try {
        const response = await fetch(`/api/stacks/${box().dataset.stack}/waiting`, { method: 'DELETE', headers: brineHeaders() });
        // One that waits no longer is answered as a conflict, and the read says what became of it.
        said = response.ok || response.status === 409 ? '' : ((await response.json().catch(() => null))?.error || 'It was not cancelled.');
      } catch { /* said already */ }
      if (said) showToast('Not cancelled', 'error', said);
      await read();
      const left = box().querySelector('[data-waits-cancel]');
      if (left) left.disabled = false;
      else if (!document.activeElement || document.activeElement === document.body) box().focus({ preventScroll: true });
      htmx.trigger(document.body, 'git-refresh');
    } else if (event.target.closest('#stack-containers-refresh')) {
      read();
    }
  });
  document.body.addEventListener('brine:stack-changed', () => read());
  document.querySelector('[role="tablist"][aria-label="Stack sections"]')?.addEventListener('brine:stack-tab-change', () => queueMicrotask(schedule));
  document.addEventListener('visibilitychange', schedule);
  window.addEventListener('storage', event => { if (event.key === BrineUI.live.key || event.key === null) schedule(); });
  new MutationObserver(schedule).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
  schedule();
  return { read, focus: () => (box().querySelector('[data-waits-cancel]') || box()).focus({ preventScroll: true }) };
})();

// Planning on a host, and what is asked before a plan is applied. The request is sent once.
(() => {
  const button = document.getElementById('host-plan-button');
  const result = document.getElementById('plan-result');
  const planTab = document.getElementById('tab-Plan');
  if (!button || !result || !planTab) return;

  let pulling; // the AbortController of an update's pull under way
  let asking; // what the job dialog's choices are sent with besides
  let before = null; // the tab and the control a plan was opened from
  function openPlan() {
    if (planTab.hidden) {
      const tab = document.querySelector('[data-stack-tab][aria-selected="true"]');
      before = { tab, control: document.activeElement === document.body ? null : document.activeElement };
    }
    planTab.hidden = false;
    planTab.textContent = 'Plan';
    // While a plan is open, applying it is the one green button.
    button.classList.replace('ui-button-primary', 'ui-button-outline');
    planTab.click();
  }
  // Closing brings one back to where the plan was asked for.
  function closePlan(to) {
    if (planTab.hidden) return;
    pulling?.abort();
    const there = planTab.getAttribute('aria-selected') === 'true';
    result.replaceChildren();
    planTab.hidden = true;
    button.classList.replace('ui-button-outline', 'ui-button-primary');
    if (to || there) (to || before?.tab || document.getElementById('tab-Overview')).click();
    if (to || !there) return;
    const control = before?.control;
    (control?.isConnected && !control.disabled && control.checkVisibility() ? control : button).focus({ preventScroll: true });
  }
  document.addEventListener('brine:close-plan', () => closePlan());
  document.addEventListener('brine:plan-discarded', () => closePlan());

  // A plan that waits for approval is read, not planned.
  const isPlan = elt => elt === button || elt?.matches?.('[data-host-plan-button], [data-host-waiting]');
  document.addEventListener('htmx:beforeRequest', event => {
    const { elt } = event.detail;
    if (!isPlan(elt)) return;
    pulling?.abort(); // another plan takes the pull's place
    openPlan();
    if (elt.hasAttribute('data-host-waiting')) result.replaceChildren();
    else result.innerHTML = '<div class="stack-loading"><span class="ui-spinner" aria-hidden="true"></span><span>Planning</span></div>';
  });
  // Needs attention links here to open it.
  const waiting = document.querySelector('[data-host-waiting]');
  const asked = new URLSearchParams(location.search);
  if (waiting && asked.get('review') === 'waiting') window.addEventListener('load', () => waiting.click(), { once: true });
  // After a draft was accepted, Plan is the next step.
  if (asked.get('accepted') === '1') button.focus();
  // Create, of New stack, leads here. Only a page of Brine's own may ask for it.
  if (asked.get('plan') === '1') {
    const address = new URL(location.href);
    address.searchParams.delete('plan');
    history.replaceState(history.state, '', address);
    const ours = document.referrer && new URL(document.referrer).origin === location.origin;
    if (ours) window.addEventListener('load', () => { if (!button.disabled) button.click(); }, { once: true });
  }

  // show puts an answer on the Plan tab. One with nothing to discard is closed.
  function show(...parts) {
    result.replaceChildren(...parts);
    answered();
  }
  function answered() {
    const changes = Number(result.querySelector('[data-host-review]')?.dataset.changes);
    if (changes > 5) planTab.innerHTML = `Plan <span class="stack-tab-count">${changes}<span class="sr-only"> changes</span></span>`;
    if (!result.querySelector('[data-host-discard], [data-host-pull-cancel], [data-plan-close]')) {
      const actions = Object.assign(document.createElement('div'), { className: 'ui-actions' });
      const close = Object.assign(document.createElement('button'), { type: 'button', className: 'ui-button ui-button-ghost', textContent: 'Close' });
      close.dataset.planClose = '';
      actions.append(close);
      result.append(actions);
    }
    // A plan is read from its top: focus on a control further down would scroll past its changes and warnings.
    result.querySelector('[data-plan-heading], button, input, a')?.focus({ preventScroll: true });
  }
  result.addEventListener('click', event => { if (event.target.closest('[data-plan-close]')) closePlan(); });
  // A plan, another plan in its place, or why it was not discarded.
  result.addEventListener('htmx:afterSwap', event => { if (event.detail.target.matches('#plan-result, [data-host-review]')) answered(); });

  // A plan that fails before any answer replaces the spinner with why; nothing was planned, so nothing can be applied.
  // htmx swaps no error response.
  function planFailed(status, message) {
    const { box, text } = BrineUI.alert(document, 'unknown', 'status');
    box.dataset.hostPlanFailed = '';
    if (status === 401 || status === 403) {
      const link = Object.assign(document.createElement('a'), { href: '/login?next=' + encodeURIComponent(location.pathname), textContent: 'Sign in again' });
      text.append('Your session may have expired. ', link, ' and plan again. Nothing was sent.');
    } else if (status >= 400 && status < 500) {
      text.textContent = ((message || '').trim() || `Brine answered ${status}.`) + ' Nothing was planned.';
    } else {
      text.textContent = 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.';
    }
    show(box);
  }
  for (const type of ['htmx:sendError', 'htmx:timeout', 'htmx:responseError']) {
    document.addEventListener(type, event => {
      if (isPlan(event.detail.elt)) planFailed(event.detail.xhr?.status, event.detail.xhr?.responseText);
    });
  }

  // A refusal that asks for a job opens the form that runs one of the recipe's jobs, read each time it opens; its
  // plan is a plan like any other.
  const jobForm = document.getElementById('host-job-form');
  const jobChoice = document.getElementById('host-job-choice');
  document.addEventListener('click', event => {
    const button = event.target.closest('[data-host-run-job]');
    if (!button || !jobForm) return;
    jobForm.hidden = !jobForm.hidden;
    button.setAttribute('aria-expanded', String(!jobForm.hidden));
    if (jobForm.hidden) return;
    jobForm.dataset.job = button.dataset.job || '';
    jobForm.scrollIntoView({ block: 'nearest' });
    window.htmx.trigger(jobChoice, 'brine:jobs');
  });
  // The job the refusal asked for is the one chosen, where the list has it.
  jobChoice?.addEventListener('htmx:afterSwap', () => {
    const select = jobForm.elements.job;
    if ([...select?.options || []].some(option => option.value === jobForm.dataset.job)) select.value = jobForm.dataset.job;
    select?.focus();
  });
  // A list that could not be read at all says so, and offers nothing to run.
  for (const failed of ['htmx:responseError', 'htmx:sendError', 'htmx:timeout']) {
    jobChoice?.addEventListener(failed, () => {
      const { box, text } = BrineUI.alert(document, 'unknown', 'alert');
      text.textContent = 'The jobs are unknown: Brine did not answer. Close this form and open it again.';
      jobChoice.replaceChildren(box);
    });
  }

  // Planning again from inside a review or a refusal: what the review was asked with, and what the control changes of
  // it. The form stays on the page while its result changes.
  const replanForm = document.getElementById('host-replan-form');
  function replan(control) {
    if (!replanForm) return;
    const review = control.closest('[data-host-review]');
    // The review on screen is not what was just chosen, so it is not sent.
    const apply = review?.querySelector('[data-host-apply-button]');
    if (apply) apply.disabled = true;
    const choices = { ...JSON.parse(review?.dataset.choices || '{}'), ...JSON.parse(control.dataset.set || '{}') };
    // Skipping a save adds its service to the list, or takes it off.
    const { snapshotSkip } = control.dataset;
    if (snapshotSkip) {
      const skip = new Set((choices.skip || '').split(',').filter(Boolean));
      if (control.checked) skip.add(snapshotSkip);
      else skip.delete(snapshotSkip);
      choices.skip = [...skip].join(',');
    }
    for (const field of replanForm.elements) field.value = choices[field.name] || '';
    replanForm.requestSubmit();
  }
  result.addEventListener('click', event => {
    const control = event.target.closest('button[data-replan]');
    if (control) replan(control);
  });
  result.addEventListener('change', event => {
    if (event.target.matches('input[data-replan]')) replan(event.target);
  });

  // Pulling an update's images: the lines are progress, and what follows the line this answer's header names is the
  // review, or why there is none. Leaving or cancelling stops the pull; it is never sent again by itself.
  result.addEventListener('click', event => {
    if (!event.target.closest('[data-host-pull-cancel]')) return;
    const stopped = pulling;
    pulling?.abort();
    if (!stopped) { closePlan(); return; }
    const { box, text } = BrineUI.alert(document, 'info', 'status');
    text.textContent = 'Update cancelled. Nothing was recreated. Images already pulled stay on the host.';
    show(box);
  });
  async function hostPull(form) {
    const section = form.closest('[data-host-update]');
    const log = section.querySelector('[data-host-log]');
    const submit = form.querySelector('[data-host-pull-button]');
    const body = new URLSearchParams(new FormData(form));
    form.querySelectorAll('input[type="password"]').forEach(input => { input.value = ''; });
    submit.disabled = true;
    log.hidden = false;
    log.textContent = '';
    const abort = new AbortController();
    pulling = abort;
    const fail = message => {
      log.textContent += '\n' + message + '\n';
      submit.disabled = false;
    };
    // rest is a line that is not whole yet, which may be the start of the marker, and after the marker the page part.
    let answer = false, rest = '';
    try {
      const res = await fetch(`/web/stacks/${section.dataset.stack}/host/update-pull`, {
        method: 'POST',
        headers: brineHeaders({ 'Content-Type': 'application/x-www-form-urlencoded' }),
        body,
        signal: abort.signal,
      });
      if (!res.ok) {
        fail((await res.text()).trim());
        return;
      }
      const marker = res.headers.get('X-Brine-Page-Part') + '\n';
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        rest += decoder.decode(value, { stream: true });
        if (answer) continue;
        const at = rest.indexOf(marker);
        answer = at >= 0;
        const lines = answer ? at : rest.lastIndexOf('\n') + 1;
        log.append(rest.slice(0, lines));
        log.scrollTop = log.scrollHeight;
        rest = rest.slice(answer ? at + marker.length : lines);
      }
    } catch {
      if (!abort.signal.aborted) fail('The connection to Brine was lost. Whether the images were pulled is unknown; nothing was recreated.');
      return;
    } finally {
      if (pulling === abort) pulling = undefined;
    }
    if (abort.signal.aborted) return;
    if (!answer) {
      fail(rest + '\nThe pull ended without an answer. Nothing was recreated.');
      return;
    }
    result.innerHTML = rest;
    htmx.process(result);
    window.brineFormatTimes?.(result);
    answered();
  }

  // Refused before anything was sent. A plan that is out of date can only be made again; any other can be applied again.
  function notSent(form, message, outOfDate) {
    const { box, text } = BrineUI.alert(document, 'wrong', '', message);
    box.dataset.hostNotSent = '';
    text.textContent = outOfDate ? 'Plan out of date' : 'Not sent';
    form.querySelector('[data-host-refusal]').replaceChildren(box);
    box.scrollIntoView({ block: 'nearest' });
    if (!outOfDate) return;
    const apply = form.querySelector('[data-host-apply-button]');
    apply.type = 'button';
    apply.className = 'ui-button ui-button-primary';
    apply.dataset.replan = '';
    apply.dataset.set = '{"request":""}'; // images that were pulled for it may be old too
    apply.querySelector('span').textContent = 'Plan again';
    if (apply.dataset.paletteAction) apply.dataset.paletteAction = 'Plan again';
  }

  // What is asked while a job's run holds a plan up. The review stays as it is under the dialog, and each choice sends
  // its form again.
  function askJobs(form, html, chosen) {
    asking = chosen;
    const part = document.createElement('div');
    part.innerHTML = html;
    const next = part.querySelector('#job-dialog');
    let dialog = document.getElementById('job-dialog');
    if (dialog) {
      dialog.replaceChildren(...next.children);
      window.brineFormatTimes?.(dialog);
      dialog.querySelector('[data-job-choice="cancel"]').focus();
      return;
    }
    dialog = next;
    document.body.append(dialog);
    window.brineFormatTimes?.(dialog);
    const busy = () => dialog.hasAttribute('data-busy');
    // Escape is Cancel, which is off while a choice is being sent.
    dialog.addEventListener('keydown', event => { if (event.key === 'Escape' && busy()) event.preventDefault(); });
    dialog.addEventListener('cancel', event => { if (busy()) event.preventDefault(); });
    dialog.addEventListener('close', () => {
      dialog.remove();
      const submit = form.querySelector('[data-host-apply-button]');
      if (!dialog.hasAttribute('data-done') && submit?.isConnected) submit.focus();
    });
    dialog.addEventListener('click', event => {
      const choice = event.target.closest('[data-job-choice]')?.dataset.jobChoice;
      if (choice === 'wait') hostApply(form, { ...asking, wait: true });
      if (choice === 'restart') hostApply(form, { ...asking, stop: event.target.closest('[data-job-runs]').dataset.jobRuns.split(' ') });
    });
    dialog.showModal();
  }
  function jobsBusy(busy) {
    const dialog = document.getElementById('job-dialog');
    if (!dialog) return;
    dialog.toggleAttribute('data-busy', busy);
    dialog.querySelectorAll('button').forEach(button => { button.disabled = busy; });
  }
  function closeJobs(done) {
    const dialog = document.getElementById('job-dialog');
    if (!dialog) return;
    if (done) dialog.setAttribute('data-done', '');
    dialog.close();
  }

  // Going ahead after a "not now" sends the same form, which may have left the page by then: anyway are the services
  // not to ask, and of is the request that was told no.
  function apartFromThePage(form, message, outOfDate) {
    if (!outOfDate) {
      showToast('Not sent', 'error', message);
      return;
    }
    const apply = form.querySelector('[data-host-apply-button]');
    apply.dataset.set = '{"request":""}';
    openPlan();
    replan(apply);
  }

  async function hostApply(form, choice = {}) {
    const { stack, request } = form.closest('[data-host-review]').dataset;
    let id = choice.of || request;
    const submit = form.querySelector('[data-host-apply-button]');
    if (submit.getAttribute('aria-busy')) return;
    const body = new URLSearchParams(new FormData(form));
    if (choice.anyway) {
      body.set('request', choice.of);
      body.set('stop_anyway', choice.anyway.join(' '));
    }
    const refused = choice.anyway ? apartFromThePage : notSent;
    if (choice.wait) body.set('wait', 'on');
    for (const run of choice.stop || []) body.append('stop_runs', run);
    submit.disabled = true;
    submit.setAttribute('aria-busy', 'true');
    jobsBusy(true);
    form.querySelector('[data-host-refusal]').replaceChildren();
    const free = () => {
      submit.disabled = false;
      submit.removeAttribute('aria-busy');
    };
    let sent = false;
    const toRecord = () => {
      sent = true;
      free();
      closeJobs(true);
      closePlan(document.getElementById('tab-Overview'));
      const of = id;
      hostRecords.sent(of, anyway => hostApply(form, { anyway, of }));
      hostRecords.start(stack, of);
    };
    try {
      const res = await fetch(`/web/stacks/${stack}/host/apply`, {
        method: 'POST',
        headers: brineHeaders({ 'Content-Type': 'application/x-www-form-urlencoded' }),
        body,
      });
      const answer = res.headers.get('X-Brine-Host-Apply');
      id = res.headers.get('X-Brine-Request') || id;
      if (answer === 'sent') {
        toRecord();
        await hostRecords.keepLines(id, res);
      } else if (answer === 'waiting') {
        closeJobs(true);
        closePlan(document.getElementById('tab-Overview'));
        await hostWaits.read();
        hostWaits.focus();
        return;
      } else {
        const message = (await res.text()).trim();
        free();
        if (answer === 'jobs') {
          jobsBusy(false);
          askJobs(form, message, choice.anyway ? { anyway: choice.anyway, of: choice.of } : {});
          return;
        }
        closeJobs();
        refused(form, message, res.headers.get('X-Brine-Plan') === 'out-of-date');
        return;
      }
    } catch {
      // A wait sends nothing to the host, so only the stack's page can say whether it was taken. Going ahead has
      // another request ID, which is not known here.
      if (choice.wait || (choice.anyway && !sent)) {
        free();
        closeJobs();
        refused(form, choice.wait ? 'Brine did not answer, so whether it waits is not known.' : 'Brine did not answer, so whether it was sent is not known.', false);
        hostWaits.read();
        document.body.dispatchEvent(new CustomEvent('brine:stack-changed'));
        return;
      }
      // Whether it arrived is not known here. It is not sent again: the record says.
      if (!sent) toRecord();
      hostRecords.lost(id);
    }
    hostRecords.ask(id);
  }

  result.addEventListener('submit', event => {
    const act = event.target.matches('[data-host-apply]') ? hostApply : event.target.matches('[data-host-pull]') ? hostPull : null;
    if (!act) return;
    event.preventDefault();
    act(event.target);
  });
})();

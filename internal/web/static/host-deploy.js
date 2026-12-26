// Deploying a stack to a paired host. The request is sent once. When the
// stream ends for any reason, the page reads the host's own record of it.
(() => {
  let pulling; // the AbortController of an update's pull under way
  const button = document.getElementById('host-plan-button');
  const result = document.getElementById('plan-result');
  const planTab = document.getElementById('tab-Plan');
  if (!button || !result || !planTab) return;

  function showPlanTab() {
    planTab.hidden = false;
    planTab.click();
    document.getElementById('plan-tools').hidden = false;
  }
  // A plan that waits for approval is read, not planned.
  document.addEventListener('htmx:beforeRequest', event => {
    if (!event.detail.elt.hasAttribute('data-host-waiting')) return;
    pulling?.abort();
    result.replaceChildren();
    showPlanTab();
  });
  // Needs attention links here to open it.
  const waiting = document.querySelector('[data-host-waiting]');
  if (waiting && new URLSearchParams(location.search).get('review') === 'waiting') {
    window.addEventListener('load', () => waiting.click(), { once: true });
  }
  // After a draft was accepted, Plan is the next step.
  if (new URLSearchParams(location.search).get('accepted') === '1') button.focus();
  // "Create and plan" of New stack leads here. Only a page of Brine's own may ask for it.
  const address = new URL(location.href);
  if (address.searchParams.get('plan') === '1') {
    address.searchParams.delete('plan');
    history.replaceState(history.state, '', address);
    const ours = document.referrer && new URL(document.referrer).origin === location.origin;
    if (ours) window.addEventListener('load', () => { if (!button.disabled) button.click(); }, { once: true });
  }
  document.addEventListener('htmx:beforeRequest', event => {
    if (event.detail.elt !== button && !event.detail.elt.hasAttribute('data-host-plan-button')) return;
    pulling?.abort(); // another plan takes the pull's place
    result.setAttribute('role', 'status');
    result.innerHTML = '<div class="stack-loading"><span class="ui-spinner" aria-hidden="true"></span><span>Planning on the host…</span></div>';
    showPlanTab();
  });
  // A plan that fails before any answer replaces the spinner with why; nothing
  // was planned, so nothing can be applied. htmx swaps no error response.
  const isPlan = elt => elt === button || elt?.hasAttribute?.('data-host-plan-button') || elt?.hasAttribute?.('data-host-waiting');
  function planFailed(status, message) {
    const { box, text: note } = BrineUI.alert(document, 'unknown', 'status');
    box.dataset.hostPlanFailed = '';
    if (status === 401 || status === 403) {
      const link = document.createElement('a');
      link.href = '/login?next=' + encodeURIComponent(location.pathname);
      link.textContent = 'Sign in again';
      note.append('Your session may have expired. ', link, ' and plan again. Nothing was sent.');
    } else if (status >= 400 && status < 500) {
      note.textContent = ((message || '').trim() || `Brine answered ${status}.`) + ' Nothing was planned.';
    } else {
      note.textContent = 'Plan unavailable: Brine could not be reached or failed to answer. Nothing was planned; try again.';
    }
    result.replaceChildren(box);
  }
  document.addEventListener('htmx:sendError', event => { if (isPlan(event.detail.elt)) planFailed(0); });
  document.addEventListener('htmx:timeout', event => { if (isPlan(event.detail.elt)) planFailed(0); });
  document.addEventListener('htmx:responseError', event => {
    if (isPlan(event.detail.elt)) planFailed(event.detail.xhr.status, event.detail.xhr.responseText);
  });
  // Run job opens a form that lists the recipe's jobs, read each time it opens;
  // its plan is a plan like any other.
  const jobButton = document.getElementById('host-job-button');
  const jobForm = document.getElementById('host-job-form');
  const jobChoice = document.getElementById('host-job-choice');
  jobButton?.addEventListener('click', () => {
    jobForm.hidden = !jobForm.hidden;
    jobButton.setAttribute('aria-expanded', String(!jobForm.hidden));
    if (!jobForm.hidden) window.htmx.trigger(jobChoice, 'brine:jobs');
  });
  jobChoice?.addEventListener('htmx:afterSwap', () => jobForm.elements.job?.focus());
  // A list that could not be read at all says so, and offers nothing to run.
  for (const failed of ['htmx:responseError', 'htmx:sendError', 'htmx:timeout']) {
    jobChoice?.addEventListener(failed, () => {
      const { box, text } = BrineUI.alert(document, 'unknown', 'alert');
      text.textContent = 'The jobs are unknown: Brine did not answer. Close this form and open it again.';
      jobChoice.replaceChildren(box);
    });
  }
  // A retry is offered only after the host refused for that reason, and is one
  // request: the next plan from the form is not a retry.
  result.addEventListener('click', event => {
    const retry = event.target.closest('[data-retry-job]');
    if (!retry || !jobForm) return;
    // The list may not have been read on this page; the host checks the name.
    let job = jobForm.elements.job;
    if (!job) jobChoice.replaceChildren(job = Object.assign(document.createElement('select'), { name: 'job', className: 'ui-select ui-input-sm ui-mono' }));
    if (![...job.options].some(o => o.value === retry.dataset.retryJob)) job.add(new Option(retry.dataset.retryJob));
    job.value = retry.dataset.retryJob;
    jobForm.elements.retry_job.value = 'on';
    jobForm.requestSubmit();
    jobForm.elements.retry_job.value = '';
  });
  // Planning again from inside a review or a refusal: with rollback turned on
  // or off, or to recover. The form stays on the page while its result changes.
  const replanForm = document.getElementById('host-replan-form');
  function replan(control) {
    if (!replanForm) return;
    // The review on screen is not what was just chosen, so it is not sent.
    const apply = control.closest('[data-host-review]')?.querySelector('[data-host-apply-button]');
    if (apply) apply.disabled = true;
    for (const field of ['action', 'rollback', 'recover', 'request', 'goback', 'skip', 'restore', 'accept', 'remove', 'volumes', 'prune']) replanForm.elements[field].value = control.dataset[field] || '';
    replanForm.elements.recreate.value = control.closest('[data-recreate]') ? 'on' : '';
    // Skipping a save adds its service to the list, or takes it off.
    if (control.dataset.skipToggle) {
      const skip = new Set(replanForm.elements.skip.value.split(',').filter(Boolean));
      if (control.checked) skip.add(control.dataset.skipToggle);
      else skip.delete(control.dataset.skipToggle);
      replanForm.elements.skip.value = [...skip].join(',');
    }
    replanForm.requestSubmit();
  }
  result.addEventListener('click', event => {
    const control = event.target.closest('button[data-replan]');
    if (control) replan(control);
  });
  result.addEventListener('change', event => {
    if (event.target.matches('input[data-replan]')) replan(event.target);
  });
  document.getElementById('dismiss-plan')?.addEventListener('click', () => {
    pulling?.abort();
    result.replaceChildren();
    planTab.hidden = true;
    document.getElementById('tab-Overview')?.click();
  });
  document.addEventListener('htmx:afterSwap', event => {
    if (event.detail.target === result) focusResult();
  });

  // A plan is read from its top: focus on a control further down would scroll
  // past its changes and warnings.
  function focusResult() {
    result.querySelector('[data-plan-heading], button, input, a')?.focus?.();
  }

  // When the record cannot be read the page says why, and never shows success.
  // Brine unreachable (a network error or a 5xx, as while it stops): the deploy
  // may still be finishing. 401 or 403: the session may have expired. Another
  // 4xx: the response's own message. The last answer, if any, stays in place.
  function showProblem(section, status, message) {
    const final = section.querySelector('[data-host-final]');
    if (!final) return;
    section.querySelector('[data-host-lost]')?.remove();
    const { box, text: note } = BrineUI.alert(document, 'unknown', 'status');
    box.dataset.hostLost = '';
    const link = document.createElement('a');
    if (status === 401 || status === 403) {
      link.href = '/login?next=' + encodeURIComponent(location.pathname + '?tab=history');
      link.textContent = 'Sign in again';
      note.append('Your session may have expired. ', link, ' to see the deploy\'s result.');
    } else if (status >= 400 && status < 500) {
      note.textContent = (message || '').trim() || `Brine answered ${status}.`;
    } else {
      // The stack's History lists the record once Brine answers again.
      link.href = location.pathname + '?tab=history';
      link.textContent = 'Reload to see its result';
      note.append('Lost connection to Brine; the deploy may still be finishing. ', link, '.');
    }
    final.before(box);
  }

  async function readStatus(section, stack, id) {
    const final = section.querySelector('[data-host-final]');
    let res;
    try {
      res = await fetch(`/web/stacks/${encodeURIComponent(stack)}/host/status?request=${encodeURIComponent(id)}`, { headers: brineHeaders({ 'HX-Request': 'true' }) });
    } catch {
      showProblem(section, 0);
      return;
    }
    const body = await res.text().catch(() => '');
    if (!res.ok) {
      showProblem(section, res.status, body);
      return;
    }
    final.innerHTML = body;
    htmx.process(final);
    // Set without htmx, so its times are made relative here.
    window.brineFormatTimes?.(final);
    final.scrollIntoView({ block: 'nearest' });
    document.body.dispatchEvent(new CustomEvent('brine:stack-changed'));
  }
  // The record keeps reading itself while the deploy runs; a read that fails
  // leaves the last answer in place and says why.
  document.addEventListener('htmx:sendError', event => {
    const elt = event.detail.elt;
    if (elt?.matches?.('[data-host-record]')) showProblem(elt.closest('[data-host-review]') || elt.parentElement, 0);
  });
  document.addEventListener('htmx:responseError', event => {
    const elt = event.detail.elt;
    if (!elt?.matches?.('[data-host-record]')) return;
    const xhr = event.detail.xhr;
    showProblem(elt.closest('[data-host-review]') || elt.parentElement, xhr.status, xhr.responseText);
  });
  // Brine answering again takes the notice away.
  document.addEventListener('htmx:afterRequest', event => {
    const elt = event.detail.elt;
    if (event.detail.successful && elt?.matches?.('[data-host-record]')) elt.closest('[data-host-review]')?.querySelector('[data-host-lost]')?.remove();
  });

  // Pulling an update's images: the lines are progress, and what follows the
  // line this answer's header names is the review, or why there is none. Leaving
  // or cancelling stops the pull; it is never sent again by itself.
  result.addEventListener('click', event => {
    if (!event.target.closest('[data-host-pull-cancel]')) return;
    const stopped = pulling;
    pulling?.abort();
    const { box, text: note } = BrineUI.alert(document, 'waiting', 'status');
    note.textContent = stopped ? 'Update cancelled. Nothing was recreated. Images already pulled stay on the host.' : 'Update cancelled. Nothing was pulled or recreated.';
    result.replaceChildren(box);
  });
  function hostPull(form) {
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
    (async () => {
      // rest is a line that is not whole yet, which may be the start of the
      // marker, and after the marker the page part.
      let answered = false, rest = '';
      try {
        const res = await fetch(`/web/stacks/${encodeURIComponent(section.dataset.stack)}/host/update-pull`, {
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
          if (answered) continue;
          const at = rest.indexOf(marker);
          answered = at >= 0;
          const lines = answered ? at : rest.lastIndexOf('\n') + 1;
          log.append(rest.slice(0, lines));
          log.scrollTop = log.scrollHeight;
          rest = rest.slice(answered ? at + marker.length : lines);
        }
      } catch {
        if (!abort.signal.aborted) fail('The connection to Brine was lost. Whether the images were pulled is unknown; nothing was recreated.');
        return;
      } finally {
        if (pulling === abort) pulling = undefined;
      }
      if (abort.signal.aborted) return;
      if (!answered) {
        fail(rest + '\nThe pull ended without an answer. Nothing was recreated.');
        return;
      }
      result.innerHTML = rest;
      htmx.process(result);
      focusResult();
    })();
  }

  // What was applied folds away above its result: there to read, with nothing
  // left in it that plans or applies.
  function foldPlan(section, form) {
    form.remove();
    const plan = document.createElement('details');
    plan.className = 'stack-help';
    plan.dataset.hostReviewed = '';
    const summary = document.createElement('summary');
    const head = section.querySelector('.stack-plan-head');
    summary.textContent = head ? [...head.children].map(part => part.textContent.trim()).join(' · ') : 'Plan';
    head?.remove();
    const body = document.createElement('div');
    body.className = 'stack-plan';
    const result = section.querySelector('[data-host-refusal]');
    while (section.firstChild !== result) body.append(section.firstChild);
    for (const control of body.querySelectorAll('[data-replan]')) control.disabled = true;
    plan.append(summary, body);
    section.prepend(plan);
    // The focus was on the button that went.
    if (document.activeElement === document.body) summary.focus({ preventScroll: true });
    section.scrollIntoView({ block: 'nearest' });
  }

  function hostApply(form) {
    const section = form.closest('[data-host-review]');
    const { stack, request: id } = section.dataset;
    const log = section.querySelector('[data-host-log]');
    const refusal = section.querySelector('[data-host-refusal]');
    const submit = form.querySelector('[data-host-apply-button]');
    submit.disabled = true;
    refusal.hidden = true;
    refusal.textContent = '';
    log.hidden = false;
    log.textContent = '';
    (async () => {
      try {
        const res = await fetch(`/web/stacks/${encodeURIComponent(stack)}/host/apply`, {
          method: 'POST',
          headers: brineHeaders({ 'Content-Type': 'application/x-www-form-urlencoded' }),
          body: new URLSearchParams(new FormData(form)),
        });
        if (res.headers.get('X-Brine-Host-Apply') !== 'sent') {
          // Refused before anything was sent: the same request can be applied
          // again. Shown as a message that wraps, not in the deploy's log.
          log.hidden = true;
          refusal.textContent = (await res.text()).trim();
          refusal.hidden = false;
          submit.disabled = false;
          refusal.scrollIntoView({ block: 'nearest' });
          return;
        }
        foldPlan(section, form);
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          log.append(decoder.decode(value, { stream: true }));
          log.scrollTop = log.scrollHeight;
        }
      } catch {
        log.textContent += '\nThe connection to Brine was lost. The request is not sent again; reading the host\'s record of it.\n';
      }
      // A run with nothing to tell leaves no empty box.
      log.hidden = !log.textContent;
      if (form.isConnected) foldPlan(section, form);
      readStatus(section, stack, id);
    })();
  }

  result.addEventListener('submit', event => {
    const act = event.target.matches('[data-host-apply]') ? hostApply : event.target.matches('[data-host-pull]') ? hostPull : null;
    if (!act) return;
    event.preventDefault();
    act(event.target);
  });
})();

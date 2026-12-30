// The Jobs tab of a stack. While a job waits or runs the visible tab is read
// again at the Live Updates setting of this browser.
(() => {
  const list = document.querySelector('[data-job-tab]');
  if (!list) return;
  const panel = document.getElementById('panel-Jobs');
  const { key, read } = BrineUI.live;
  const clock = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  const exact = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'long' });
  // A refusal stays with its row until something else is asked of the job.
  const refusals = new Map();
  // The button that was pressed with the focus on it: it loses it as it is
  // disabled, and its row is then drawn anew.
  let pressed = '';
  let timer = 0;

  function clocks() {
    for (const time of list.querySelectorAll('time[data-clock]')) {
      const at = new Date(time.dateTime);
      if (!Number.isFinite(at.getTime())) continue;
      time.textContent = clock.format(at);
      time.title = exact.format(at);
    }
  }
  const acting = () => list.querySelector('[data-job-act].htmx-request');
  // One who is on a button with the keyboard is not to have it become another
  // under their fingers.
  const eligible = () => !panel.hidden && document.visibilityState === 'visible' && !document.querySelector('dialog[open]') &&
    list.querySelector('[data-job-busy]') && !list.querySelector('[data-job-act]:focus-visible') && !acting() && !list.classList.contains('htmx-request');
  function schedule() {
    if (!read().enabled || !eligible()) {
      clearTimeout(timer);
      timer = 0;
      return;
    }
    timer ||= setTimeout(() => {
      timer = 0;
      if (read().enabled && eligible()) window.htmx?.trigger(list, 'jobs-refresh');
    }, read().interval * 1000);
  }

  const act = element => element.matches?.('[data-job-act]') && list.contains(element);
  list.addEventListener('htmx:beforeRequest', event => {
    const { elt } = event.detail;
    if (!act(elt)) return;
    pressed = elt === document.activeElement ? elt.id : '';
    refusals.delete(elt.closest('[data-job]').dataset.job);
    elt.closest('[data-job]').querySelector('[data-job-refusal]')?.remove();
    // A read that was sent before would show what was so before.
    window.htmx.trigger(list, 'htmx:abort');
  });
  // Once after a swap of the list or of a row, which fires for each new element.
  let settling = false;
  function settled() {
    settling = false;
    for (const row of list.querySelectorAll('[data-job]')) {
      const said = row.querySelector('[data-job-refusal]'), kept = refusals.get(row.dataset.job);
      if (said) refusals.set(row.dataset.job, said);
      else if (kept) row.querySelector('.stack-row-more').before(kept);
    }
    if (pressed && !acting() && (!document.activeElement || document.activeElement === document.body)) document.getElementById(pressed)?.focus();
    if (!acting()) pressed = '';
    clocks();
    // A log that is still being written is read again with its row.
    for (const log of list.querySelectorAll('[data-job-log-live]')) {
      if (!log.closest('[hidden]') && log.querySelector('pre, .ui-none:not([role="status"]), button')) window.htmx.trigger(log, 'job-log');
    }
    schedule();
  }
  list.addEventListener('htmx:afterSettle', event => {
    if (settling || event.detail.requestConfig?.elt.matches('.job-log, .job-log *')) return;
    settling = true;
    queueMicrotask(settled);
  });
  for (const type of ['htmx:sendError', 'htmx:timeout']) {
    list.addEventListener(type, event => {
      const { elt } = event.detail;
      if (act(elt)) showToast(elt.getAttribute('aria-label') + ' not confirmed', 'error', 'Brine did not answer, so whether it was done is not known.');
      else if (elt.matches('.job-log')) elt.textContent = 'Log not readable';
      else if (elt === list && !list.querySelector('[data-job]')) list.textContent = 'Jobs not readable';
    });
  }
  list.addEventListener('htmx:afterRequest', () => queueMicrotask(schedule));
  document.querySelector('[role="tablist"][aria-label="Stack sections"]')?.addEventListener('brine:stack-tab-change', () => queueMicrotask(schedule));
  document.addEventListener('visibilitychange', schedule);
  document.addEventListener('focusin', schedule);
  document.addEventListener('focusout', () => queueMicrotask(schedule));
  window.addEventListener('storage', event => {
    if (event.key === key || event.key === null) schedule();
  });
  new MutationObserver(schedule).observe(document.body, { subtree: true, attributes: true, attributeFilter: ['open'] });
})();

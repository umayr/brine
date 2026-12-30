// Containers of paired hosts: what a change tells the page. A change answers with
// the container's row as always, and with a notice in a header: nothing, when it
// worked; why not, or that the result is unknown, when it did not.
(function () {
  const level = (notice, name) => {
    notice.className = 'ui-alert ui-alert-' + name;
    notice.querySelector('.ui-mark').className = 'ui-mark ui-mark-' + name;
  };
  // A group replaces itself, so the swap's target is gone: format what replaced it.
  document.body.addEventListener('htmx:afterSettle', () => {
    const groups = document.querySelector('[data-groups]');
    if (groups) window.brineFormatTimes?.(groups);
  });
  document.body.addEventListener('brine-host-notice', event => {
    const notice = document.getElementById('host-action-notice');
    if (!notice) return;
    const { title, text, tone, jobs } = event.detail || {};
    if (!text) { notice.hidden = true; return; }
    notice.querySelector('[data-notice-title]').textContent = title || '';
    notice.querySelector('[data-notice-text]').textContent = text;
    if (jobs) notice.querySelector('[data-notice-text]').append(' ', Object.assign(document.createElement('a'), { href: jobs, textContent: 'Jobs', id: 'jobs-refused-link' }));
    level(notice, tone === 'warn' || !tone ? 'unknown' : 'wrong');
    notice.hidden = false;
  });
  // A request that never got an answer is not a refusal: say so.
  document.body.addEventListener('htmx:sendError', event => {
    if (!event.detail.elt.matches('[data-host-action]')) return;
    const notice = document.getElementById('host-action-notice');
    if (!notice) return;
    notice.querySelector('[data-notice-title]').textContent = 'Not confirmed';
    notice.querySelector('[data-notice-text]').textContent = 'The result is unknown. Brine did not get an answer; read the container again before trying again.';
    level(notice, 'unknown');
    notice.hidden = false;
  });
})();

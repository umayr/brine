// Deploying a stack to a paired host. The request is sent once. When the
// stream ends for any reason, the page reads the host's own record of it.
(() => {
  const button = document.getElementById('host-plan-button');
  const result = document.getElementById('plan-result');
  const planTab = document.getElementById('tab-Plan');
  if (!button || !result || !planTab) return;

  function showPlanTab() {
    planTab.hidden = false;
    planTab.click();
    document.getElementById('plan-tools').hidden = false;
  }
  document.addEventListener('htmx:beforeRequest', event => {
    if (event.detail.elt !== button && !event.detail.elt.hasAttribute('data-host-plan-button')) return;
    result.setAttribute('role', 'status');
    result.innerHTML = '<div class="stack-loading"><span class="ui-spinner" aria-hidden="true"></span><span>Planning on the host…</span></div>';
    showPlanTab();
  });
  document.getElementById('dismiss-plan')?.addEventListener('click', () => {
    result.replaceChildren();
    planTab.hidden = true;
    document.getElementById('tab-Compose')?.click();
  });
  document.addEventListener('htmx:afterSwap', event => {
    if (event.detail.target === result) result.querySelector('button, input, a')?.focus?.();
  });

  function readStatus(section, stack, id) {
    const final = section.querySelector('[data-host-final]');
    htmx.ajax('GET', `/web/stacks/${encodeURIComponent(stack)}/host/status?request=${encodeURIComponent(id)}`, { target: final, swap: 'innerHTML' });
  }

  window.hostApply = (event, form) => {
    event.preventDefault();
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
          return;
        }
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          log.textContent += decoder.decode(value, { stream: true });
          log.scrollTop = log.scrollHeight;
        }
      } catch {
        log.textContent += '\nThe connection to Brine was lost. The request is not sent again; reading the host\'s record of it.\n';
      }
      form.hidden = true;
      readStatus(section, stack, id);
    })();
    return false;
  };

})();

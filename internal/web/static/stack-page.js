// What the buttons of a stack's page do: its files, its dialogs, deleting it, and what an action of a container came to.

// While an action runs every control says why it is disabled. The busy mark is the page's.
window.holdStackActions = function () {
  const page = document.body.dataset;
  if (page.stackActionBusy === 'true') return null;
  const controls = Array.from(document.querySelectorAll('[data-stack-action]'), btn => [btn, btn.disabled, btn.dataset.tip, btn.getAttribute('aria-describedby')]);
  page.stackActionBusy = 'true';
  controls.forEach(([btn, disabled]) => {
    if (!disabled) {
      btn.dataset.tip = 'Another stack action is running. Wait for it to finish.';
      btn.setAttribute('aria-describedby', 'stack-busy-reason');
    }
    btn.disabled = true;
  });
  return () => {
    delete page.stackActionBusy;
    controls.forEach(([btn, disabled, tip, described]) => {
      btn.disabled = disabled;
      if (tip === undefined) delete btn.dataset.tip; else btn.dataset.tip = tip;
      if (described === null) btn.removeAttribute('aria-describedby'); else btn.setAttribute('aria-describedby', described);
    });
  };
};

window.pkSwitchTab = function (btn) {
  const file = btn.dataset.file;
  document.querySelectorAll('.pk-tab').forEach(t => t.setAttribute('aria-pressed', String(t.dataset.file === file)));
  document.querySelectorAll('.pk-panel').forEach(p => { p.hidden = p.dataset.file !== file; });
  document.querySelectorAll('[data-used-file]').forEach(p => { p.hidden = p.dataset.usedFile !== file; });
};

(() => {
  const shown = document.querySelector('.pk-panel:not([hidden])')?.dataset.file;
  const active = [...document.querySelectorAll('.pk-tab')].find(tab => tab.dataset.file === shown);
  if (active) pkSwitchTab(active);

  // The lines of who uses each file arrive later: show the open file's.
  document.addEventListener('htmx:afterSwap', event => {
    const open = event.target.id === 'stack-used-by' && document.querySelector('.pk-tab[aria-pressed="true"]');
    if (open) pkSwitchTab(open);
  });

  document.addEventListener('click', event => {
    const pressed = selector => event.target.closest(selector);
    const button = pressed('button, a');
    if (!button) return;
    if (button.matches('.pk-tab')) pkSwitchTab(button);
    if (button.matches('[data-close-output]')) document.getElementById('action-output').hidden = true;
    if (button.matches('#stack-restore-button')) {
      const tab = document.getElementById('tab-History');
      tab.click();
      tab.focus();
    }
    if (button.matches('#stack-delete-button')) askToDelete(button.dataset);
    // A panel of the Compose tab folds; what runs in it goes on.
    if (button.matches('[data-panel-toggle]')) {
      const expanded = button.getAttribute('aria-expanded') === 'true';
      button.setAttribute('aria-expanded', String(!expanded));
      for (const id of [button.getAttribute('aria-controls'), button.dataset.panelActions]) {
        const part = id && document.getElementById(id);
        if (part) part.hidden = expanded;
      }
    }
  });

  document.addEventListener('htmx:afterRequest', event => {
    if (event.target.closest('[data-git-refresh]')) htmx.trigger(document.body, 'git-refresh');
    if (!event.detail.successful) return;
    // A saved setting closes the dialog it was changed in; the line behind it says what holds now.
    const saved = event.detail.target?.isConnected ? event.detail.target : document.getElementById(event.detail.target?.id);
    const dialog = saved?.matches('[data-saved]') && saved.closest('dialog');
    if (dialog) {
      dialog.close();
      // The save drew the button that opened it again.
      document.querySelector(`[data-dialog-open="${dialog.id}"]`)?.focus();
    }
    // What a check found stands in the rows of the containers and in the page's notices. The answer replaced the button
    // that asked.
    if (event.detail.target?.id === 'stack-updates') {
      document.getElementById('stack-containers-refresh').click();
      document.body.dispatchEvent(new Event('brine:stack-changed'));
    }
  });
  // These panels say themselves why they were refused.
  document.addEventListener('htmx:beforeSwap', event => {
    const { xhr } = event.detail;
    if (!event.target.closest('[data-swap-refusals]') || !(xhr.getResponseHeader('X-Brine-Panel') || xhr.getResponseHeader('X-Brine-Backups'))) return;
    event.detail.shouldSwap = true;
    event.detail.isError = false;
  });

  // Forgetting deletes only Brine's record, where the host cannot be reached.
  function askToDelete({ removes, question }) {
    const { stackName: name, stackRef: at } = document.querySelector('.stack-page').dataset, forget = removes === 'forget';
    withStackVolumes(at, (volumes, secrets) => {
      if (forget) [volumes, secrets] = [volumes.replace('; Teardown removes them', ''), false];
      confirmAction(forget ? 'Forget this stack' : 'Delete stack', question + volumes,
        (confirmed, drop) => deleteStack(name, at, removes === 'containers', confirmed, forget, drop),
        { name, confirmLabel: forget ? 'Forget' : 'Delete', checkbox: secrets && 'Also delete the secret files Brine wrote there', checked: false });
    });
  }

  async function deleteStack(name, at, removeContainers, confirmed, forget, removeSecrets) {
    const button = document.getElementById('stack-delete-button');
    if (button.disabled) return;
    const result = document.getElementById('stack-delete-result');
    const restoreFocus = document.activeElement === button;
    const release = holdStackActions();
    if (!release) return;
    result.textContent = 'Deleting stack…';
    let deleted = false;
    let refused;
    let message = 'Delete could not be confirmed. Check stack inventory and inspect containers before retrying.';
    try {
      const res = await fetch(`/api/stacks/${at}`, {
        method: 'DELETE',
        headers: brineHeaders({'Content-Type': 'application/json'}),
        body: JSON.stringify({ remove_containers: !!removeContainers, confirm: confirmed || '', ...(forget && { forget: true }), ...(removeSecrets && { remove_secret_files: true }) }),
      });
      if (res.status === 204 && !res.redirected) {
        deleted = true;
        sessionStorage.setItem('brine-stack-gone', forget ? `Forgot ${name}` : `Deleted ${name}`);
        window.location.href = '/stacks';
        return;
      }
      const answer = res.redirected ? null : await res.json().catch(() => null);
      if (res.status === 200 && answer && answer.deleted === name) {
        // Deleted, but its containers were found by their labels: say so before leaving.
        deleted = true;
        result.replaceChildren(`Deleted. Containers ${answer.containers}. `, Object.assign(document.createElement('a'), { href: '/stacks', textContent: 'Back to stacks' }));
        return;
      }
      // A fixed answer from Brine's own agent says what happened; nothing else is shown.
      if (answer && answer.code === 'not_deleted' && typeof answer.error === 'string') message = answer.error;
      if (answer && answer.code === 'job_running') {
        const jobs = [...new Set((answer.runs || []).map(run => run.job))];
        refused = [`${jobs.length > 1 ? `Jobs ${jobs.join(', ')} are` : jobs.length ? `Job ${jobs[0]} is` : 'A job is'} running. Nothing was deleted. `,
          Object.assign(document.createElement('a'), { href: `/stacks/${at}?tab=jobs`, textContent: 'Jobs', id: 'jobs-refused-link' })];
      }
    } catch {
      // A lost response does not tell us whether Down or deletion ran.
    } finally {
      if (!deleted) {
        result.replaceChildren(...(refused || [message]));
        release();
        if (restoreFocus && document.activeElement === document.body) button.focus();
      }
    }
  }
})();

// A version written into the stack file is followed by its plan, once the page shows it.
(() => {
  const key = 'brine-plan-after-save';
  document.addEventListener('htmx:beforeOnLoad', event => {
    if (event.detail.elt.matches('[data-change-version]') && event.detail.xhr.getResponseHeader('HX-Redirect')) sessionStorage.setItem(key, location.pathname);
  });
  addEventListener('load', () => {
    if (sessionStorage.getItem(key) !== location.pathname) return;
    sessionStorage.removeItem(key);
    document.getElementById('host-plan-button')?.click();
  });
})();

// Container actions in this stack run through Dill and can take a while. Report refusals and unconfirmed outcomes, then
// always read the containers again.
document.body.addEventListener('htmx:afterRequest', event => {
  if (!event.detail.elt.matches('[data-stack-container-action]')) return;
  const notice = document.getElementById('stack-container-action-result');
  const xhr = event.detail.xhr;
  if (event.detail.successful) {
    notice.hidden = true;
  } else {
    const plain = xhr && xhr.status >= 400 && (xhr.getResponseHeader('Content-Type') || '').startsWith('text/plain');
    const text = plain ? xhr.responseText.trim().slice(0, 300) : '';
    notice.querySelector('[data-notice-text]').textContent = text || 'The container action could not be confirmed. Inventory may be stale; inspect the stack before retrying.';
    const jobs = xhr?.getResponseHeader('X-Brine-Jobs');
    if (jobs) notice.querySelector('[data-notice-text]').append(' ', Object.assign(document.createElement('a'), { href: jobs, textContent: 'Jobs', id: 'jobs-refused-link' }));
    notice.hidden = false;
  }
  htmx.trigger('#stack-containers', 'stack-inventory');
});

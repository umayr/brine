(() => {
  function init() {
    const list = document.querySelector('[role="tablist"][aria-label="Stack sections"]');
    if (!list) return;
    const tabs = [...list.querySelectorAll('[role="tab"][data-stack-tab]')];
    const tab = name => tabs.find(item => item.dataset.stackTab === name);
    const legacy = { '#history': 'history', '#variables': 'variables' };
    let active;

    function select(next, focus = false) {
      // An account that is given no source has no Compose tab, and only the
      // Plan tab is ever hidden.
      if (!next || next.hidden) next = tab(list.dataset.defaultTab) || tab('Overview');
      const name = next.dataset.stackTab;
      for (const item of tabs) {
        const selected = item === next;
        item.setAttribute('aria-selected', String(selected));
        item.tabIndex = selected ? 0 : -1;
        document.getElementById(item.getAttribute('aria-controls')).hidden = !selected;
      }
      showMore(next);
      const url = new URL(location.href);
      if (name === list.dataset.defaultTab) url.searchParams.delete('tab');
      else url.searchParams.set('tab', name.toLowerCase());
      if (legacy[url.hash]) url.hash = '';
      if (url.href !== location.href) history.replaceState(history.state, '', url);
      if (focus) next.focus({ preventScroll: true });
      if (next === active) return;
      active = next;
      list.dispatchEvent(new CustomEvent('brine:stack-tab-change', { bubbles: true, detail: { tab: name } }));
      if (name === 'History') {
        const content = document.getElementById('stack-history-content');
        content?.dispatchEvent(new CustomEvent('load-history', { bubbles: true }));
      }
    }
    // On a phone the tabs that do not fit are behind More, which names the one
    // that is open.
    const more = document.querySelector('.stack-more-tabs');
    function showMore(next) {
      if (!more) return;
      const behind = next.hasAttribute('data-behind');
      more.querySelector('[data-more-label]').textContent = behind ? next.firstChild.textContent : 'More';
      more.toggleAttribute('data-current', behind);
      for (const item of more.querySelectorAll('[data-more-tab]')) item.setAttribute('aria-current', String(item.dataset.moreTab === next.dataset.stackTab));
    }
    more?.addEventListener('click', event => {
      const item = event.target.closest('[data-more-tab]');
      if (!item) return;
      more.open = false;
      select(tab(item.dataset.moreTab));
      more.querySelector('summary').focus();
    });
    document.addEventListener('click', event => { if (more?.open && !more.contains(event.target)) more.open = false; });
    more?.addEventListener('keydown', event => {
      if (event.key !== 'Escape' || !more.open) return;
      event.preventDefault();
      event.stopPropagation();
      more.open = false;
      more.querySelector('summary').focus();
    });
    function fromURL() {
      const url = new URL(location.href);
      // Containers was the Overview's name.
      let name = list.dataset.initialTab || legacy[url.hash] || url.searchParams.get('tab')?.toLowerCase();
      if (name === 'containers') name = 'overview';
      delete list.dataset.initialTab;
      select(tabs.find(item => item.dataset.stackTab.toLowerCase() === name));
    }
    list.addEventListener('click', event => {
      const next = event.target.closest('[data-stack-tab]');
      if (tabs.includes(next)) select(next, true);
    });
    list.addEventListener('keydown', event => {
      const visible = tabs.filter(item => !item.hidden);
      const index = visible.indexOf(event.target.closest('[data-stack-tab]'));
      if (index < 0 || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
      const direction = getComputedStyle(list).direction === 'rtl' ? -1 : 1;
      const indices = { ArrowLeft: index - direction, ArrowRight: index + direction, Home: 0, End: visible.length - 1 };
      if (!Object.hasOwn(indices, event.key)) return;
      event.preventDefault();
      select(visible[(indices[event.key] + visible.length) % visible.length], true);
    });
    // A row's Logs opens the Logs tab on its container.
    document.addEventListener('click', event => {
      const link = event.target.closest('[data-open-logs]');
      if (!link || event.metaKey || event.ctrlKey || event.shiftKey || event.button) return;
      event.preventDefault();
      const url = new URL(location.href);
      url.searchParams.set('service', link.dataset.openLogs);
      history.replaceState(history.state, '', url);
      select(tab('Logs'), true);
    });
    document.addEventListener('click', event => {
      if (!event.target.closest('[data-open-history]')) return;
      event.preventDefault();
      if (active === tab('History')) document.getElementById('stack-history-content').dispatchEvent(new CustomEvent('load-history', {bubbles:true}));
      select(tab('History'), true);
    });
    window.addEventListener('hashchange', fromURL);
    window.addEventListener('popstate', fromURL);

    // The History read/review is replaceable. Never leave an old Confirm
    // button on-screen as though it came from a newer failed review.
    const historyContent = document.getElementById('stack-history-content');
    function historyTarget(event) {
      const target = event.detail.target;
      return target === historyContent || target?.id === 'stack-source-history';
    }
    function historyMessage(el, msg, loading = false) {
      const row = document.createElement('div');
      row.className = loading ? 'stack-loading' : 'ui-panel stack-pad';
      row.setAttribute('role', loading ? 'status' : 'alert');
      if (loading) {
        const spinner = document.createElement('span');
        spinner.className = 'ui-spinner'; spinner.setAttribute('aria-hidden', 'true'); row.append(spinner);
      }
      row.append(document.createTextNode(msg));
      el.replaceChildren(row);
    }
    // beforeSend: HTMX already gathered and bound the original form controls.
    document.addEventListener('htmx:beforeSend', event => {
      if (!historyTarget(event)) return;
      const {target, xhr} = event.detail;
      const path = event.detail.requestConfig.path;
      const confirm = path.endsWith('/confirm');
      const setting = path.endsWith('/auto-checkpoint');
      xhr.addEventListener('loadend', () => {
        if (!target.isConnected) return;
        if ((confirm || setting) && xhr.status === 204 && xhr.getResponseHeader('HX-Redirect')) return;
        if (confirm || xhr.status !== 200 || !xhr.responseURL || new URL(xhr.responseURL).pathname === '/login') {
          const detail = xhr.status === 409 && xhr.getResponseHeader('Content-Type')?.startsWith('text/plain') ? xhr.responseText.trim().slice(0, 300) : '';
          historyMessage(target, detail || (confirm ? 'Source publication was not confirmed. Inspect current source and History. Do not resubmit.' : setting ? 'Auto-checkpoint setting could not be confirmed. Reopen History to check it.' : 'History or review unavailable. Check your session and reopen History. No restore was requested.'));
        }
      }, {once:true});
      // Keep the HTMX request's source attached through its lifecycle.
      if (target === historyContent) historyMessage(target, 'Loading history…', true);
      else if (confirm || setting || path.endsWith('/review')) {
        target.querySelectorAll('button').forEach(b => { b.disabled = true; });
        const status = document.createElement('div');
        historyMessage(status, confirm ? 'Publishing source revision…' : setting ? 'Saving checkpoint setting…' : 'Verifying source…', true); target.prepend(status);
      }
    });
    historyContent?.addEventListener('htmx:beforeSwap', event => {
      const xhr = event.detail.xhr;
      if (historyTarget(event) && xhr.responseURL && new URL(xhr.responseURL).pathname === '/login') event.detail.shouldSwap = false;
    });
    historyContent?.addEventListener('htmx:afterSettle', event => {
      if (event.detail.requestConfig?.path?.endsWith('/review') && active === tab('History')) {
        historyContent.querySelector('#source-review-heading')?.focus({preventScroll:true});
      }
    });

    fromURL();
    keepCurrent();
    // Reviewing and replacing the checkout remove or disable the button that had
    // the focus; the answer takes it.
    document.addEventListener('htmx:afterSettle', event => {
      const result = document.getElementById('git-result');
      if (event.detail.target?.id !== 'git-result' || !event.detail.requestConfig?.path?.includes('/git/remote')) return;
      if (document.activeElement === document.body) result.focus({ preventScroll: true });
    });
  }

  // The page was drawn before an apply or a Git change: read it again and put in
  // the parts that change can have moved. A read that fails leaves them as they
  // are.
  function keepCurrent() {
    const status = ['#stack-head-name', '#stack-news', '#stack-deploy-facts', '#host-update-button'];
    const source = [...status, '#stack-fact-revision', '#stack-fact-synced', '#stack-source', '#git-flags', '#git-state-values', '#git-commit-slot', '#git-sync-state', '#git-auto-deploy-last'];
    const wanted = new Set();
    let reading = false;
    async function read() {
      if (reading) return;
      reading = true;
      while (wanted.size) {
        const parts = [...wanted];
        wanted.clear();
        let page;
        try {
          const res = await fetch(location.pathname, { cache: 'no-store' });
          if (!res.ok || res.redirected) break;
          page = new DOMParser().parseFromString(await res.text(), 'text/html');
        } catch { break; }
        for (const part of parts) replace(part, page.querySelector(part));
      }
      reading = false;
    }
    function replace(part, next) {
      const old = document.querySelector(part);
      if (!old || !next) return;
      const file = old.querySelector('.pk-tab[aria-pressed="true"]')?.dataset.file;
      const focused = old.contains(document.activeElement) ? document.activeElement.id : '';
      old.replaceWith(next);
      window.htmx?.process(next);
      window.brineFormatTimes?.(next);
      if (part === '#stack-source') {
        const tabs = [...next.querySelectorAll('.pk-tab')];
        const shown = tabs.find(item => item.dataset.file === file) || tabs.find(item => !next.querySelector(`.pk-panel[data-file="${CSS.escape(item.dataset.file)}"]`)?.hidden);
        window.highlightSource?.();
        if (shown) window.pkSwitchTab?.(shown);
      }
      if (focused) document.getElementById(focused)?.focus({ preventScroll: true });
    }
    const want = parts => { parts.forEach(part => wanted.add(part)); read(); };
    document.body.addEventListener('git-refresh', () => want(source));
    document.body.addEventListener('brine:stack-changed', () => want(status));
    // A record that goes on reading itself replaces itself when it changes.
    document.addEventListener('htmx:afterSwap', event => {
      if (event.detail.requestConfig?.elt?.matches?.('[data-host-record]')) want(status);
    });
  }

  // This deferred script runs in the interactive state, before HTMX binds
  // load-history during DOMContentLoaded. Do not lose the initial deep-link read.
  if (document.readyState !== 'complete') document.addEventListener('DOMContentLoaded', init, { once: true });
  else init();
})();

// An action that cannot do anything, by the state the page shows, is off and says
// why. A state that is not known leaves every action on.
(() => {
  const head = document.getElementById('stack-head-name');
  if (!head) return;
  // Start and restart create no container, so none leaves all four nothing to do.
  const idle = { start: 'start', stop: 'stop', restart: 'restart', down: 'remove' };
  function apply() {
    const observed = document.querySelector('#stack-state [data-observed]');
    const { total, up } = observed?.dataset || {};
    for (const [action, verb] of Object.entries(idle)) {
      const button = document.getElementById(`host-${action}-button`);
      // One that is off for its host stays off whatever the containers say.
      if (!button || button.hasAttribute('data-off')) continue;
      const why = total === '0' ? `Nothing to ${verb}: this stack has no containers.`
        : action === 'start' && total !== undefined && total === up ? 'Every container is already running.' : '';
      button.dataset.does ??= button.dataset.tip || '';
      button.dataset.tip = why || button.dataset.does;
      if (why) {
        button.setAttribute('aria-disabled', 'true');
        button.dataset.idle = why;
      } else {
        button.removeAttribute('aria-disabled');
        delete button.dataset.idle;
      }
    }
  }
  // Ahead of the button's own handlers: pressing one that is off says why.
  document.addEventListener('click', event => {
    const button = event.target.closest?.('[data-idle]');
    if (!button) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    window.showToast?.(button.dataset.idle);
  }, true);
  // The state is replaced by inventory reads and by whole-page reads.
  new MutationObserver(apply).observe(head.parentElement, { childList: true, subtree: true });
  apply();
})();

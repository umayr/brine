(() => {
  function init() {
    const list = document.querySelector('[role="tablist"][aria-label="Stack sections"]');
    if (!list) return;
    const tabs = [...list.querySelectorAll('[role="tab"][data-stack-tab]')];
    const tab = name => tabs.find(item => item.dataset.stackTab === name);
    const legacy = { '#history': 'history', '#variables': 'variables' };
    let active;
    // Where the tabs scroll sideways, the chosen one is brought into view. A tab
    // behind More is not among them.
    function reveal() {
      const chosen = list.querySelector('[aria-selected="true"]');
      if (!chosen?.getClientRects().length) return;
      const box = list.getBoundingClientRect(), own = chosen.getBoundingClientRect();
      if (own.left < box.left) list.scrollLeft -= box.left - own.left;
      else if (own.right > box.right) list.scrollLeft += own.right - box.right;
    }
    new ResizeObserver(reveal).observe(list);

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
      document.getElementById('stack-containers-refresh').hidden = name !== 'Overview';
      const jobs = document.getElementById('stack-jobs-refresh');
      if (jobs) jobs.hidden = name !== 'Jobs';
      reveal();
      const url = new URL(location.href);
      if (name === list.dataset.defaultTab) url.searchParams.delete('tab');
      else url.searchParams.set('tab', name.toLowerCase());
      if (legacy[url.hash]) url.hash = '';
      if (url.href !== location.href) history.replaceState(history.state, '', url);
      if (focus) next.focus({ preventScroll: true });
      if (next === active) return;
      active = next;
      list.dispatchEvent(new CustomEvent('brine:stack-tab-change', { bubbles: true, detail: { tab: name } }));
      // The History tab's lists are read again each time it is opened.
      if (name === 'History') document.getElementById('panel-History').dispatchEvent(new CustomEvent('load-history'));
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
    window.addEventListener('hashchange', fromURL);
    window.addEventListener('popstate', fromURL);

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
    const source = [...status, '#stack-source', '#stack-saved', '#git-flags', '#git-state-values', '#git-commit-slot', '#git-sync-state', '#git-auto-deploy-last', '#git-auto-deploy-next'];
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
      // What a check said stays where it was.
      const said = old.querySelector('#compose-diagnostic');
      if (said) next.querySelector('#compose-diagnostic')?.replaceWith(said);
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
  }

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
    // While a request is not settled, nothing else can be planned.
    const busy = document.querySelector('#stack-deploy [data-blocks]')?.dataset.blocks;
    const observed = document.querySelector('#stack-state [data-observed]');
    const { total, up } = observed?.dataset || {};
    for (const action of ['plan', 'update', 'teardown', ...Object.keys(idle)]) {
      const button = document.getElementById(`host-${action}-button`);
      const verb = idle[action];
      // One that is off for its host stays off whatever the containers say.
      if (!button || button.hasAttribute('data-off')) continue;
      const why = busy ? busy : !verb ? '' : total === '0' ? `Nothing to ${verb}: this stack has no containers.`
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
  // The state is replaced by inventory reads and by whole-page reads.
  for (const part of [head.parentElement, document.getElementById('stack-deploy')]) new MutationObserver(apply).observe(part, { childList: true, subtree: true });
  apply();
})();

// Helpers shared by the server-rendered pages and their regression tests.

// A page whose script finds the session gone goes to sign-in and comes back.
// htmx requests and forms are redirected by the server itself. A page that holds
// typed text takes the event brine:signed-out instead: it says so and stays.
(function (root) {
  const leaves = () => root.document?.dispatchEvent(new CustomEvent('brine:signed-out', { cancelable: true })) ?? true;
  root.document?.addEventListener('htmx:beforeOnLoad', event => {
    const { xhr } = event.detail;
    if (xhr.status === 401 && xhr.getResponseHeader('HX-Redirect') && !leaves()) event.preventDefault();
  });
  if (!root.fetch || !root.location) return;
  const send = root.fetch.bind(root);
  root.fetch = async (input, init) => {
    const response = await send(input, init);
    const followed = response.redirected && new URL(response.url).pathname === '/login';
    if ((followed || response.headers?.get('Brine-Sign-In')) && leaves()) {
      const { pathname, search, hash } = root.location;
      root.location.assign('/login?signedout=1&next=' + encodeURIComponent(pathname + search + hash));
    }
    return response;
  };
})(typeof window === 'undefined' ? globalThis : window);
(function (root) {
  function createStreamStatus() {
    // Only at the start of a line: what Git passes on of a remote's words never
    // is, so a remote cannot say how a push ended.
    let tail = '\n';
    const status = { error: false, done: false };
    return {
      status,
      push(chunk) {
        const text = tail + chunk;
        if (text.includes('\n[brine:error]')) status.error = true;
        if (text.includes('\n[brine:done]')) status.done = true;
        tail = text.slice(-13);
      },
    };
  }

  function createFileFields(doc, name) {
    const input = doc.createElement('input');
    input.type = 'hidden';
    input.name = 'filename';
    input.value = name;
    const textarea = doc.createElement('textarea');
    textarea.name = 'filecontent';
    textarea.className = 'ui-textarea ui-mono nf-textarea';
    textarea.style.minHeight = 'var(--editor-new-min-height)';
    textarea.placeholder = '// ' + name;
    textarea.setAttribute('aria-label', 'Contents of ' + name);
    return { input, textarea };
  }

  // A notice made by a script, as ui/alert makes one: append words and links to
  // .text and put .box on the page. Level is one of ui/alert's; why is the reason,
  // which opens in place, and then .text is inside the button that opens it.
  const levels = { wrong: 'Wrong', waiting: 'Waiting', info: 'Info', running: 'Working', done: 'Done' };
  let opened = 0;
  function alert(doc, level, role, why) {
    const box = doc.createElement('div');
    box.className = 'ui-alert ui-alert-' + level;
    if (role) box.setAttribute('role', role);
    const mark = doc.createElement('span');
    mark.className = 'ui-mark ui-mark-' + level;
    mark.setAttribute('role', 'img');
    mark.setAttribute('aria-label', levels[level] || 'Unknown');
    const words = doc.createElement('div');
    words.className = 'ui-alert-text';
    box.append(mark, words);
    if (!why) return { box, text: words };
    const [button, text, more, reason] = ['button', 'span', 'div', 'p'].map(name => doc.createElement(name));
    more.id = `alert-why-${++opened}`;
    more.className = 'ui-alert-more';
    more.hidden = true;
    reason.textContent = why;
    more.append(reason);
    button.type = 'button';
    button.className = 'ui-opens';
    button.setAttribute('aria-expanded', 'false');
    button.setAttribute('aria-controls', more.id);
    button.append(text);
    words.append(button);
    box.append(more);
    return { box, text };
  }

  // What a form says is wrong, as an alert inside the element the field is
  // described by; no message empties it.
  function tell(element, message) {
    if (!message) { element.replaceChildren(); return; }
    const { box, text } = alert(element.ownerDocument, 'wrong', '');
    text.textContent = message;
    element.replaceChildren(box);
  }

  // off says which lines are left out whatever the query.
  function filterLogLines(container, query, off = () => false) {
    const needle = query.toLowerCase();
    for (const line of container.children) {
      line.hidden = off(line) || !line.textContent.toLowerCase().includes(needle);
    }
  }

  function duration(name, fallback) {
    if (!root.document || typeof root.getComputedStyle !== 'function') return fallback;
    const value = root.getComputedStyle(root.document.documentElement).getPropertyValue(name).trim();
    const match = /^(\d+(?:\.\d+)?)(ms|s)$/.exec(value);
    if (!match) return fallback;
    const milliseconds = Number(match[1]) * (match[2] === 's' ? 1000 : 1);
    return Number.isFinite(milliseconds) ? milliseconds : fallback;
  }

  // The Live Updates preference of this browser (Settings → Live Updates), for
  // everything that reads by itself.
  const live = {
    key: 'brine-live-updates',
    defaults: { enabled: true, interval: 5 },
    intervals: [5, 10, 30, 60],
    read() {
      let saved = null;
      try { saved = JSON.parse(localStorage.getItem(live.key)); } catch (_) { /* defaults */ }
      return {
        enabled: typeof saved?.enabled === 'boolean' ? saved.enabled : live.defaults.enabled,
        interval: live.intervals.includes(saved?.interval) ? saved.interval : live.defaults.interval,
      };
    },
  };

  const api = { createStreamStatus, createFileFields, filterLogLines, duration, alert, tell, live };
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  root.BrineUI = api;
})(typeof window === 'undefined' ? globalThis : window);

// A button with data-copy copies that text. Where the browser refuses, the
// text before the button is selected, to be copied with the keyboard.
(function (root) {
  if (!root.document) return;
  root.document.addEventListener('click', async event => {
    const button = event.target.closest?.('[data-copy]');
    if (!button) return;
    const label = button.querySelector('span') || button;
    try {
      await root.navigator.clipboard.writeText(button.dataset.copy);
      label.textContent = 'Copied';
    } catch (_) {
      const range = root.document.createRange();
      range.selectNodeContents(button.previousElementSibling);
      const selection = root.getSelection(); selection.removeAllRanges(); selection.addRange(range);
      label.textContent = 'Selected: copy it with your keyboard';
    }
  });
})(typeof window === 'undefined' ? globalThis : window);

// htmx finishes a swap some milliseconds later by default: it moves the focus to
// what asks for it, away from where a quick key has put it by then.
if (globalThis.htmx) globalThis.htmx.config.defaultSettleDelay = 0;

// A form that htmx sends is never sent by the browser, which would put its
// fields in the page address. htmx takes a form once the page is loaded: a
// submit before that is held, then sent through htmx.
(function (root) {
  if (!root.document) return;
  const held = new WeakSet();
  root.addEventListener('submit', event => {
    const { target: form, submitter } = event;
    if (event.defaultPrevented || !form.matches('[hx-post], [hx-put], [hx-patch], [hx-delete]')) return;
    event.preventDefault();
    if (held.has(form)) return;
    held.add(form);
    const send = () => {
      if (form.isConnected) {
        root.htmx.process(form);
        // How htmx learns which button was pressed.
        submitter?.dispatchEvent(new FocusEvent('focusin', { bubbles: true }));
        form.requestSubmit(submitter);
      }
      held.delete(form);
    };
    if (root.document.readyState === 'loading') root.addEventListener('DOMContentLoaded', send, { once: true });
    else setTimeout(send);
  });
})(typeof window === 'undefined' ? globalThis : window);

// What pages ask for by attribute, as the page's policy lets no script run from
// one. An event counts for the nearest element that asks.
(function (root) {
  const document = root.document;
  if (!document) return;

  // data-tell="id" says in that element how a request goes: data-tell-busy as
  // it is sent, -done once it worked, -failed when it was refused, -late when it
  // took too long and -lost when nothing answered, or for those two without
  // words of their own. data-tell-answer says what the server did.
  function tell(event, key) {
    const from = event.target.closest?.('[data-tell]');
    if (!from) return;
    const said = from.dataset;
    let text = said[key];
    if (key === 'tellFailed' && said.tellAnswer !== undefined) text = event.detail.xhr.responseText || text;
    if (key === 'tellFailed' || key === 'tellLate') text ??= said.tellLost;
    if (text === undefined) return;
    const out = document.getElementById(said.tell);
    out.hidden = false;
    out.textContent = text;
  }
  for (const [type, key] of [['beforeRequest', 'tellBusy'], ['sendError', 'tellLost'], ['timeout', 'tellLate'], ['responseError', 'tellFailed']]) {
    document.addEventListener('htmx:' + type, event => tell(event, key));
  }
  // htmx tells an answer to the element that asked. If a list was drawn again meanwhile, that one is gone and nobody
  // hears it, not even of a failure: then the page is told.
  const told = new WeakSet();
  document.addEventListener('htmx:afterRequest', event => told.add(event.detail.xhr), true);
  document.addEventListener('htmx:beforeRequest', event => {
    const { elt, xhr } = event.detail;
    xhr.addEventListener('loadend', () => {
      if (!told.has(xhr)) document.body.dispatchEvent(new CustomEvent('htmx:afterRequest', { bubbles: true, detail: { ...event.detail, elt } }));
    });
  });
  document.addEventListener('htmx:afterRequest', event => { if (event.detail.successful) tell(event, 'tellDone'); });

  // A list with data-failed-template="id" shows that template when it could not
  // be read, by itself or from a button in it. With data-failed-first that is
  // only until it was read once: a later read that fails keeps what is there.
  document.addEventListener('htmx:afterSwap', event => {
    const list = event.detail.target;
    if (list?.dataset?.failedFirst !== undefined) delete list.dataset.failedTemplate;
  });
  for (const type of ['htmx:sendError', 'htmx:timeout', 'htmx:responseError']) {
    document.addEventListener(type, event => {
      const list = event.detail.target;
      if (!list?.dataset?.failedTemplate || !list.contains(event.target)) return;
      list.replaceChildren(document.getElementById(list.dataset.failedTemplate).content.cloneNode(true));
      root.htmx.process(list.querySelector('button'));
    });
  }

  // data-poll-seen is not read again while the page or what holds it is hidden,
  // or a part of it is open.
  document.addEventListener('htmx:beforeRequest', event => {
    const polls = event.detail.elt;
    if (polls.hasAttribute('data-poll-seen') && (document.hidden || polls.closest('[hidden]') || polls.querySelector('details[open]'))) event.preventDefault();
  });

  // A new schedule starts with the browser's time zone. An input that asks for it
  // holds UTC, which stays where the browser says none.
  document.addEventListener('htmx:load', event => {
    const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (!zone || zone === 'Etc/Unknown') return;
    for (const input of event.detail.elt.querySelectorAll('[data-own-zone]')) input.value = input.defaultValue = zone;
  });

  // Steps that name Brine's address hold an example until this page's own origin
  // replaces it, where that can be the address: https, or http on this machine.
  document.addEventListener('htmx:load', event => {
    const { protocol, hostname, origin } = root.location;
    if (protocol !== 'https:' && !['localhost', '127.0.0.1', '[::1]'].includes(hostname)) return;
    for (const steps of event.detail.elt.querySelectorAll('[data-own-origin]')) {
      const named = text => text.replace(steps.dataset.ownOrigin, origin);
      for (const code of steps.querySelectorAll('code')) code.textContent = named(code.textContent);
      for (const button of steps.querySelectorAll('[data-copy]')) button.dataset.copy = named(button.dataset.copy);
    }
  });

  // A "not now": the dialog with what each app said, and go once the person
  // chooses to go ahead anyway. asked is {title, apps: [{service, line}], do}.
  // The lines are containers' own text.
  root.BrineUI.notNow = (asked, go) => {
    if (document.getElementById('not-now-dialog')) return;
    const back = document.activeElement;
    const dialog = document.getElementById('not-now-template').content.firstElementChild.cloneNode(true);
    dialog.querySelector('#not-now-title').textContent = asked.title;
    const list = dialog.querySelector('#not-now-apps');
    const one = list.firstElementChild;
    list.replaceChildren(...asked.apps.map(({ service, line }) => {
      const app = one.cloneNode(true);
      app.firstElementChild.textContent = asked.apps.length > 1 ? `${service}: ${line}` : line;
      app.hidden = !app.textContent;
      return app;
    }));
    const anyway = dialog.querySelector('[data-anyway]');
    anyway.textContent = `${asked.do} anyway`;
    anyway.addEventListener('click', () => {
      dialog.close();
      go(asked.apps.map(app => app.service));
    });
    dialog.addEventListener('close', () => {
      dialog.remove();
      if (document.activeElement === document.body && back?.isConnected) back.focus();
    });
    document.body.append(dialog);
    dialog.showModal();
  };

  // A button that htmx sends is answered with it directly, and sends itself
  // again without asking its own question twice.
  document.addEventListener('htmx:afterRequest', event => {
    const { xhr, requestConfig } = event.detail;
    if (!xhr?.getResponseHeader('X-Brine-Not-Now')) return;
    const { path, target } = requestConfig;
    root.BrineUI.notNow(JSON.parse(xhr.responseText), services => {
      // The row may have been drawn again since.
      const source = document.querySelector(`[hx-post="${CSS.escape(path)}"]`) || document.body;
      const unasked = confirm => {
        confirm.preventDefault();
        confirm.stopPropagation();
        confirm.detail.issueRequest(true);
      };
      source.addEventListener('htmx:confirm', unasked);
      root.htmx.ajax('POST', path, { source, target: target?.isConnected ? target : source, values: { stop_anyway: services.join(' ') } });
      source.removeEventListener('htmx:confirm', unasked);
    });
  });

  document.addEventListener('click', event => {
    const button = event.target.closest?.('[data-dialog-open], [data-dialog-close]');
    if (!button) return;
    if (button.dataset.dialogOpen) document.getElementById(button.dataset.dialogOpen).showModal();
    else button.closest('dialog').close();
  });
  document.addEventListener('change', event => {
    if (event.target.matches('[data-submits]')) event.target.form.submit();
  });
})(typeof window === 'undefined' ? globalThis : window);

// Helpers shared by the server-rendered pages and their regression tests.

// A page whose script finds the session gone goes to sign-in and comes back.
// htmx requests and forms are redirected by the server itself.
(function (root) {
  if (!root.fetch || !root.location) return;
  const send = root.fetch.bind(root);
  root.fetch = async (input, init) => {
    const response = await send(input, init);
    const followed = response.redirected && new URL(response.url).pathname === '/login';
    if (followed || response.headers?.get('Brine-Sign-In')) {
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

  // An alert made by a script, as ui/alert makes one: append words and links to
  // .text and put .box on the page. Level is wrong, unknown or waiting.
  function alert(doc, level, role) {
    const box = doc.createElement('div');
    box.className = 'ui-alert ui-alert-' + level;
    if (role) box.setAttribute('role', role);
    const mark = doc.createElement('span');
    mark.className = 'ui-mark ui-mark-' + level;
    mark.setAttribute('role', 'img');
    mark.setAttribute('aria-label', level === 'wrong' ? 'Wrong' : level === 'waiting' ? 'Waiting' : 'Not known');
    const text = doc.createElement('p');
    text.className = 'ui-alert-text';
    box.append(mark, text);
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

  const api = { createStreamStatus, createFileFields, filterLogLines, duration, alert, tell };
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

// A form that htmx sends is never sent by the browser, which would put its
// fields in the page address. htmx takes a new form a moment after it is shown:
// a submit before that is held, then sent through htmx.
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
    else setTimeout(send, root.htmx.config.defaultSettleDelay);
  });
})(typeof window === 'undefined' ? globalThis : window);

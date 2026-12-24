// The one log viewer (ui/log-viewer): a container's log stream, followed or read once. It keeps at most the newest
// lines, and never reconnects by itself, so nothing is shown twice or passed off as gap-free.
(() => {
  const viewer = document.getElementById('container-logs');
  if (!viewer) return;
  const box = document.getElementById('log-container');
  const followToggle = document.getElementById('follow-toggle');
  const tailSelect = document.getElementById('tail-select');
  const status = document.getElementById('log-status');
  const filter = document.getElementById('log-filter');
  const retention = document.getElementById('log-retention');
  const encoder = new TextEncoder();
  let url = viewer.dataset.logUrl || '';
  let bytes = 0;
  let source = null;

  function setStatus(text, kind) {
    status.firstElementChild.className = 'ui-mark ui-mark-' + kind;
    status.lastElementChild.className = 'ui-word ui-word-' + kind;
    status.lastElementChild.textContent = text;
  }
  // A blank box says nothing: once a stream has answered without a line, say so.
  function noLines(text) {
    const empty = document.getElementById('log-empty');
    empty.textContent = text;
    empty.hidden = !text || box.childElementCount > 0;
  }
  function clear() {
    box.replaceChildren();
    bytes = 0;
    retention.hidden = true;
    noLines('');
  }
  function append(html) {
    box.insertAdjacentHTML('beforeend', html);
    document.getElementById('log-empty').hidden = true;
    const line = box.lastElementChild;
    if (!line) return;
    const size = encoder.encode(line.textContent).length;
    line.dataset.logBytes = String(size);
    bytes += size;
    while (box.children.length > 1000 || bytes > 1024 * 1024) {
      const oldest = box.firstElementChild;
      bytes -= Number(oldest.dataset.logBytes);
      oldest.remove();
      retention.hidden = false;
    }
    if (line.isConnected) BrineUI.filterLogLines({ children: [line] }, filter.value);
    if (followToggle.checked) box.scrollTop = box.scrollHeight;
  }
  function close() {
    const open = source;
    source = null;
    open?.close();
  }
  function connect() {
    close();
    noLines('');
    if (!url) return;
    const follow = followToggle.checked;
    setStatus(follow ? 'connecting' : 'loading snapshot', 'waiting');
    const tail = encodeURIComponent(tailSelect.value || '100');
    const stream = new EventSource(url + '?tail=' + tail + '&follow=' + (follow ? '1' : '0'));
    source = stream;
    const finish = (text, kind) => {
      if (source !== stream) return;
      close();
      setStatus(text, kind);
    };
    stream.onopen = () => {
      if (source !== stream || !follow) return;
      setStatus('live', 'ok');
      noLines('No log lines yet.');
    };
    stream.onmessage = event => { if (source === stream) append(event.data); };
    stream.addEventListener('done', () => {
      if (source === stream) noLines('The engine sent no log lines.');
      finish(follow ? 'ended — reload to follow' : 'snapshot loaded', 'off');
    });
    stream.addEventListener('stream-error', () => {
      if (source === stream) noLines('');
      finish('stream failed — reload to retry', 'wrong');
    });
    // Native EventSource retries from the beginning of the tail. Stop instead of
    // duplicating old entries.
    stream.onerror = () => {
      if (source === stream) noLines('');
      finish('disconnected — reload to try again', 'unknown');
    };
  }
  function restart() { clear(); connect(); }

  followToggle.addEventListener('change', () => {
    if (followToggle.checked) restart();
    else {
      close();
      setStatus('paused — reload for a snapshot', 'off');
    }
  });
  viewer.querySelector('[data-log-reload]').addEventListener('click', restart);
  viewer.querySelector('[data-log-clear]').addEventListener('click', clear);
  tailSelect.addEventListener('change', restart);
  filter.addEventListener('input', () => BrineUI.filterLogLines(box, filter.value));
  window.addEventListener('pagehide', () => {
    close();
    clear();
    setStatus('closed — reload to view logs', 'off');
  });
  new MutationObserver(() => { if (followToggle.checked) box.scrollTop = box.scrollHeight; }).observe(box, { childList: true });

  window.brineLogs = {
    // Show the stream at next; '' stops and empties.
    show(next) {
      if (next === url && source) return;
      url = next;
      clear();
      connect();
      if (!url) setStatus('closed', 'off');
    },
    stop() {
      if (!source) return;
      close();
      setStatus('paused — reload for a snapshot', 'off');
    },
  };
  if (!viewer.hasAttribute('data-log-manual')) connect();
})();

import { Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';

const dialog = document.querySelector('dialog[data-console-dialog]');

if (dialog) {
  const start = dialog.querySelector('[data-console-start]');
  const close = dialog.querySelector('[data-console-close]');
  const status = dialog.querySelector('[data-console-status]');
  const target = dialog.querySelector('[data-console-terminal]');
  const csrf = document.querySelector('meta[name="csrf-token"]');
  // Shown while the shell has the keys, which takes Tab and Esc.
  const leave = dialog.querySelector('[data-console-leave]');
  // A refusal whose text is the server's own, safe to show as it is.
  class Refused extends Error {}
  let session = null;
  let previousFocus = null;
  let path = '';

  if (start && close && status && target && leave) {
    // A console that can be resized fills its box: columns and rows follow the
    // box's size, which follows the browser's, and the shell is told each new
    // size. Below the minimum the box scrolls sideways instead.
    const MIN_COLS = 20, MIN_ROWS = 5, MAX_COLS = 500, MAX_ROWS = 200;
    function fit(terminal) {
      const screen = target.querySelector('.xterm-screen');
      if (!screen || terminal.cols < 1 || terminal.rows < 1) return;
      const cellWidth = screen.offsetWidth / terminal.cols;
      const cellHeight = screen.offsetHeight / terminal.rows;
      if (!cellWidth || !cellHeight || !target.clientWidth || !target.clientHeight) return;
      const cols = Math.max(MIN_COLS, Math.min(MAX_COLS, Math.floor(target.clientWidth / cellWidth)));
      const rows = Math.max(MIN_ROWS, Math.min(MAX_ROWS, Math.floor(target.clientHeight / cellHeight)));
      if (cols !== terminal.cols || rows !== terminal.rows) terminal.resize(cols, rows);
    }

    // At the minimum width, or at a fixed 80 columns, the box scrolls sideways.
    // Keep the cursor in view so what is typed, and the start of each line, are
    // never off to one side.
    function followCursor(terminal) {
      const screen = target.querySelector('.xterm-screen');
      if (!screen || terminal.cols < 1 || target.scrollWidth <= target.clientWidth) return;
      const cell = screen.offsetWidth / terminal.cols;
      const x = terminal.buffer.active.cursorX * cell;
      if (x < target.scrollLeft || x + cell > target.scrollLeft + target.clientWidth) {
        target.scrollLeft = Math.max(0, x - target.clientWidth + cell * 4);
      }
      if (terminal.buffer.active.cursorX < 4) target.scrollLeft = 0;
    }

    function stop(message) {
      leave.hidden = true;
      const old = session;
      session = null;
      if (old) {
        old.abort.abort();
        if (old.observer) old.observer.disconnect();
        if (old.socket) {
          old.socket.onopen = null;
          old.socket.onmessage = null;
          old.socket.onerror = null;
          old.socket.onclose = null;
          old.socket.close();
        }
        if (old.terminal) {
          old.terminal.clear();
          old.terminal.dispose();
        }
      }
      target.replaceChildren();
      delete target.dataset.resizable;
      if (message) status.textContent = message;
    }

    // Delegated: a stack's container list is redrawn under the page.
    document.addEventListener('click', (event) => {
      const opener = event.target.closest('[data-console-open]');
      if (!opener || dialog.open) return;
      path = opener.dataset.consoleUrl;
      dialog.querySelector('[data-console-name]').textContent = opener.dataset.consoleName;
      previousFocus = opener;
      start.disabled = false;
      status.textContent = '';
      dialog.showModal();
      start.focus();
    });

    close.addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', () => {
      stop(session ? 'Console closed.' : '');
      if (previousFocus && previousFocus.isConnected) previousFocus.focus();
      previousFocus = null;
    });
    window.addEventListener('pagehide', () => {
      stop('Console disconnected.');
      if (dialog.open) dialog.close();
    });

    start.addEventListener('click', async () => {
      if (session || !dialog.open || start.disabled) return;
      start.disabled = true;
      const current = { abort: new AbortController(), socket: null, terminal: null, observer: null, ready: false };
      session = current;
      const fail = (message) => {
        if (session === current) stop(message);
      };
      try {
        if (!path || !path.startsWith('/') || path.startsWith('//') || /[?#\\]/.test(path)) throw new Error();
        const url = new URL(path, window.location.origin);
        if (url.origin !== window.location.origin || url.pathname !== path || !csrf || !csrf.content) throw new Error();

        current.terminal = new Terminal({
          cols: 80, rows: 24, screenReaderMode: true, scrollback: 5000,
          linkHandler: { activate() {} },
        });
        current.terminal.open(target);
        // Shift+Tab is the way out, at once and to Close, not to the shell.
        current.terminal.attachCustomKeyEventHandler((event) => {
          if (event.key !== 'Tab' || !event.shiftKey) return true;
          if (event.type === 'keydown') {
            event.preventDefault();
            close.focus();
          }
          return false;
        });
        status.textContent = 'Connecting…';
        const response = await fetch(path, {
          method: 'POST',
          credentials: 'same-origin',
          redirect: 'error',
          headers: { 'X-CSRF-Token': csrf.content },
          signal: current.abort.signal,
        });
        if (session !== current) return;
        if (response.status === 409) {
          const text = (await response.text()).trim();
          if (text.length > 0 && text.length <= 200) throw new Refused(`${text.replace(/[.;]*$/, '')}.`);
        }
        if (!response.ok) throw new Error();
        const launch = await response.json();
        if (session !== current) return;
        if (typeof launch.ticket !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(launch.ticket)) throw new Error();
        url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
        const socket = new WebSocket(url.href, ['brine-console.v1', `ticket.${launch.ticket}`]);
        current.socket = socket;
        socket.binaryType = 'arraybuffer';
        const encoder = new TextEncoder();
        // A text frame is the terminal's size; binary frames are input.
        const sendSize = () => {
          if (session !== current || !current.ready || socket.readyState !== WebSocket.OPEN) return;
          try {
            socket.send(JSON.stringify({ columns: current.terminal.cols, rows: current.terminal.rows }));
          } catch {
            fail('Console disconnected.');
          }
        };
        current.terminal.onResize(sendSize);
        current.terminal.onData((data) => {
          if (session !== current || !current.ready || socket.readyState !== WebSocket.OPEN) return;
          const bytes = encoder.encode(data);
          if (socket.bufferedAmount + bytes.length > 1024 * 1024) {
            fail('Console disconnected because input could not be sent.');
            return;
          }
          try {
            for (let offset = 0; offset < bytes.length; offset += 4096) {
              socket.send(bytes.subarray(offset, offset + 4096));
            }
          } catch {
            fail('Console disconnected.');
          }
        });
        socket.onmessage = (event) => {
          if (session !== current) return;
          if (!current.ready && (event.data === 'ready' || event.data === 'ready resizable')) {
            current.ready = true;
            // Only a console that can be resized follows its box. Otherwise the
            // shell stays at 80x24, and so does the terminal.
            if (event.data === 'ready resizable') {
              target.dataset.resizable = '';
              fit(current.terminal);
              let fitting = 0;
              current.observer = new ResizeObserver(() => {
                cancelAnimationFrame(fitting);
                fitting = requestAnimationFrame(() => { if (session === current) fit(current.terminal); });
              });
              current.observer.observe(target);
              sendSize();
            }
            status.textContent = 'Console connected.';
            leave.hidden = false;
            current.terminal.focus();
            return;
          }
          if (!current.ready || !(event.data instanceof ArrayBuffer)) {
            fail('Console disconnected.');
            return;
          }
          current.terminal.write(new Uint8Array(event.data), () => followCursor(current.terminal));
        };
        socket.onerror = () => fail('Console connection failed.');
        socket.onclose = (event) => {
          // 1008 is the agent or Brine refusing, with its own short reason.
          const reason = event.code === 1008 && typeof event.reason === 'string' ? event.reason.trim() : '';
          fail(reason && reason.length <= 120 ? `${reason.replace(/[.;]*$/, '')}.` : 'Console disconnected.');
        };
      } catch (error) {
        fail(error instanceof Refused ? error.message : 'Console connection failed.');
      }
    });
  }
}

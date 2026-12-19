import { Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';

const opener = document.querySelector('[data-console-open]');
const dialog = document.querySelector('dialog[data-console-dialog]');

if (opener && dialog) {
  const start = dialog.querySelector('[data-console-start]');
  const close = dialog.querySelector('[data-console-close]');
  const status = dialog.querySelector('[data-console-status]');
  const target = dialog.querySelector('[data-console-terminal]');
  const csrf = document.querySelector('meta[name="csrf-token"]');
  const warning = 'Commands may continue running after disconnect.';
  // A refusal whose text is the server's own, safe to show as it is.
  class Refused extends Error {}
  let session = null;
  let previousFocus = null;

  if (start && close && status && target) {
    // The shell is fixed at 80 columns (the console has no resize message), so in
    // a box narrower than that the box scrolls sideways. Keep the cursor in view
    // so what is typed, and the start of each line, are never off to one side.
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
      const old = session;
      session = null;
      if (old) {
        old.abort.abort();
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
      if (message) status.textContent = `${message} ${warning}`;
    }

    opener.addEventListener('click', () => {
      if (dialog.open) return;
      previousFocus = document.activeElement;
      start.disabled = false;
      status.textContent = `Start a console only if you intend to run commands. ${warning}`;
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
      const current = { abort: new AbortController(), socket: null, terminal: null, ready: false };
      session = current;
      const fail = (message) => {
        if (session === current) stop(message);
      };
      try {
        const path = dialog.dataset.consoleUrl;
        if (!path || !path.startsWith('/') || path.startsWith('//') || /[?#\\]/.test(path)) throw new Error();
        const url = new URL(path, window.location.origin);
        if (url.origin !== window.location.origin || url.pathname !== path || !csrf || !csrf.content) throw new Error();

        current.terminal = new Terminal({
          cols: 80, rows: 24, screenReaderMode: true, scrollback: 500,
          linkHandler: { activate() {} },
        });
        current.terminal.open(target);
        status.textContent = `Connecting. ${warning}`;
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
        current.terminal.onData((data) => {
          if (session !== current || !current.ready || socket.readyState !== WebSocket.OPEN) return;
          const bytes = encoder.encode(data);
          if (socket.bufferedAmount + bytes.length > 65536) {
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
          if (!current.ready && event.data === 'ready') {
            current.ready = true;
            status.textContent = `Console connected. ${warning}`;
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

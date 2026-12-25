// How logs are shown, kept in this browser: the Logs settings page and the switches of the log viewer
// (static/log-viewer.js) read and write the same preferences.
(() => {
  const key = 'brine-logs';
  const choices = { tail: ['100', '500', '1000'], times: ['local', 'utc', 'none'], wrap: [true, false], view: ['all', 'single'] };
  const defaults = { tail: '100', times: 'local', wrap: true, view: 'all' };
  function read() {
    let saved = {};
    try { saved = JSON.parse(localStorage.getItem(key)) || {}; } catch (_) { /* defaults */ }
    const out = {};
    for (const [name, allowed] of Object.entries(choices)) out[name] = allowed.includes(saved[name]) ? saved[name] : defaults[name];
    return out;
  }
  // False when the browser keeps nothing.
  function write(change) {
    try {
      if (change) localStorage.setItem(key, JSON.stringify({ ...read(), ...change }));
      else localStorage.removeItem(key);
      return true;
    } catch (_) { return false; }
  }
  window.brineLogPrefs = { read, write };

  const form = document.getElementById('log-settings');
  if (!form) return;
  const control = name => form.querySelector(`[name="${name}"]`);
  function fill() {
    const prefs = read();
    for (const name of Object.keys(choices)) {
      if (name === 'wrap') control(name).checked = prefs.wrap;
      else control(name).value = prefs[name];
    }
  }
  const said = ok => { document.getElementById('log-settings-feedback').textContent = ok ? 'Saved in this browser.' : 'This browser did not keep the preference.'; };
  form.addEventListener('change', event => {
    const input = event.target;
    said(write({ [input.name]: input.name === 'wrap' ? input.checked : input.value }));
  });
  form.addEventListener('submit', event => event.preventDefault());
  form.querySelector('[data-reset]').addEventListener('click', () => { said(write(null)); fill(); });
  window.addEventListener('storage', fill);
  fill();
})();

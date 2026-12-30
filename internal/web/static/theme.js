// Apply browser-local preferences before paint. CSS owns the visuals; this file
// chooses named scopes and notifies editors without replacing their content.
(function () {
  const media = window.matchMedia('(prefers-color-scheme: dark)');
  const themes = ['system', 'light', 'dark'];
  const accents = ['sage', 'glacier', 'lilac', 'sand', 'rose', 'graphite'];
  const densities = ['comfortable', 'compact'];
  const keys = ['theme', 'brine-accent', 'brine-density'];
  let storageAvailable = true;

  function stored(key) {
    try { return localStorage.getItem(key); }
    catch (_) { storageAvailable = false; return null; }
  }
  function save(key, value) {
    try {
      if (value === null) localStorage.removeItem(key);
      else localStorage.setItem(key, value);
    } catch (_) { storageAvailable = false; }
  }
  function readPreferences() {
    let theme = stored('theme');
    if (theme === 'night') theme = 'dark'; // migrate existing preferences
    if (theme === 'corporate') theme = 'light';
    const accent = stored('brine-accent');
    const density = stored('brine-density');
    return {
      theme: themes.includes(theme) ? theme : 'system',
      accent: accents.includes(accent) ? accent : 'sage',
      density: densities.includes(density) ? density : 'comfortable',
    };
  }
  // Keep working in this tab even if browser storage is disabled or full.
  let preferences = readPreferences();

  // The status bar above a home screen app takes the colour of what is under it, known once the stylesheet is in.
  function colorBar() {
    const meta = document.querySelector('meta[name="theme-color"]');
    if (meta) meta.content = getComputedStyle(document.documentElement).getPropertyValue(meta.dataset.from).trim();
  }
  window.addEventListener('load', colorBar);
  // A page names the icons in sage. Those of another accent lie beside them.
  function colorIcons() {
    document.querySelectorAll('link[rel="icon"], link[rel="apple-touch-icon"], link[rel="manifest"]').forEach(link => {
      const sage = link.dataset.sage ||= link.getAttribute('href');
      const href = preferences.accent === 'sage' ? sage : sage.replace(/\?.*/, '').replace(/phone\/(sage|app)/, 'phone/' + preferences.accent);
      if (link.getAttribute('href') !== href) link.setAttribute('href', href);
    });
  }

  function apply() {
    const dark = preferences.theme === 'dark' || (preferences.theme === 'system' && media.matches);
    const root = document.documentElement;
    root.dataset.theme = dark ? 'dark' : 'light';
    root.dataset.accent = preferences.accent;
    root.dataset.density = preferences.density;
    root.style.colorScheme = dark ? 'dark' : 'light';
    colorBar();
    colorIcons();

    document.querySelectorAll('[data-pref]').forEach(button => {
      const [property, value] = button.dataset.pref.split(':');
      button.setAttribute('aria-pressed', String(preferences[property] === value));
    });
    document.querySelectorAll('input[name="brine-accent"]').forEach(input => {
      input.checked = input.value === preferences.accent;
    });
    document.querySelectorAll('[data-theme-toggle]').forEach(input => { input.checked = dark; });
    const warning = document.getElementById('preference-storage-warning');
    if (warning) warning.hidden = storageAvailable;
    window.dispatchEvent(new CustomEvent('brine:theme', {
      detail: { dark, preference: preferences.theme, accent: preferences.accent, density: preferences.density },
    }));
  }
  function feedback(message) {
    const status = document.getElementById('preference-feedback');
    if (status) status.textContent = message + (storageAvailable ? ' Saved for this browser.' : ' Applied in this tab only.');
  }
  function update(property, key, value, choices, message) {
    if (!choices.includes(value)) return;
    preferences[property] = value;
    save(key, value);
    apply();
    feedback(message);
  }

  window.setBrineTheme = choice => update('theme', 'theme', choice, themes, 'Color scheme updated.');
  window.setBrineAccent = choice => update('accent', 'brine-accent', choice, accents, 'Accent color updated.');
  window.setBrineDensity = choice => update('density', 'brine-density', choice, densities, 'Table spacing updated.');
  window.resetBrinePreferences = () => {
    keys.forEach(key => save(key, null));
    preferences = { theme: 'system', accent: 'sage', density: 'comfortable' };
    apply();
    feedback('Appearance reset to System, Sage and Comfortable.');
  };

  document.addEventListener('change', event => {
    const target = event.target;
    if (target.matches('input[name="brine-accent"]')) window.setBrineAccent(target.value);
    if (target.matches('[data-theme-toggle]')) window.setBrineTheme(target.checked ? 'dark' : 'light');
  });
  document.addEventListener('click', event => {
    if (event.target.closest('[data-reset-appearance]')) window.resetBrinePreferences();
    const choice = event.target.closest('button[data-pref]');
    if (!choice) return;
    const [property, value] = choice.dataset.pref.split(':');
    if (property === 'theme') window.setBrineTheme(value);
    else if (property === 'density') window.setBrineDensity(value);
  });
  media.addEventListener('change', () => {
    if (preferences.theme === 'system') apply();
  });
  window.addEventListener('storage', event => {
    if (!keys.includes(event.key) && event.key !== null) return;
    // Session-storage events from frames are not appearance preferences.
    if (event.storageArea) {
      try { if (event.storageArea !== localStorage) return; }
      catch (_) { return; }
    }
    preferences = readPreferences();
    apply();
  });
  // Alert e-mail looks as this browser does when a destination is saved.
  document.addEventListener('htmx:configRequest', event => {
    if (!event.detail.path.startsWith('/settings/alerts')) return;
    event.detail.parameters.look_theme = preferences.theme;
    event.detail.parameters.look_accent = preferences.accent;
  });
  apply();
  document.addEventListener('DOMContentLoaded', apply);
})();

// An address such as localhost:5000 is another registry on each host, so a login
// for it is not offered to all of them. The server refuses it too.
(() => {
  const address = document.getElementById('reg-registry');
  if (!address) return;
  const all = document.querySelector('[data-reg-all]');
  const note = document.querySelector('[data-reg-own]');
  const box = all.querySelector('input');
  const own = (value) => {
    const name = value.trim().toLowerCase().replace(/:\d+$/, '');
    return name !== '' && (!/[.:]/.test(name) || /^127\.|^0\.0\.0\.0$|\.localhost$|^\[::1?\]$/.test(name));
  };
  const show = () => {
    const only = own(address.value);
    if (only === all.hidden) return;
    all.hidden = only;
    note.hidden = !only;
    box.checked = !only;
  };
  // Not while typing: "ghcr" is on its way to "ghcr.io".
  address.addEventListener('change', show);
  show();
})();

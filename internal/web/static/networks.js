// The dialog that makes a network, on the Networks page and on a Plan that
// misses one.
(() => {
  const slot = document.getElementById('network-dialog-slot');
  if (!slot) return;
  // Settled, so htmx has taken the form over before anyone can send it.
  slot.addEventListener('htmx:afterSettle', event => {
    if (event.target !== slot) return;
    const dialog = slot.querySelector('dialog');
    dialog.addEventListener('close', () => slot.replaceChildren());
    dialog.querySelector('[data-network-close]').addEventListener('click', () => dialog.close());
    dialog.showModal();
  });
  slot.addEventListener('brine-network-made', () => {
    const dialog = slot.querySelector('dialog');
    const again = dialog.hasAttribute('data-replan-after');
    dialog.close();
    if (again) document.querySelector('[data-network-replan]')?.click();
    else location.reload();
  });
})();

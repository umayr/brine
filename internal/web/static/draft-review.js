// A draft can be accepted once its page shows what checking it found, or says
// that nothing is known. The server asks for the same.
(() => {
  const findings = document.getElementById('draft-findings');
  const form = document.getElementById('draft-accept');
  if (!findings || !form) return;
  const accept = document.querySelector('button[form="draft-accept"]');

  function shown(digest) {
    const field = document.createElement('input');
    field.type = 'hidden';
    field.name = 'reviewed';
    field.value = digest;
    form.append(field);
    accept.disabled = false;
  }
  // The answer names the draft it is about, or none when that is another by now.
  findings.addEventListener('htmx:afterSwap', () => {
    const about = findings.querySelector('[data-reviewed]')?.dataset.reviewed;
    if (about === findings.dataset.digest) shown(about);
  });
  for (const [event, why] of [
    ['htmx:sendError', 'Brine did not answer'],
    ['htmx:timeout', 'The check took too long'],
    ['htmx:responseError', 'The check failed'],
  ]) {
    findings.addEventListener(event, () => {
      findings.textContent = `${why}, so nothing is known about this draft. Reload to ask again.`;
      shown(findings.dataset.digest);
    });
  }
})();

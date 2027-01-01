// A draft can be accepted once its page shows what checking it found, or says
// that nothing is known. The server asks for the same.
(() => {
  const findings = document.getElementById('draft-findings');
  const form = document.getElementById('draft-accept');
  if (!findings || !form) return;
  const accept = document.querySelector('button[form="draft-accept"]');
  const line = document.getElementById('draft-accept-check');

  // unchecked is why there was no good check, or empty.
  function shown(digest, unchecked) {
    const field = document.createElement('input');
    field.type = 'hidden';
    field.name = 'reviewed';
    field.value = digest;
    form.append(field);
    accept.textContent = unchecked ? 'Accept without a check' : 'Accept';
    line.textContent = unchecked ? `Not checked: ${unchecked}.` : 'The check found the stack file valid.';
    accept.disabled = false;
  }
  // The answer names the draft it is about, or none when that is another by now.
  findings.addEventListener('htmx:afterSwap', () => {
    const about = findings.querySelector('[data-reviewed]');
    if (about?.dataset.reviewed === findings.dataset.digest) shown(about.dataset.reviewed, about.dataset.unchecked);
    else line.textContent = `This is not the ${findings.dataset.word} any more. Reload to see it.`;
  });
  for (const [event, why] of [
    ['htmx:sendError', 'Brine did not answer'],
    ['htmx:timeout', 'the check took too long'],
    ['htmx:responseError', 'the check failed'],
  ]) {
    findings.addEventListener(event, () => {
      findings.textContent = `Nothing is known about what this ${findings.dataset.word} does. Reload to ask again.`;
      shown(findings.dataset.digest, why);
    });
  }
})();

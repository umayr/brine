// Brine does not always know the address people open it at; the browser does.
for (const code of document.querySelectorAll('[data-agent-origin]')) {
  const guess = code.dataset.agentOrigin;
  if (!guess || guess === location.origin) continue;
  code.textContent = code.textContent.replace(guess, location.origin);
  const copy = code.nextElementSibling;
  if (copy?.dataset.copy) copy.dataset.copy = copy.dataset.copy.replace(guess, location.origin);
}

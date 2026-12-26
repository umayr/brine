// The small pieces of page that the editor makes around itself.
export function element(tag, className, text) {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text !== undefined) el.textContent = text;
  return el;
}

export function button(className, text, press) {
  const el = element('button', className, text);
  el.type = 'button';
  if (press) el.addEventListener('click', press);
  return el;
}

// Words that open the part with that id, as ui/opens writes them.
let parts = 0;
export const partId = () => `ed-part-${++parts}`;
export function opens(id, text) {
  const el = button('ui-opens');
  el.setAttribute('aria-expanded', 'false');
  el.setAttribute('aria-controls', id);
  el.append(element('span', '', text));
  return el;
}

// A line under the editor, empty until it is told words. With a why they are a
// notice of what is not known, where act is the one button that helps. Words
// that say all is well are only for screen readers.
export function sayLine(host, name) {
  const line = host.appendChild(element('div', `ed-say ${name}`));
  line.setAttribute('role', 'status');
  let said = '';
  return (words, { why = '', well = false, act } = {}) => {
    const next = `${words}\n${why}`;
    // Written only when it changes, so that it is read out once.
    if (next === said && !act) return;
    said = next;
    line.classList.toggle('sr-only', well);
    if (!why) {
      line.textContent = words;
      return;
    }
    const { box, text } = window.BrineUI.alert(document, 'unknown', '', why);
    text.textContent = words;
    if (act) {
      const actions = element('div', 'ui-alert-actions');
      actions.append(act);
      box.append(actions);
    }
    line.replaceChildren(box);
  };
}

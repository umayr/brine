// Colours the read-only files of a stack's page: Pkl with the editor's own
// tokenizer, the other formats with CodeMirror's modes, loaded when one is shown.
import { formatOf, tooLarge } from '../editor/formats.js';
import { Line } from '../editor/line.js';
import { pklParser } from '../editor/parser.js';

// One span per line so the code block can number lines and mark a diagnostic line.
// Without a mode the lines are left as they are.
function draw(code, lines, mode) {
  const state = mode?.startState?.(2) ?? {};
  code.replaceChildren(...lines.map(text => {
    const line = document.createElement('span');
    line.className = 'ui-code-line';
    if (!mode) line.textContent = text;
    else if (!text) mode.blankLine?.(state, 2);
    else {
      const stream = new Line(text);
      // A mode may take no text while it changes its state, but not for ever.
      for (let stuck = 0; !stream.eol() && stuck < 10;) {
        const from = stream.start = stream.pos;
        const type = mode.token(stream, state);
        if (stream.pos === from) { stuck++; continue; }
        stuck = 0;
        const part = text.slice(from, stream.pos);
        if (!type) { line.append(part); continue; }
        const span = line.appendChild(document.createElement('span'));
        span.className = 'tok-' + type;
        span.textContent = part;
      }
      if (!stream.eol()) line.append(text.slice(stream.pos));
    }
    if (!text) line.textContent = ' ';
    return line;
  }));
}

function highlightSource() {
  const from = document.querySelector('[data-modes]')?.dataset.modes;
  for (const panel of document.querySelectorAll('pre.pk-panel')) {
    const code = panel.querySelector(':scope > code');
    const source = code.textContent;
    const format = tooLarge(source) ? '' : formatOf(panel.dataset.file);
    const lines = source.replace(/\n$/, '').split('\n');
    if (format === 'pkl') { draw(code, lines, pklParser); continue; }
    draw(code, lines);
    if (!format || !from) continue;
    // Where the modes cannot be loaded the file stays readable, without colour.
    import(from).then(({ MODES }) => draw(code, lines, MODES[format])).catch(() => {});
  }
}
window.highlightSource = highlightSource;
highlightSource();

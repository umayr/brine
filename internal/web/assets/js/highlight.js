// Colours the read-only Pkl of a stack's page with the editor's own tokenizer.
import { pklParser } from '../editor/parser.js';

// The part of CodeMirror's StringStream that the tokenizer uses.
class Line {
  constructor(text) { this.text = text; this.pos = 0; }
  eol() { return this.pos >= this.text.length; }
  next() { return this.text[this.pos++]; }
  skipToEnd() { this.pos = this.text.length; }
  match(pattern) {
    const rest = this.text.slice(this.pos);
    const found = typeof pattern === 'string' ? rest.startsWith(pattern) && [pattern] : rest.match(pattern);
    if (!found || found.index > 0) return null;
    this.pos += found[0].length;
    return found;
  }
  eatSpace() { return this.match(/^\s+/) !== null; }
}

// One span per line so the code block can number lines and mark a diagnostic line.
function highlightSource() {
  for (const code of document.querySelectorAll('pre.pk-panel > code')) {
    const state = pklParser.startState();
    code.replaceChildren(...code.textContent.replace(/\n$/, '').split('\n').map(text => {
      const line = document.createElement('span');
      line.className = 'ui-code-line';
      const stream = new Line(text);
      while (!stream.eol()) {
        const from = stream.pos;
        const type = pklParser.token(stream, state);
        const part = text.slice(from, stream.pos);
        if (!type) { line.append(part); continue; }
        const span = line.appendChild(document.createElement('span'));
        span.className = 'tok-' + type;
        span.textContent = part;
      }
      if (!text) line.textContent = ' ';
      return line;
    }));
  }
}
window.highlightSource = highlightSource;
highlightSource();

// The part of CodeMirror's StringStream that the Pkl tokenizer and the modes of
// modes.js use, so that the Compose tab colours a file without loading
// CodeMirror. tests/editor-formats.test.mjs holds it to the same tokens.
export class Line {
  constructor(string, tabSize = 2, indentUnit = 2) {
    Object.assign(this, { string, tabSize, indentUnit, pos: 0, start: 0 });
  }
  eol() { return this.pos >= this.string.length; }
  sol() { return this.pos === 0; }
  peek() { return this.string[this.pos]; }
  next() { if (!this.eol()) return this.string[this.pos++]; }
  eat(wanted) {
    const c = this.string[this.pos];
    if (c === undefined) return;
    if (typeof wanted === 'string' ? c !== wanted : !(wanted instanceof RegExp ? wanted.test(c) : wanted(c))) return;
    this.pos++;
    return c;
  }
  eatWhile(wanted) {
    const from = this.pos;
    while (this.eat(wanted)) { /* on to the next */ }
    return this.pos > from;
  }
  eatSpace() { return this.eatWhile(/[\s\u00a0]/); }
  skipTo(c) {
    const found = this.string.indexOf(c, this.pos);
    if (found < 0) return false;
    this.pos = found;
    return true;
  }
  skipToEnd() { this.pos = this.string.length; }
  backUp(count) { this.pos -= count; }
  match(pattern, consume, caseInsensitive) {
    if (typeof pattern === 'string') {
      const cased = text => caseInsensitive ? text.toLowerCase() : text;
      if (cased(this.string.slice(this.pos, this.pos + pattern.length)) !== cased(pattern)) return null;
      if (consume !== false) this.pos += pattern.length;
      return true;
    }
    const found = this.string.slice(this.pos).match(pattern);
    if (found && found.index > 0) return null;
    if (found && consume !== false) this.pos += found[0].length;
    return found;
  }
  current() { return this.string.slice(this.start, this.pos); }
  // Columns count a tab up to the next stop.
  columnAt(end) {
    let column = 0;
    for (let i = 0; i < end; i++) column += this.string[i] === '\t' ? this.tabSize - (column % this.tabSize) : 1;
    return column;
  }
  column() { return this.columnAt(this.start); }
  indentation() {
    const at = this.string.search(/[^\s\u00a0]/);
    return this.columnAt(at < 0 ? this.string.length : at);
  }
}

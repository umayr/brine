// The part of Pkl a stack is written in: braces, names, strings and comments.
// It never fails: half-typed text still gives an answer, and what it cannot
// follow is marked, so that nothing is said about it.

const UNIT = /^(ns|us|ms|s|min|h|d|b|kb|kib|mb|mib|gb|gib|tb|tib)$/;
const NUMBER = /(?:0x[0-9a-fA-F_]+|0b[01_]+|0o[0-7_]+|\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d+)?)(?:\.([A-Za-z]+))?/y;
const WORD = /[A-Za-z_$][\w$]*/y;
const OPENER = /(#*)("""|")/y;

const at = (re, text, i) => { re.lastIndex = i; return re.exec(text); };

// The end of the string that opens at i, past any interpolation in it.
function string(text, i, hashes, quote) {
  const end = quote + hashes, escape = '\\' + hashes, multi = quote === '"""';
  let j = i + hashes.length + quote.length;
  while (j < text.length) {
    if (text.startsWith(escape, j)) {
      j += escape.length;
      if (text[j] !== '(') { j++; continue; }
      // Code inside a string: skip to its closing bracket, over strings in it.
      let depth = 0;
      while (j < text.length && (multi || text[j] !== '\n')) {
        const s = at(OPENER, text, j);
        if (s) { j = string(text, j, s[1], s[2]).to; continue; }
        if (text[j] === '(') depth++;
        else if (text[j] === ')' && --depth === 0) { j++; break; }
        j++;
      }
      continue;
    }
    if (text.startsWith(end, j)) return { to: j + end.length, closed: true };
    if (!multi && text[j] === '\n') break;
    j++;
  }
  return { to: Math.min(j, text.length), closed: false };
}

export function tokens(text) {
  const out = [];
  let i = 0, lineStart = 0;
  const n = text.length;
  const push = (t, from, to, extra) => { out.push({ t, from, to, v: text.slice(from, to), col: from - lineStart, ...extra }); };
  while (i < n) {
    const c = text[i];
    if (c === '\n') { push('nl', i, i + 1); lineStart = ++i; continue; }
    if (c === ' ' || c === '\t' || c === '\r') { i++; continue; }
    if (c === '/' && text[i + 1] === '/') { let j = text.indexOf('\n', i); if (j < 0) j = n; push('comment', i, j); i = j; continue; }
    if (c === '/' && text[i + 1] === '*') { let j = text.indexOf('*/', i + 2); const closed = j >= 0; j = closed ? j + 2 : n; push('comment', i, j, { closed }); i = j; continue; }
    if (c === '"' || c === '#') {
      const s = at(OPENER, text, i);
      if (s) {
        const { to, closed } = string(text, i, s[1], s[2]);
        const value = text.slice(i + s[0].length, closed ? to - s[0].length : to);
        push('str', i, to, { closed, value, computed: value.includes('\\' + s[1] + '(') });
        for (let k = text.indexOf('\n', i); k >= 0 && k < to; k = text.indexOf('\n', k + 1)) lineStart = k + 1;
        i = to; continue;
      }
    }
    const m = c >= '0' && c <= '9' ? at(NUMBER, text, i) : null;
    if (m) {
      // 5.plus(1) is a number and then a method, not a unit.
      const unit = m[1] && UNIT.test(m[1]) ? m[1] : undefined;
      const to = i + m[0].length - (m[1] && !unit ? m[1].length + 1 : 0);
      push('num', i, to, { unit }); i = to; continue;
    }
    const w = at(WORD, text, i);
    if (w) { push('id', i, i + w[0].length); i += w[0].length; continue; }
    push('punct', i, i + 1); i++;
  }
  return out;
}

const GENERATOR = new Set(['for', 'when', 'else']);
const CONTINUES = new Set(['.', '|', '?', '+', '&', '*', '/', '-', '=']);

export function scan(text) {
  const toks = tokens(text);
  const root = { kind: 'module', from: 0, to: text.length, set: new Map(), items: [], parent: null, indent: -1, partial: false };
  const blocks = [root];
  let top = root, head = [], generated = false, parens = 0;
  let opens = 0, closes = 0, round = 0;
  for (const t of toks) {
    if (t.t !== 'punct') continue;
    if (t.v === '{') opens++; else if (t.v === '}') closes++;
    else if (t.v === '(') round++; else if (t.v === ')') round--;
  }
  const unbalanced = opens !== closes;

  const flush = () => {
    if (!head.length) return;
    const h = head; head = [];
    if (h[0].v === '.' && h[1]?.v === '.' && h[2]?.v === '.') { top.spread = generated = true; return; }
    const eq = h.findIndex(t => t.v === '=');
    if (h[0].v === '[' && h[1]?.t === 'str') top.set.set(h[1].value, { keyTok: h[1], value: eq > 0 ? h.slice(eq + 1) : [], block: null });
    else if (h[0].t === 'id' && eq > 0 && (eq === 1 || h[1].v === ':')) top.set.set(h[0].v, { keyTok: h[0], value: h.slice(eq + 1), block: null });
    else if (h[0].t === 'id' && h[1]?.t === 'id' && eq === 2) top.items.push({ value: h }); // local x = …
    else top.items.push({ value: h });
  };

  const open = brace => {
    const h = head; head = [];
    const block = { kind: 'element', name: null, type: null, module: null, from: brace.from, to: text.length, set: new Map(), items: [], parent: top, indent: h.length ? h[0].lineCol : brace.lineCol, head: h };
    const made = h.findIndex(t => t.v === 'new');
    if (made >= 0 && h[made + 1]?.t === 'id') {
      let k = made + 1;
      while (h[k + 1]?.v === '.' && h[k + 2]?.t === 'id') { block.module = h[k].v; k += 2; }
      block.type = h[k].v;
    }
    const last = h[h.length - 1];
    // Whether the block starts empty. One that amends something else may get
    // what it seems to lack from there.
    let fresh = made >= 0 || h.length === 0;
    if (h[0]?.v === '[' && h[1]?.t === 'str') {
      block.kind = 'entry'; block.name = h[1].value;
      top.set.set(block.name, { keyTok: h[1], value: [], block });
      fresh ||= last?.v === ']';
    } else if (h.some(t => t.t === 'id' && GENERATOR.has(t.v))) {
      block.kind = 'same'; generated = true; top.spread = true;
    } else if (h[0]?.t === 'id' && !['new', 'local', 'function', 'const', 'hidden'].includes(h[0].v)) {
      block.kind = 'prop'; block.name = h[0].v;
      top.set.set(block.name, { keyTok: h[0], value: [], block });
      fresh ||= h.length === 1;
    } else {
      top.items.push({ block, value: h });
    }
    block.partial = !fresh || (made < 0 && top.partial);
    if (block.name === 'default') top.blocksDefault = true;
    block.parens = parens; parens = 0;
    blocks.push(block);
    top = block;
  };

  let lineCol = 0, fresh = true;
  for (let i = 0; i < toks.length; i++) {
    const tok = toks[i];
    if (tok.t === 'comment') continue;
    if (tok.t === 'nl') {
      const last = head[head.length - 1];
      if (head.length && last.v !== '=' && last.v !== 'new' && !(parens > 0 && !round)) {
        let k = i + 1;
        while (toks[k] && (toks[k].t === 'nl' || toks[k].t === 'comment')) k++;
        if (!toks[k] || !CONTINUES.has(toks[k].v) || toks[k + 1]?.v === '.') flush();
      }
      fresh = true; continue;
    }
    if (fresh) {
      lineCol = tok.col; fresh = false;
      // A block whose closing brace is missing ends where the indentation does.
      while (unbalanced && top.parent && tok.v !== '}' && tok.col <= top.indent) { flush(); top.to = tok.from; parens = top.parens; top = top.parent; }
    }
    tok.lineCol = lineCol;
    if (tok.v === '{') open(tok);
    else if (tok.v === '}') { flush(); if (top.parent) { top.to = tok.to; top.closed = true; parens = top.parens; top = top.parent; } }
    else if (tok.v === ';' && parens <= 0) flush();
    else {
      if (tok.v === '(') parens++; else if (tok.v === ')') parens--;
      head.push(tok);
    }
  }
  flush();
  return { tokens: toks, blocks, root, unbalanced, generated };
}

// The innermost block around a position.
export function blockAt(info, pos) {
  let best = info.root;
  for (const b of info.blocks) if (b.parent && b.from < pos && (b.closed ? pos < b.to : pos <= b.to) && b.from >= best.from) best = b;
  return best;
}

// The token a position is inside, for strings and comments.
export function tokenAt(info, pos) {
  let low = 0, high = info.tokens.length - 1;
  while (low <= high) {
    const mid = (low + high) >> 1, t = info.tokens[mid];
    if (t.to < pos) low = mid + 1;
    else if (t.from >= pos) high = mid - 1;
    else return t;
  }
  return null;
}

const cache = new WeakMap();
// One reading for each version of a document, shared by all that ask.
export function read(doc) {
  let info = cache.get(doc);
  if (!info) cache.set(doc, info = scan(doc.toString()));
  return info;
}

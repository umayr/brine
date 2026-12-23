// Highlighting, indentation and folding for Pkl.
import { foldService, HighlightStyle, indentOnInput, StreamLanguage, syntaxHighlighting } from '@codemirror/language';
import { tags } from '@lezer/highlight';
import { read } from './scan.js';

const KEYWORDS = /^(?:abstract|amends|as|class|const|else|extends|external|fixed|for|function|hidden|if|import|in|is|let|local|module|new|open|out|outer|read|super|this|throw|trace|typealias|when)\b/;

function stringRest(stream, state) {
  const { end, escape } = state.string;
  while (!stream.eol()) {
    if (stream.match(end)) { state.string = null; return 'string'; }
    if (stream.match(escape)) { stream.next(); continue; }
    stream.next();
  }
  // A string of one line that is not closed ends with its line.
  if (!end.startsWith('"""')) state.string = null;
  return 'string';
}

export const pklParser = {
  name: 'pkl',
  startState: () => ({ comment: false, string: null, depth: 0 }),
  token(stream, state) {
    if (state.comment) {
      if (stream.match(/^.*?\*\//)) state.comment = false; else stream.skipToEnd();
      return 'comment';
    }
    if (state.string) return stringRest(stream, state);
    if (stream.eatSpace()) return null;
    if (stream.match('//')) { stream.skipToEnd(); return 'comment'; }
    if (stream.match('/*')) { state.comment = true; return 'comment'; }
    const quote = stream.match(/^(#*)("""|")/);
    if (quote) {
      state.string = { end: quote[2] + quote[1], escape: '\\' + quote[1] };
      return stringRest(stream, state);
    }
    if (stream.match(/^@[A-Za-z_]\w*/)) return 'meta';
    if (stream.match(/^\d[\d_]*(?:\.\d+)?(?:\.(?:ns|us|ms|s|min|h|d|b|kb|kib|mb|mib|gb|gib|tb|tib)\b)?/) || stream.match(/^0[xbo][\da-fA-F_]+/)) return 'number';
    if (stream.match(KEYWORDS)) return 'keyword';
    if (stream.match(/^(?:true|false|null)\b/)) return 'bool';
    if (stream.match(/^[A-Z]\w*/)) return 'typeName';
    if (stream.match(/^[A-Za-z_$][\w$]*/)) return 'variableName';
    const c = stream.next();
    if (c === '{' || c === '(' || c === '[') { state.depth++; return 'punctuation'; }
    if (c === '}' || c === ')' || c === ']') { state.depth = Math.max(0, state.depth - 1); return 'punctuation'; }
    if ('=+-*/<>!?|&.'.includes(c)) return 'operator';
    return 'punctuation';
  },
  indent(state, textAfter, context) {
    if (state.comment || state.string) return null;
    return Math.max(0, state.depth - (/^[}\])]/.test(textAfter) ? 1 : 0)) * context.unit;
  },
  languageData: {
    commentTokens: { line: '//', block: { open: '/*', close: '*/' } },
    closeBrackets: { brackets: ['(', '[', '{', '"'] },
    indentOnInput: /^\s*[}\])]$/,
  },
};

export const pklLanguage = StreamLanguage.define(pklParser);

const colours = HighlightStyle.define([
  { tag: tags.comment, color: 'var(--code-comment)' },
  { tag: [tags.keyword, tags.operator], color: 'var(--code-keyword)' },
  { tag: tags.string, color: 'var(--code-string)' },
  { tag: [tags.number, tags.bool], color: 'var(--code-number)' },
  { tag: tags.typeName, color: 'var(--code-type)' },
  { tag: tags.meta, color: 'var(--code-annotation)' },
  { tag: tags.punctuation, color: 'var(--code-punctuation)' },
]);

// A line that opens a block folds up to the brace that closes it.
const folding = foldService.of((state, from, to) => {
  const info = read(state.doc);
  const block = info.blocks.find(b => b.from >= from && b.from < to && b.closed && b.to > to);
  return block ? { from: block.from + 1, to: block.to - 1 } : null;
});

export const pkl = () => [pklLanguage, syntaxHighlighting(colours), folding, indentOnInput()];

// Highlighting, indentation and folding for Pkl.
import { foldService, HighlightStyle, indentOnInput, StreamLanguage, syntaxHighlighting } from '@codemirror/language';
import { tags } from '@lezer/highlight';
import { read } from './scan.js';
import { pklParser } from './parser.js';

export const pklLanguage = StreamLanguage.define(pklParser);

export const colours = HighlightStyle.define([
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

// How CodeMirror's own tooltips and list look. They are set here, not in the
// stylesheet: CodeMirror's styles would win over a layered one.
import { EditorView } from '@codemirror/view';

const ellipsis = { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' };
const small = { fontSize: 'var(--font-size-xs)', color: 'var(--text-muted)' };

export const listLook = EditorView.theme({
  '.cm-tooltip': {
    overflow: 'hidden',
    border: 'var(--border-width) solid var(--line-strong)',
    borderRadius: 'var(--radius-panel)',
    backgroundColor: 'var(--editor-bg)',
    color: 'var(--editor-text)',
    boxShadow: 'var(--shadow-menu)',
  },
  '.cm-tooltip.cm-tooltip-autocomplete > ul': { width: 'min(28rem, calc(100vw - 2rem))', minWidth: '0', maxWidth: 'none', maxHeight: '17rem', padding: 'var(--space-1)', fontFamily: 'var(--font-family-code)' },
  '.cm-tooltip.cm-tooltip-autocomplete > ul > li': { display: 'grid', gridTemplateColumns: 'minmax(0, 1fr) fit-content(45%)', columnGap: 'var(--space-3)', padding: 'var(--space-1) var(--space-2)', borderRadius: 'var(--radius-control)', lineHeight: '1.35' },
  // A plain background and an accent name; no bar at the side.
  '.cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected]': { backgroundColor: 'var(--surface-raised)', color: 'var(--text-default)' },
  '.cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected] .cm-completionLabel': { color: 'var(--accent)' },
  '.cm-completionLabel': ellipsis,
  '.cm-completionMatchedText': { fontWeight: 'var(--font-weight-semibold)', textDecoration: 'none' },
  '.cm-completionDetail': { ...ellipsis, ...small, gridColumn: '2', gridRow: '1', margin: '0', fontStyle: 'normal', textAlign: 'right' },
  '.ed-opt-help': { ...small, gridColumn: '1 / -1', fontFamily: 'var(--font-family)', whiteSpace: 'normal' },
  '.cm-tooltip.cm-tooltip-autocomplete > ul > completion-section': { display: 'list-item', padding: 'var(--space-1-5) var(--space-2) 0.125rem', border: '0', opacity: '1', color: 'var(--text-dim)', fontSize: 'var(--font-size-xs)', fontWeight: 'var(--font-weight-semibold)', letterSpacing: 'var(--tracking-label)', textTransform: 'uppercase' },
  // On an empty row: one line for each setting.
  '.cm-tooltip.cm-tooltip-autocomplete.ed-next > ul': { width: 'min(20rem, calc(100vw - 2rem))', maxHeight: '11.5rem' },
  '.cm-tooltip.cm-tooltip-autocomplete.ed-next .ed-opt-help, .cm-tooltip.cm-tooltip-autocomplete.ed-next > ul > completion-section': { display: 'none' },
  '.cm-snippetField': { borderRadius: 'var(--radius-sm)', backgroundColor: 'var(--editor-snippet)', outline: 'var(--border-width) solid var(--editor-selection)' },
  '@media (max-width: 40rem)': { '.cm-tooltip.cm-tooltip-autocomplete > ul': { width: 'min(22rem, calc(100vw - 2.5rem))', maxHeight: '13rem' } },
  '@media (pointer: coarse)': { '.cm-tooltip.cm-tooltip-autocomplete > ul > li': { minHeight: '2.75rem', alignContent: 'center', paddingBlock: 'var(--space-2)' } },
});

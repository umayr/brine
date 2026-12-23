import { Compartment, EditorState, RangeSet, StateEffect, StateField } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, indentLess, indentMore } from '@codemirror/commands';
import { closeBrackets, closeBracketsKeymap, completionKeymap, startCompletion } from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentUnit } from '@codemirror/language';
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search';
import {
  EditorView,
  Decoration,
  GutterMarker,
  gutter,
  ViewPlugin,
  crosshairCursor,
  drawSelection,
  dropCursor,
  highlightActiveLine,
  highlightActiveLineGutter,
  highlightSpecialChars,
  keymap,
  lineNumbers,
  rectangularSelection,
} from '@codemirror/view';
import { pkl } from './editor/language.js';
import { suggestions, suggestKey } from './editor/complete.js';
import { fragment, schemaState } from './editor/state.js';
import { help, helpPanel, toggleHelp } from './editor/help.js';

export { bindBlockMenu } from './editor/blocks.js';

// Dill validation diagnostics: 1-based line numbers shown as a line highlight
// and a gutter marker. They describe the draft that was validated, so any edit
// clears them.
const setDiagnosticLines = StateEffect.define();

const diagnosticLines = StateField.define({
  create: () => [],
  update(lines, tr) {
    for (const effect of tr.effects) if (effect.is(setDiagnosticLines)) return effect.value;
    return tr.docChanged ? [] : lines;
  },
});

class DiagnosticMarker extends GutterMarker {
  toDOM() {
    const el = document.createElement('span');
    el.className = 'cm-brine-diag-mark';
    el.textContent = '!';
    el.setAttribute('aria-hidden', 'true');
    el.title = 'Dill reported a problem on this line';
    return el;
  }
}
const diagnosticMarker = new DiagnosticMarker();

const diagnosticExtension = [
  diagnosticLines,
  EditorView.decorations.compute([diagnosticLines], state =>
    Decoration.set(state.field(diagnosticLines).map(n => Decoration.line({ class: 'cm-brine-diag-line' }).range(state.doc.line(n).from)), true)),
  gutter({
    class: 'cm-brine-diag-gutter',
    markers: view => RangeSet.of(view.state.field(diagnosticLines).map(n => diagnosticMarker.range(view.state.doc.line(n).from)), true),
  }),
];

function currentLine(view) {
  return view.state.doc.lineAt(view.state.selection.main.head).number;
}

// Replace the marked lines. Out-of-range lines are ignored.
export function setEditorDiagnostics(view, lines) {
  const max = view.state.doc.lines;
  const unique = [...new Set(lines)].filter(n => Number.isInteger(n) && n >= 1 && n <= max).sort((a, b) => a - b);
  view.dispatch({ effects: setDiagnosticLines.of(unique) });
  return unique;
}

export function jumpToEditorLine(view, line, column) {
  if (!Number.isInteger(line) || line < 1 || line > view.state.doc.lines) return false;
  const info = view.state.doc.line(line);
  const col = Number.isInteger(column) && column > 0 ? Math.min(column - 1, info.length) : 0;
  view.dispatch({ selection: { anchor: info.from + col }, effects: EditorView.scrollIntoView(info.from + col, { y: 'center' }), scrollIntoView: true });
  view.focus();
  return true;
}

// Move the caret to the next (or previous) marked line, wrapping around.
function stepDiagnostic(view, dir) {
  const lines = view.state.field(diagnosticLines);
  if (!lines.length) return false;
  const here = currentLine(view);
  const target = dir > 0 ? (lines.find(n => n > here) ?? lines[0]) : ([...lines].reverse().find(n => n < here) ?? lines[lines.length - 1]);
  return jumpToEditorLine(view, target);
}

function snippetPlugin(snippets) {
  const bodies = snippets
    .map(s => (s.body || s.apply || '').trim())
    .filter(body => body.length > 0)
    .sort((a, b) => b.length - a.length);

  return ViewPlugin.fromClass(class {
    constructor(view) {
      this.decorations = this.build(view);
    }

    update(update) {
      if (update.docChanged || update.viewportChanged) {
        this.decorations = this.build(update.view);
      }
    }

    build(view) {
      if (bodies.length === 0) return Decoration.none;

      const marks = [];
      const doc = view.state.doc.toString();
      for (const body of bodies) {
        let from = doc.indexOf(body);
        while (from !== -1) {
          marks.push(Decoration.mark({ class: 'cm-brine-snippet' }).range(from, from + body.length));
          from = doc.indexOf(body, from + body.length);
        }
      }
      return Decoration.set(marks, true);
    }
  }, {
    decorations: v => v.decorations,
  });
}

const element = (tag, className, text) => {
  const el = document.createElement(tag);
  el.className = className;
  if (text) el.textContent = text;
  return el;
};

// The keys under the editor, and on touch the buttons that stand for them.
function underBar(view) {
  const bar = element('div', 'ed-under');
  const touch = bar.appendChild(element('div', 'ed-touch'));
  const button = (label, run) => {
    const el = touch.appendChild(element('button', 'ui-button ui-button-ghost ui-button-sm', label));
    el.type = 'button';
    // The cursor stays where it is.
    el.addEventListener('pointerdown', event => event.preventDefault());
    el.addEventListener('click', () => { view.focus(); run(view); });
  };
  button('Suggest', startCompletion);
  button('Help', toggleHelp);
  const keys = bar.appendChild(element('p', 'ed-keys'));
  for (const [key, what] of [[suggestKey(), 'suggest'], ['F1', 'help']]) {
    const item = keys.appendChild(element('span', ''));
    item.append(element('kbd', 'ui-kbd', key), ' ' + what);
  }
  helpPanel(view, bar);
  view.dom.after(bar);
}

export function createBrinePklEditor(textarea, options = {}) {
  const snippets = options.snippets || [];
  const colorTheme = new Compartment();
  const minHeight = options.minHeight || 'var(--editor-min-height)';
  const theme = EditorView.theme({
    '&': {
      borderRadius: '0 0 var(--radius-control) var(--radius-control)',
      border: 'var(--border-width) solid var(--editor-border)',
      backgroundColor: 'var(--editor-bg)',
      color: 'var(--editor-text)',
      fontSize: 'var(--font-size-base)',
    },
    '&.cm-focused': { outline: 'var(--border-width) solid var(--accent)' },
    '.cm-scroller': {
      fontFamily: 'var(--font-family-code)',
      minHeight,
      maxHeight: '70vh',
      overflow: 'auto',
      lineHeight: 'var(--line-height)',
    },
    '&.cm-focused .cm-selectionBackground, .cm-selectionBackground': {
      backgroundColor: 'var(--editor-selection)',
    },
    '.cm-cursor, .cm-dropCursor': {
      borderLeftColor: 'var(--accent)',
    },
    '.cm-content': {
      minHeight,
      padding: 'var(--space-3-5) 0',
    },
    '.cm-gutters': {
      backgroundColor: 'var(--editor-bg)',
      borderRight: 'var(--border-width) solid var(--editor-border)',
      color: 'var(--editor-muted)',
    },
    '.cm-activeLine, .cm-activeLineGutter': {
      backgroundColor: 'var(--editor-active-line)',
    },
    '.cm-brine-diag-line': {
      backgroundColor: 'var(--editor-diag-line)',
      boxShadow: 'inset 0.1875rem 0 0 var(--status-err)',
    },
    '.cm-brine-diag-gutter': { width: '1rem' },
    '.cm-brine-diag-mark': {
      color: 'var(--status-err)',
      fontWeight: 'var(--font-weight-semibold)',
    },
    '.cm-brine-snippet': {
      backgroundColor: 'var(--editor-snippet)',
      outline: 'var(--border-width) solid var(--editor-selection)',
      borderRadius: 'var(--radius-sm)',
    },
  });

  const view = new EditorView({
    state: EditorState.create({
      doc: textarea.value,
      extensions: [
        EditorView.contentAttributes.of({ 'aria-label': textarea.getAttribute('aria-label') || 'Pkl source editor' }),
        lineNumbers(),
        highlightActiveLineGutter(),
        highlightSpecialChars(),
        history(),
        foldGutter(),
        drawSelection(),
        dropCursor(),
        EditorState.allowMultipleSelections.of(true),
        indentUnit.of('  '),
        EditorState.tabSize.of(2),
        bracketMatching(),
        closeBrackets(),
        rectangularSelection(),
        crosshairCursor(),
        highlightActiveLine(),
        highlightSelectionMatches(),
        diagnosticExtension,
        options.plain ? [] : [schemaState, fragment.of(!!options.fragment), help, suggestions({ variables: options.variables || [], snippets, schema: options.schema })],
        keymap.of([
          { key: 'F8', run: view => stepDiagnostic(view, 1), preventDefault: true },
          { key: 'Shift-F8', run: view => stepDiagnostic(view, -1), preventDefault: true },
          { key: 'Tab', run: indentMore },
          { key: 'Shift-Tab', run: indentLess },
          ...closeBracketsKeymap,
          ...defaultKeymap,
          ...searchKeymap,
          ...historyKeymap,
          ...foldKeymap,
        ]),
        options.plain ? [] : pkl(),
        colorTheme.of(EditorView.theme({}, { dark: document.documentElement.dataset.theme === 'dark' })),
        ViewPlugin.fromClass(class {
          constructor(view) {
            this.onTheme = event => view.dispatch({ effects: colorTheme.reconfigure(EditorView.theme({}, { dark: event.detail.dark })) });
            window.addEventListener('brine:theme', this.onTheme);
          }
          destroy() { window.removeEventListener('brine:theme', this.onTheme); }
        }),
        theme,
        EditorView.lineWrapping,
        snippetPlugin(snippets),
        EditorView.updateListener.of(update => {
          if (update.docChanged) {
            textarea.value = update.state.doc.toString();
            textarea.dispatchEvent(new Event('input', { bubbles: true }));
          }
        }),
      ],
    }),
  });
  textarea.after(view.dom);

  textarea.style.display = 'none';
  if (!options.plain) underBar(view);
  return view;
}

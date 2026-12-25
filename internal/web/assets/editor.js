import { Compartment, EditorState } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, indentLess, indentMore } from '@codemirror/commands';
import { closeBrackets, closeBracketsKeymap, completionKeymap, startCompletion } from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentUnit } from '@codemirror/language';
import { highlightSelectionMatches, searchKeymap } from '@codemirror/search';
import {
  EditorView,
  Decoration,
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
import { isMac, suggestions, suggestKey } from './editor/complete.js';
import { fragment, schemaState } from './editor/state.js';
import { fromDill, nextProblem, problemPanel, problemState, problems, setDill } from './editor/problems.js';
import { help, helpPanel, toggleHelp } from './editor/help.js';
import { serverCheck, stopCheck } from './editor/server.js';
import { followVersion, versionNote } from './editor/version.js';

export { bindBlockMenu } from './editor/blocks.js';

// Put Dill's located messages in the problem list; none clears them.
export function setEditorDiagnostics(view, found) {
  if (view.state.field(problemState, false)) view.dispatch({ effects: setDill.of(fromDill(view.state, found)) });
}

// Stop Dill's check by itself: something else is about to answer for this text.
export function stopEditorCheck(view) {
  view.dispatch({ effects: stopCheck.of(null) });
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

// Tab indents, so the way out of the editor by keyboard is said beside it.
let hints = 0;
function leaving(view) {
  const hint = element('span', '');
  hint.id = `ed-leave-${++hints}`;
  hint.append(element('kbd', 'ui-kbd', 'Esc'), ' then ', element('kbd', 'ui-kbd', 'Tab'), ' leaves the editor');
  view.contentDOM.setAttribute('aria-describedby', hint.id);
  return hint;
}

// Under the editor: the touch buttons, the help panel, the count and the keys,
// and the list of problems.
function underBar(view, options) {
  const bar = element('div', 'ed-under');
  const touch = bar.appendChild(element('div', 'ed-touch'));
  const button = (label, run) => {
    const el = touch.appendChild(element('button', 'ui-button ui-button-ghost ui-button-sm', label));
    el.type = 'button';
    // The cursor stays where it is.
    el.addEventListener('pointerdown', event => event.preventDefault());
    el.addEventListener('click', () => { view.focus(); run(view); });
  };
  if (!options.readOnly) button('Suggest', startCompletion);
  button('Help', toggleHelp);
  button('Next problem', nextProblem);
  const keys = element('p', 'ed-keys');
  const fix = isMac() ? '⌘.' : 'Ctrl+.';
  for (const [key, what] of options.readOnly ? [['F1', 'help'], ['F8', 'next']] : [[suggestKey(), 'suggest'], ['F1', 'help'], ['F8', 'next'], [fix, 'fix']]) {
    const item = keys.appendChild(element('span', ''));
    item.append(element('kbd', 'ui-kbd', key), ' ' + what);
  }
  if (!options.readOnly) keys.append(leaving(view));
  helpPanel(view, bar);
  view.dom.after(bar);
  problemPanel(view, bar, keys);
  versionNote(view, bar);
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
    '.cm-brine-problem': {
      textDecoration: 'underline wavy var(--status-err)',
      textDecorationThickness: '1px',
      textUnderlineOffset: '4px',
      textDecorationSkipInk: 'none',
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
        // A plain file has no help; a read-only one has problems and no suggestions.
        options.plain ? [] : [schemaState, followVersion, fragment.of(!!options.fragment), help, problems({ readOnly: !!options.readOnly }),
          options.readOnly ? [] : suggestions({ variables: options.variables || [], snippets, schema: options.schema }),
          options.check && !options.readOnly ? serverCheck(options.check) : []],
        EditorState.readOnly.of(!!options.readOnly),
        keymap.of([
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
  if (!options.plain) underBar(view, options);
  else if (!options.readOnly) {
    const keys = element('p', 'ed-keys');
    keys.append(leaving(view));
    view.dom.after(keys);
  }
  return view;
}

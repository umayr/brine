import { Compartment, EditorState } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, indentLess, indentMore } from '@codemirror/commands';
import { closeBrackets, closeBracketsKeymap, completionKeymap, startCompletion } from '@codemirror/autocomplete';
import { bracketMatching, foldGutter, foldKeymap, indentUnit, StreamLanguage, syntaxHighlighting } from '@codemirror/language';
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
  tooltips,
} from '@codemirror/view';
import { colours, pkl } from './editor/language.js';
import { formatOf, tooLarge } from './editor/formats.js';
import { MODES } from './editor/modes.js';
import { isMac, suggestions, suggestKey } from './editor/complete.js';
import { button, element } from './editor/dom.js';
import { fileOf, fragment } from './editor/state.js';
import { fromDill, problemPanel, problemState, problems, setDill } from './editor/problems.js';
import { help, helpPanel } from './editor/help.js';
import { serverCheck, stopCheck } from './editor/server.js';

export { bindBlockMenu } from './editor/blocks.js';

// Put what Dill found in the problem list, with its own output; an empty list
// clears them.
export function setEditorDiagnostics(view, found, output) {
  if (view.state.field(problemState, false)) view.dispatch({ effects: setDill.of({ found: fromDill(view.state, found), output }) });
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

// Tab indents, so whoever comes in by Tab is told the way out.
let tabbed = false;
document.addEventListener('keydown', event => { tabbed = event.key === 'Tab'; }, true);
document.addEventListener('pointerdown', () => { tabbed = false; }, true);
let hints = 0;
function leaving(view) {
  const hint = element('p', 'ed-leave');
  hint.id = `ed-leave-${++hints}`;
  hint.hidden = true;
  hint.append(element('kbd', 'ui-kbd', 'Esc'), ' then ', element('kbd', 'ui-kbd', 'Tab'), ' leaves the editor');
  view.contentDOM.setAttribute('aria-describedby', hint.id);
  view.contentDOM.addEventListener('focus', () => { hint.hidden = !tabbed; });
  view.contentDOM.addEventListener('blur', () => { hint.hidden = true; });
  return hint;
}

// Under the editor: one line with the first problem and Help, and what they open.
function underBar(view, options) {
  const bar = element('div', 'ed-under');
  const line = bar.appendChild(element('div', 'ed-line'));
  const said = line.appendChild(element('div', 'ed-said'));
  if (!options.readOnly) line.append(leaving(view));
  const tools = line.appendChild(element('div', 'ed-tools'));
  // The cursor stays where it is.
  tools.addEventListener('pointerdown', event => event.preventDefault());
  if (!options.readOnly) tools.append(button('ui-button ui-button-ghost ui-button-sm ed-suggest', 'Suggest', () => { view.focus(); startCompletion(view); }));
  problemPanel(view, said, bar);
  helpPanel(view, tools, bar, options.readOnly ? [['F1', 'help'], ['F8', 'next problem']]
    : [[suggestKey(), 'suggest'], ['F1', 'help'], ['F8', 'next problem'], [isMac() ? '⌘.' : 'Ctrl+.', 'fix'], ['Esc Tab', 'leave']]);
  // An answer stays right under the text, so that a late check does not push it away.
  (options.answer || view.dom).after(bar);
}

// Lists and help stay beside the text: inside the editor's sides, and above a
// phone's bar.
function tooltipSpace(view) {
  const { left, right } = view.dom.getBoundingClientRect();
  const bar = [...document.querySelectorAll('.ui-bar')].find(at => at.offsetParent === null && at.getClientRects().length);
  return { top: 0, left: Math.max(0, left), right: Math.min(innerWidth, right), bottom: bar ? bar.getBoundingClientRect().top : innerHeight };
}

// A file that is not Pkl is coloured by what its name says it is.
function plainLanguage(file = '', text) {
  const mode = MODES[formatOf(file)];
  return mode && !tooLarge(text) ? [StreamLanguage.define(mode), syntaxHighlighting(colours)] : [];
}

export function createBrinePklEditor(textarea, options = {}) {
  const snippets = options.snippets || [];
  const colorTheme = new Compartment();
  const minHeight = options.minHeight || 'var(--editor-min-height)';
  const maxHeight = options.maxHeight || '70vh';
  const theme = EditorView.theme({
    '&': {
      borderRadius: 'var(--radius-control)',
      border: 'var(--border-width) solid var(--editor-border)',
      backgroundColor: 'var(--editor-bg)',
      color: 'var(--editor-text)',
      fontSize: 'var(--font-size-base)',
    },
    '&.cm-focused': { outline: 'var(--border-width) solid var(--accent)' },
    '.cm-scroller': {
      fontFamily: 'var(--font-family-code)',
      minHeight,
      maxHeight,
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
      padding: 'var(--space-3) 0',
    },
    '.cm-gutters': {
      backgroundColor: 'var(--editor-bg)',
      borderRight: '0',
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
        options.plain ? [] : [fileOf, fragment.of(!!options.fragment), help, problems({ readOnly: !!options.readOnly }),
          options.readOnly ? [] : suggestions({ variables: options.variables || [], snippets, schema: options.schema, template: options.template || [] }),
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
        options.plain ? plainLanguage(options.file, textarea.value) : pkl(),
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
        tooltips({ tooltipSpace }),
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
  else if (!options.readOnly) view.dom.after(leaving(view));
  return view;
}

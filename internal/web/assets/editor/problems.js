// What is wrong, underlined and listed: the quick checks first, and what Dill
// said in the same list.
import { Facet, StateEffect, StateField } from '@codemirror/state';
import { Decoration, EditorView, hoverTooltip, keymap, ViewPlugin } from '@codemirror/view';
import { check } from './checks.js';
import { read } from './scan.js';
import { fileOf, modelOf, setModel } from './state.js';

// How long typing has to stop before the quick checks run.
export const PAUSE = 700;

// readOnly: problems are shown without fixes.
export const problemSettings = Facet.define({ combine: values => values[0] || {} });

export const setQuick = StateEffect.define();
export const setDill = StateEffect.define();

const lineOf = (doc, pos) => doc.lineAt(pos).number;

// Positions move with the text; a problem whose own text changed is dropped.
function moved(list, changes) {
  return list.flatMap(p => {
    if (p.from == null) return [p];
    if (changes.touchesRange(p.from, p.to)) return [];
    const from = changes.mapPos(p.from), to = changes.mapPos(p.to);
    const fix = p.fix && { ...p.fix, from: changes.mapPos(p.fix.from), to: changes.mapPos(p.fix.to) };
    return [{ ...p, from, to, fix }];
  });
}

export const problemState = StateField.define({
  // typing is the line being written on: nothing is marked there.
  create: () => ({ quick: [], dill: [], typing: 0, checked: false }),
  update(value, tr) {
    let { quick, dill, typing, checked } = value;
    if (tr.docChanged) {
      quick = moved(quick, tr.changes);
      // Dill's answer is about the text it was given.
      dill = [];
      if (tr.isUserEvent('input') || tr.isUserEvent('delete')) typing = lineOf(tr.state.doc, tr.state.selection.main.head);
    } else if (tr.selection && typing && lineOf(tr.state.doc, tr.state.selection.main.head) !== typing) {
      typing = 0;
    }
    for (const effect of tr.effects) {
      if (effect.is(setQuick)) { quick = effect.value; checked = true; }
      else if (effect.is(setDill)) dill = effect.value;
    }
    return quick === value.quick && dill === value.dill && typing === value.typing && checked === value.checked ? value : { quick, dill, typing, checked };
  },
});

// What is shown: those with no line first, then as they stand in the file.
export function visible(state) {
  const { quick, dill, typing } = state.field(problemState);
  const all = [...quick.filter(p => !typing || lineOf(state.doc, p.from) !== typing), ...dill];
  return all.sort((a, b) => (a.from ?? -1) - (b.from ?? -1));
}

export function runChecks(state) {
  return check(state.doc.toString(), read(state.doc), state.field(modelOf), state.field(fileOf));
}

const element = (tag, className, text) => {
  const el = document.createElement(tag);
  if (className) el.className = className;
  if (text !== undefined) el.textContent = text;
  return el;
};

function applyFix(view, problem) {
  const { from, to, insert, cursor } = problem.fix;
  view.dispatch({
    changes: { from, to, insert },
    selection: { anchor: from + (cursor ?? insert.length) },
    scrollIntoView: true,
    userEvent: 'input.fix',
  });
  view.focus();
  // The list is about the new text at once.
  view.dispatch({ effects: setQuick.of(runChecks(view.state)) });
}

function goTo(view, problem) {
  if (problem.from == null) return;
  view.dispatch({ selection: { anchor: problem.from }, effects: EditorView.scrollIntoView(problem.from, { y: 'center' }) });
  view.focus();
}

export function nextProblem(view, dir = 1) {
  const here = view.state.selection.main.head;
  const list = visible(view.state).filter(p => p.from != null);
  if (!list.length) return false;
  goTo(view, dir > 0 ? list.find(p => p.from > here) || list[0] : list.findLast(p => p.from < here) || list[list.length - 1]);
  return true;
}

function fixHere(view) {
  if (view.state.facet(problemSettings).readOnly) return false;
  const line = view.state.doc.lineAt(view.state.selection.main.head);
  const found = visible(view.state).find(p => p.fix && p.from >= line.from && p.from <= line.to);
  if (found) applyFix(view, found);
  return !!found;
}

const underline = EditorView.decorations.compute([problemState, 'selection'], state =>
  Decoration.set(visible(state).filter(p => p.from != null && p.to > p.from).map(p => Decoration.mark({ class: 'cm-brine-problem' }).range(p.from, p.to)), true));

const tooltip = hoverTooltip((view, pos) => {
  const found = visible(view.state).filter(p => p.from != null && pos >= p.from && pos <= p.to);
  if (!found.length) return null;
  const readOnly = view.state.facet(problemSettings).readOnly;
  return {
    pos: found[0].from,
    end: found[0].to,
    create: () => {
      const dom = element('div', 'ed-marks');
      for (const problem of found) {
        const row = dom.appendChild(element('p', '', problem.message));
        if (problem.fix && !readOnly) {
          const button = row.appendChild(element('button', 'ui-button ui-button-xs ui-button-ghost', problem.fix.title));
          button.type = 'button';
          button.addEventListener('click', () => applyFix(view, problem));
        }
      }
      return { dom };
    },
  };
});

// The count and the list under the editor.
const panels = new WeakMap();
export function problemPanel(view, host, keys) {
  const status = host.appendChild(element('div', 'ed-status'));
  const count = status.appendChild(element('p', 'ed-count'));
  count.setAttribute('role', 'status');
  // What Dill's check is doing. Only its answers are read out.
  const checking = status.appendChild(element('p', 'ed-checking'));
  checking.hidden = true;
  checking.append(element('span', 'ui-spinner ui-spinner-xs'), 'Checking with Dill…');
  checking.firstChild.setAttribute('aria-hidden', 'true');
  const dill = status.appendChild(element('p', 'ed-dill'));
  dill.setAttribute('role', 'status');
  status.append(keys);
  const list = host.appendChild(element('ol', 'ed-problems'));
  list.setAttribute('aria-label', 'Problems');
  list.hidden = true;
  panels.set(view, { count, list, checking, dill, shown: '' });
  render(view);
}

// The line that says where Dill's check stands; retry adds a way to ask again.
export function dillLine(view, text, { checking = false, retry } = {}) {
  const panel = panels.get(view);
  if (!panel) return;
  panel.checking.hidden = !checking;
  if (panel.dill.textContent === text && !retry) return;
  panel.dill.textContent = text;
  if (!retry) return;
  const button = element('button', 'ui-button ui-button-xs ui-button-ghost', 'Try again');
  button.type = 'button';
  button.addEventListener('click', retry);
  panel.dill.append(' ', button);
}

function render(view) {
  const panel = panels.get(view);
  if (!panel) return;
  const found = visible(view.state);
  const readOnly = view.state.facet(problemSettings).readOnly;
  const where = p => p.where || (p.from == null ? 'no line' : `line ${lineOf(view.state.doc, p.from)}`);
  const shown = JSON.stringify(found.map(p => [where(p), p.message, !readOnly && p.fix?.title]));
  if (shown === panel.shown) return;
  panel.shown = shown;
  const text = found.length ? `${found.length} ${found.length === 1 ? 'problem' : 'problems'}` : '';
  // Written only when it changes, so that it is read out once.
  if (panel.count.textContent !== text) panel.count.textContent = text;
  panel.list.hidden = !found.length;
  panel.list.replaceChildren(...found.map(problem => {
    const row = element('li', 'ed-row');
    const at = row.appendChild(element(problem.from == null ? 'p' : 'button', 'ui-diag-item'));
    if (problem.from != null) {
      at.type = 'button';
      at.addEventListener('click', () => goTo(view, problem));
    }
    at.append(element('code', 'ui-diag-loc', where(problem)), ' ', element('span', 'ui-diag-msg', problem.message));
    if (problem.fix && !readOnly) {
      const button = row.appendChild(element('button', 'ui-button ui-button-xs ui-button-ghost', problem.fix.title));
      button.type = 'button';
      button.addEventListener('click', () => applyFix(view, problem));
    }
    return row;
  }));
}

// Checks on opening, and after a pause in typing. Nothing runs while idle.
const run = ViewPlugin.fromClass(class {
  constructor(view) {
    this.view = view;
    this.later(0);
  }
  later(wait) {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.view.dispatch({ effects: setQuick.of(runChecks(this.view.state)) }), wait);
  }
  update(update) {
    const newModel = update.transactions.some(tr => tr.effects.some(e => e.is(setModel)));
    if (update.docChanged || newModel) this.later(newModel ? 0 : PAUSE);
    if (update.startState.field(problemState) !== update.state.field(problemState) || update.selectionSet) {
      // After the update, so that the list can read the new state freely.
      queueMicrotask(() => render(this.view));
    }
  }
  destroy() { clearTimeout(this.timer); }
});

export function problems(settings) {
  return [
    problemSettings.of(settings),
    problemState,
    run,
    underline,
    tooltip,
    keymap.of([
      { key: 'F8', run: view => nextProblem(view, 1), preventDefault: true },
      { key: 'Shift-F8', run: view => nextProblem(view, -1), preventDefault: true },
      { key: 'Mod-.', run: fixHere, preventDefault: true },
    ]),
  ];
}

// Dill's located messages, as problems of the file in the editor. A line of
// another file is listed with its name and cannot be gone to.
export function fromDill(state, found) {
  return found.map(({ message, line, file }) => {
    if (file || !line || line > state.doc.lines) return { message, where: file ? `${file}:${line}` : undefined };
    const row = state.doc.line(line);
    const from = row.from + Math.max(0, row.text.search(/\S/));
    return { from, to: Math.max(from, row.to), message };
  });
}

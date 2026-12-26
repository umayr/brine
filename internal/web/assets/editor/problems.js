// What is wrong, underlined and listed: the quick checks first, and what Dill
// said in the same list.
import { Facet, StateEffect, StateField } from '@codemirror/state';
import { Decoration, EditorView, hoverTooltip, keymap, ViewPlugin } from '@codemirror/view';
import { check } from './checks.js';
import { button, element, opens, partId, sayLine } from './dom.js';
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
  // typing is the line being written on: nothing is marked there. output is
  // Dill's own report of what it did not accept.
  create: () => ({ quick: [], dill: [], output: '', typing: 0, checked: false }),
  update(value, tr) {
    let { quick, dill, output, typing, checked } = value;
    if (tr.docChanged) {
      quick = moved(quick, tr.changes);
      // Dill's answer is about the text it was given.
      dill = [];
      output = '';
      if (tr.isUserEvent('input') || tr.isUserEvent('delete')) typing = lineOf(tr.state.doc, tr.state.selection.main.head);
    } else if (tr.selection && typing && lineOf(tr.state.doc, tr.state.selection.main.head) !== typing) {
      typing = 0;
    }
    for (const effect of tr.effects) {
      if (effect.is(setQuick)) { quick = effect.value; checked = true; }
      else if (effect.is(setDill)) ({ found: dill, output = '' } = effect.value);
    }
    return quick === value.quick && dill === value.dill && typing === value.typing && checked === value.checked ? value : { quick, dill, output, typing, checked };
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

const fixButton = (view, problem) => button('ui-button ui-button-xs ui-button-outline', problem.fix.title, () => applyFix(view, problem));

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
        if (problem.fix && !readOnly) row.append(fixButton(view, problem));
      }
      return { dom };
    },
  };
});

// Under the editor: the first problem, and the others and Dill's own report
// behind it. line takes what stands beside the first, and host what opens.
const panels = new WeakMap();
export function problemPanel(view, line, host) {
  const count = line.appendChild(element('p', 'sr-only'));
  count.setAttribute('role', 'status');
  const first = line.appendChild(element('ol', 'ed-problems'));
  first.setAttribute('aria-label', 'First problem');
  first.hidden = true;
  // What Dill's check is doing. Only its answers are read out.
  const checking = line.appendChild(element('p', 'ed-checking'));
  checking.hidden = true;
  checking.append(element('span', 'ui-spinner ui-spinner-xs'), 'Checking');
  checking.firstChild.setAttribute('aria-hidden', 'true');
  const rest = host.appendChild(element('div', 'ed-rest'));
  rest.id = partId();
  rest.hidden = true;
  const others = rest.appendChild(element('ol', 'ed-problems'));
  others.setAttribute('aria-label', 'Other problems');
  const output = rest.appendChild(element('pre', 'ui-raw'));
  panels.set(view, { count, first, others, output, more: opens(rest.id, ''), checking, say: sayLine(line, 'ed-dill'), shown: '' });
  render(view);
}

// Where Dill's check stands.
export function dillLine(view, words, { checking = false, ...rest } = {}) {
  const panel = panels.get(view);
  if (!panel) return;
  panel.checking.hidden = !checking;
  panel.say(words, rest);
}

function problemRow(view, problem) {
  const row = element('li', 'ed-row');
  const at = row.appendChild(problem.from == null ? element('p', 'ui-diag-item') : button('ui-diag-item', '', () => goTo(view, problem)));
  const where = problem.where || (problem.from == null ? '' : `line ${lineOf(view.state.doc, problem.from)}`);
  if (where) at.append(element('code', 'ui-diag-loc', where), ' ');
  at.append(element('span', 'ui-diag-msg', problem.message));
  if (problem.fix && !view.state.facet(problemSettings).readOnly) row.append(fixButton(view, problem));
  return row;
}

function render(view) {
  const panel = panels.get(view);
  if (!panel) return;
  const found = visible(view.state);
  const { output } = view.state.field(problemState);
  const [first, ...others] = found.map(problem => problemRow(view, problem));
  first?.prepend(element('span', 'ui-mark ui-mark-wrong'));
  const shown = [first, ...others].map(row => row?.textContent).join('\n') + output;
  if (shown === panel.shown) return;
  panel.shown = shown;
  const text = found.length ? `${found.length} ${found.length === 1 ? 'problem' : 'problems'}` : '';
  // Written only when it changes, so that it is read out once.
  if (panel.count.textContent !== text) panel.count.textContent = text;
  panel.first.hidden = !first;
  if (others.length || output) {
    panel.more.firstChild.textContent = others.length ? `${others.length} more` : 'Output';
    first?.append(panel.more);
  }
  panel.first.replaceChildren(...(first ? [first] : []));
  panel.others.replaceChildren(...others);
  panel.output.textContent = output;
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

// What Dill found, as problems of the file in the editor. A line of another
// file is listed with its name and cannot be gone to.
export function fromDill(state, found) {
  return found.map(({ message, line, file }) => {
    if (file || !line || line > state.doc.lines) return { message, where: file ? `${file}:${line}` : undefined };
    const row = state.doc.line(line);
    const from = row.from + Math.max(0, row.text.search(/\S/));
    return { from, to: Math.max(from, row.to), message };
  });
}

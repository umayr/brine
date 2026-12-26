// Dill's check while typing. It runs after a pause, only once the quick checks
// have nothing left, and only because the text was edited: opening a file sends
// nothing, and nothing runs while the page is idle.
import { Facet, StateEffect } from '@codemirror/state';
import { ViewPlugin } from '@codemirror/view';
import { button } from './dom.js';
import { dillLine, fromDill, runChecks, setDill, visible } from './problems.js';

export const DILL_PAUSE = 800;
// Above this, checking by itself costs more than it helps.
const SLOW = 2000;

const WELL = { well: true };
const whenFixed = view => dillLine(view, 'Dill checks when these are fixed.', WELL);

// url and file: where to send the draft, and which file it is.
const settings = Facet.define({ combine: values => values[0] });

// Stops a check that is waiting or running: Validate or Format is about to
// answer for the same text.
export const stopCheck = StateEffect.define();

// What to show for an answer: the line under the editor and the problems.
export function reading(state, answer) {
  switch (answer?.verdict) {
    case 'clean':
      return { words: 'Checked by Dill: no problems.', well: true, found: [] };
    case 'invalid':
      return { words: 'Checked by Dill.', well: true, found: fromDill(state, answer.problems), output: answer.message };
    case 'network':
      return { words: 'Not checked', why: 'The file needs a download, which only Validate makes.', found: [] };
    default:
      return { words: 'Not checked', why: answer?.message || 'The request failed.', found: [], retry: true };
  }
}

const check = ViewPlugin.fromClass(class {
  constructor(view) {
    this.view = view;
    this.slow = false;
    // Whether the only problems are on the line being written, unmarked.
    this.held = false;
  }
  update(update) {
    const stop = update.transactions.some(tr => tr.effects.some(e => e.is(stopCheck)));
    if (this.held && !update.docChanged && visible(update.state).length) {
      this.held = false;
      queueMicrotask(() => whenFixed(this.view));
    }
    if (!update.docChanged && !stop) return;
    this.held = false;
    this.cancel();
    const edited = update.docChanged && !this.slow;
    if (edited) this.timer = setTimeout(() => this.ask(), DILL_PAUSE);
    // Written after the update, which may not touch the page.
    // Nothing said about the old text may stand for the new one.
    queueMicrotask(() => {
      if (this.slow && !stop) this.tooSlow();
      else dillLine(this.view, stop ? '' : 'Dill checks after a pause.', WELL);
    });
  }
  tooSlow() {
    dillLine(this.view, 'Not checked as you type', { why: 'Checking this file takes too long for that. Press Validate.' });
  }
  cancel() {
    clearTimeout(this.timer);
    this.request?.abort();
    this.request = null;
  }
  async ask() {
    const { view } = this;
    this.cancel();
    const quick = runChecks(view.state);
    if (quick.length) {
      // With nothing shown, what is wrong is on the line being written.
      const line = view.state.doc.lineAt(quick[0].from ?? 0).number;
      this.held = !visible(view.state).length;
      if (this.held) dillLine(view, `Line ${line} has a problem`);
      else whenFixed(view);
      return;
    }
    const { url, file } = view.state.facet(settings);
    const request = this.request = new AbortController();
    const state = view.state;
    dillLine(view, '', { checking: true });
    let answer;
    try {
      const response = await fetch(url, {
        method: 'POST',
        signal: request.signal,
        headers: { 'X-CSRF-Token': document.querySelector('meta[name="csrf-token"]')?.content || '' },
        body: new URLSearchParams({ live: '1', active_file: file, pkl_content: state.doc.toString() }),
      });
      if (response.ok) answer = await response.json();
    } catch {
      // A request that failed has no answer.
    }
    // An edit, or something else asking, made this answer old.
    if (request.signal.aborted || view.state.doc !== state.doc) return;
    this.request = null;
    const { words, found, output, retry, ...how } = reading(view.state, answer);
    view.dispatch({ effects: setDill.of({ found, output }) });
    if (answer?.took > SLOW) {
      this.slow = true;
      this.tooSlow();
      return;
    }
    dillLine(view, words, { ...how, act: retry && button('ui-button ui-button-sm ui-button-outline', 'Try again', () => this.ask()) });
  }
  destroy() { this.cancel(); }
});

export function serverCheck(where) {
  return [settings.of(where), check];
}

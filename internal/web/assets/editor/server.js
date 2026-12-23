// Dill's check while typing. It runs after a pause, only once the quick checks
// have nothing left, and only because the text was edited: opening a file sends
// nothing, and nothing runs while the page is idle.
import { Facet, StateEffect } from '@codemirror/state';
import { ViewPlugin } from '@codemirror/view';
import { dillLine, fromDill, runChecks, setDill, visible } from './problems.js';

export const DILL_PAUSE = 800;
// Above this, checking by itself costs more than it helps.
const SLOW = 2000;

const WHEN_FIXED = 'Dill checks when these are fixed.';

// url and file: where to send the draft, and which file it is.
const settings = Facet.define({ combine: values => values[0] });

// Stops a check that is waiting or running: Validate or Format is about to
// answer for the same text.
export const stopCheck = StateEffect.define();

// The first line of Dill's report that says something.
export const firstLine = report => (report || '').split('\n').map(line => line.trim())
  .find(line => line && !line.startsWith('––') && !line.endsWith('failed:')) || 'Dill did not accept the file.';

// What to show for an answer: the line under the editor and the problems.
export function reading(state, answer) {
  switch (answer?.verdict) {
    case 'clean':
      return { line: 'Checked by Dill: no problems.', found: [] };
    case 'invalid': {
      const found = answer.problems?.length ? answer.problems : [{ message: firstLine(answer.message) }];
      return { line: 'Checked by Dill.', found: fromDill(state, found) };
    }
    case 'network':
      return { line: 'This file needs a download, which only Validate makes. Press Validate to check it.', found: [] };
    default:
      return { line: `Dill’s check could not run. ${firstLine(answer?.message || 'The request failed.')}`, found: [], retry: true };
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
      queueMicrotask(() => dillLine(this.view, WHEN_FIXED));
    }
    if (!update.docChanged && !stop) return;
    this.held = false;
    this.cancel();
    const edited = update.docChanged && !this.slow;
    if (edited) this.timer = setTimeout(() => this.ask(), DILL_PAUSE);
    // Written after the update, which may not touch the page.
    // Nothing said about the old text may stand for the new one.
    const line = stop ? '' : this.slow ? 'Dill no longer checks this file as you type: press Validate.' : 'Dill checks after a pause.';
    queueMicrotask(() => dillLine(this.view, line));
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
      dillLine(view, !this.held ? WHEN_FIXED : `Line ${line} has a problem. It is marked when you leave the line.`);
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
    const { line, found, retry } = reading(view.state, answer);
    view.dispatch({ effects: setDill.of(found) });
    if (answer?.took > SLOW) {
      this.slow = true;
      dillLine(view, `${line} It is slow for this file, so it no longer runs as you type: press Validate.`);
      return;
    }
    dillLine(view, line, retry ? { retry: () => this.ask() } : undefined);
  }
  destroy() { this.cancel(); }
});

export function serverCheck(where) {
  return [settings.of(where), check];
}

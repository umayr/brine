// Suggestions, help and quick checks follow the version of the schema the file
// amends. Brine reads another version's package once and keeps it; when it
// cannot, the built-in data stands in and no name is marked unknown.
import { ViewPlugin } from '@codemirror/view';
import data from '../../../editorschema/schema.json' with { type: 'json' };
import { createModel } from './model.js';
import { fileOf, setModel } from './state.js';

const PAUSE = 700;
const official = /^package:\/\/pkg\.ushd\.ca\/dill@(\d+\.\d+\.\d+)#\/dill\.pkl$/;

// What the file's base says about the schema: a published version, another
// package that is never read, or nothing that differs from the built-in data.
export function versionOf(base = '') {
  const version = official.exec(base)?.[1];
  if (version) return { version };
  return { unknown: /^(package:|https:|@)/.test(base) && /dill\.pkl$/.test(base) };
}

const older = (a, b) => a.localeCompare(b, 'en', { numeric: true }) < 0;

// The model to use for an answer, and what to say under the editor.
export function chosen(version, answer) {
  if (answer?.own) return { model: createModel(data), note: '' };
  if (answer?.schema) {
    return {
      model: createModel(answer.schema),
      note: version === answer.newest ? ''
        : `This file uses schema ${version}. Suggestions follow it.${older(version, answer.newest) ? ` A new stack would use ${answer.newest}.` : ''}`,
    };
  }
  return {
    model: createModel(data, { strict: false }),
    note: `Schema ${version} could not be read, so suggestions may not match it and unknown names are not marked.`,
  };
}

const answers = new Map();
function fetched(version) {
  if (!answers.has(version)) {
    answers.set(version, fetch(`/web/editor/schema?version=${version}`, { headers: { Accept: 'application/json' } })
      .then(response => (response.ok ? response.json() : null))
      .catch(() => null)
      .then(answer => {
        // One that brought nothing is asked for again next time.
        if (!answer?.own && !answer?.schema) answers.delete(version);
        return answer;
      }));
  }
  return answers.get(version);
}

const notes = new WeakMap();
export function versionNote(view, host) {
  const line = host.appendChild(document.createElement('p'));
  line.className = 'ed-version';
  line.setAttribute('role', 'status');
  notes.set(view, line);
}

export const followVersion = ViewPlugin.fromClass(class {
  constructor(view) {
    this.view = view;
    this.key = '';
    this.later(0);
  }
  later(wait) {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.follow(), wait);
  }
  update(update) {
    if (update.startState.field(fileOf).base !== update.state.field(fileOf).base) this.later(PAUSE);
  }
  use(model, note) {
    if (this.gone) return;
    this.view.dispatch({ effects: setModel.of(model) });
    const line = notes.get(this.view);
    if (line) line.textContent = note;
  }
  async follow() {
    const { base } = this.view.state.field(fileOf);
    const { version, unknown } = versionOf(base);
    const key = version || (unknown ? base : '');
    if (key === this.key) return;
    this.key = key;
    if (!version) {
      this.use(createModel(data, { strict: !unknown }),
        unknown ? 'Only the published schema package is read, so suggestions may not match this file and unknown names are not marked.' : '');
      return;
    }
    // Until it is here, nothing is called unknown.
    this.use(createModel(data, { strict: false }), '');
    const answer = await fetched(version);
    if (this.key !== key) return;
    const { model, note } = chosen(version, answer);
    this.use(model, note);
  }
  destroy() { this.gone = true; clearTimeout(this.timer); }
});

// Suggestions, help and quick checks follow the version of the schema the file
// amends. Brine reads another version's package once and keeps it; when it
// cannot, the built-in data stands in and no name is marked unknown.
import { ViewPlugin } from '@codemirror/view';
import data from '../../../editorschema/schema.json' with { type: 'json' };
import { sayLine } from './dom.js';
import { schemaNote } from './help.js';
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

const NOT_READ = 'Suggestions may not match this file, and unknown names are not marked.';

// The model to use for an answer, what Help says of it, and the reason where
// the version could not be read.
export function chosen(version, answer) {
  if (answer?.own) return { model: createModel(data), note: `Schema ${version}` };
  if (answer?.schema) {
    return {
      model: createModel(answer.schema),
      note: `Schema ${version}${older(version, answer.newest) ? `, newest ${answer.newest}` : ''}`,
    };
  }
  return {
    model: createModel(data, { strict: false }),
    note: '',
    why: `Schema ${version} could not be read. ${NOT_READ}`,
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

const lines = new WeakMap();
export function versionLine(view, host) {
  lines.set(view, sayLine(host, 'ed-version'));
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
  use({ model, note = '', why = '' }) {
    if (this.gone) return;
    this.view.dispatch({ effects: setModel.of(model) });
    schemaNote(this.view, note);
    lines.get(this.view)?.(why && 'Schema not read', { why });
  }
  async follow() {
    const { base } = this.view.state.field(fileOf);
    const { version, unknown } = versionOf(base);
    const key = version || (unknown ? base : '');
    if (key === this.key) return;
    this.key = key;
    if (!version) {
      this.use({ model: createModel(data, { strict: !unknown }), why: unknown ? `Only the published schema package is read. ${NOT_READ}` : '' });
      return;
    }
    // Until it is here, nothing is called unknown.
    this.use({ model: createModel(data, { strict: false }) });
    const answer = await fetched(version);
    if (this.key === key) this.use(chosen(version, answer));
  }
  destroy() { this.gone = true; clearTimeout(this.timer); }
});

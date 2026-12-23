import assert from 'node:assert/strict';
import { test } from 'node:test';
import data from '../internal/editorschema/schema.json' with { type: 'json' };
import { chosen, versionOf } from '../internal/web/assets/editor/version.js';

const published = 'package://pkg.ushd.ca/dill@0.23.0#/dill.pkl';

test('only the published package names a version to read', () => {
  assert.deepEqual(versionOf(published), { version: '0.23.0' });
  for (const base of ['dill.pkl', '../../dill/dill.pkl', 'compose.pkl', undefined]) assert.deepEqual(versionOf(base), { unknown: false }, String(base));
  for (const base of ['package://example.com/dill@0.23.0#/dill.pkl', 'https://example.com/dill.pkl', '@dill/dill.pkl', `${published}?x`]) {
    assert.equal(versionOf(base).version, undefined, base);
  }
  assert.equal(versionOf('package://example.com/dill@0.23.0#/dill.pkl').unknown, true);
});

test('an answer picks the data and what is said', () => {
  const schema = structuredClone(data);
  delete schema.classes.Service.props.snapshot;
  const old = chosen('0.23.0', { schema, newest: '0.32.0' });
  assert.equal(old.model.strict, true);
  assert.equal(old.model.propOf('Service', 'snapshot'), null);
  assert.equal(old.note, 'This file uses schema 0.23.0. Suggestions follow it. A new stack would use 0.32.0.');
  assert.equal(chosen('0.32.0', { schema, newest: '0.32.0' }).note, '');
  assert.equal(chosen('0.40.0', { schema, newest: '0.32.0' }).note, 'This file uses schema 0.40.0. Suggestions follow it.');
  assert.equal(chosen('0.32.0', { own: true, newest: '0.32.0' }).note, '');

  // Nothing to read it with: the built-in data, and no name is called unknown.
  for (const answer of [null, { newest: '0.32.0' }]) {
    const none = chosen('9.9.9', answer);
    assert.equal(none.model.strict, false);
    assert.ok(none.model.propOf('Service', 'image'));
    assert.match(none.note, /^Schema 9\.9\.9 could not be read/);
  }
});

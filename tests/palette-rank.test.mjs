import { test } from 'node:test';
import assert from 'node:assert/strict';
import { tier, rank, typed } from '../internal/web/assets/js/rank.js';

test('a name matches by itself, its start, a word, inside, loosely, then by what else it is known by', () => {
  for (const [name, query, also, want] of [
    ['media', 'media', '', 0],
    ['Media', ' MEDIA ', '', 0],
    ['observability', 'obs', '', 1],
    ['home-observer', 'obs', '', 2],
    ['Networks & volumes', 'vol', '', 2],
    ['jobsite', 'obs', '', 3],
    ['observability', 'obty', '', 4],
    ['observability', 'bty', '', -1],
    ['Appearance', 'dark', 'theme dark light', 5],
    ['media-web-1', 'web media', 'media', 5],
    ['auto', 'obs', '', -1],
    ['auto', 'none observed', '', -1],
  ]) assert.equal(tier(name, query, also), want, `${name} / ${query}`);
});

const thing = (kind, name, stack) => ({ kind, name, stack });
const names = list => list.map(item => item.name);

test('the order: how the name matches, then stacks, containers, actions, pages', () => {
  for (const [query, current, things, want] of [
    ['obs', '', [thing('stack', 'auto'), thing('stack', 'jobs-x'), thing('stack', 'observability')], ['observability', 'jobs-x']],
    ['logs', '', [thing('page', 'Logs'), thing('action', 'Logs'), thing('container', 'logs'), thing('stack', 'logs')], ['logs', 'logs', 'Logs', 'Logs']],
    // A better match beats a better kind.
    ['runs', '', [thing('stack', 'dry-runs'), thing('page', 'Runs')], ['Runs', 'dry-runs']],
    // On a tie the current stack leads; otherwise the order given stays.
    ['web', 'shop', [thing('stack', 'web-a', 'web-a'), thing('container', 'web-1', 'blog'), thing('container', 'web-2', 'shop')], ['web-a', 'web-2', 'web-1']],
    ['s', 'shop', [thing('stack', 'sa', 'sa'), thing('stack', 'shop', 'shop'), thing('stack', 'sb', 'sb')], ['shop', 'sa', 'sb']],
  ]) assert.deepEqual(names(rank(things, query, current)), want, query);
});

test('an action and a stack are read from what is typed', () => {
  const verbs = ['logs', 'plan', 'stop', 'start', 'down', 'emergency stop'];
  for (const [query, want] of [
    ['stop media', { verbs: ['stop'], stack: 'media' }],
    ['st media', { verbs: ['stop', 'start'], stack: 'media' }],
    ['Lo  obs', { verbs: ['logs'], stack: 'obs' }],
    ['emergency stop media', { verbs: ['emergency stop'], stack: 'media' }],
    ['stop', { verbs: ['stop'], stack: '' }],
    ['stop ', { verbs: ['stop'], stack: '' }],
    ['st', null],
    ['s media', null],
    ['restart media', null], // not offered to this person
    ['media', null],
    ['', null],
  ]) assert.deepEqual(typed(query, verbs), want, query);
});

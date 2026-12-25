// The editor's own reading of Pkl, on every example stack and on broken text.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { StringStream } from '@codemirror/language';
import { scan, blockAt } from '../internal/web/assets/editor/scan.js';
import { pklLanguage } from '../internal/web/assets/editor/language.js';
import { pklParser } from '../internal/web/assets/editor/parser.js';

const examples = fileURLToPath(new URL('../dill/examples', import.meta.url));
export const stacks = fs.readdirSync(examples, { recursive: true })
  .filter(name => name.endsWith('.pkl'))
  .map(name => [name, fs.readFileSync(path.join(examples, name), 'utf8')]);

const highlight = text => {
  const state = pklParser.startState();
  const seen = [];
  for (const line of text.split('\n')) {
    const stream = new StringStream(line, 2, 2);
    while (!stream.eol()) {
      stream.start = stream.pos;
      const style = pklParser.token(stream, state);
      assert.ok(stream.pos > stream.start, `stuck at ${JSON.stringify(line.slice(stream.pos))}`);
      seen.push([line.slice(stream.start, stream.pos), style]);
    }
  }
  return { state, seen };
};

test('there are example stacks to read', () => assert.ok(stacks.length >= 10));

for (const [name, text] of stacks) {
  test(`${name} is read whole`, () => {
    const info = scan(text);
    assert.equal(info.unbalanced, false);
    assert.ok(info.blocks.every(b => !b.parent || b.closed), 'every block is closed');
    const { state } = highlight(text);
    assert.deepEqual([state.comment, state.string, state.depth], [false, null, 0]);
    assert.equal(pklLanguage.parser.parse(text).length, text.length);
    const config = info.blocks.find(b => b.name === 'config');
    assert.ok(config, 'config is found');
    assert.ok(config.set.has('services'), 'services is found');
  });
}

test('broken text still gives an answer', () => {
  const pieces = ['{', '}', '"', '"""', '#"', '/*', '//', '(', ')', '[', '\n', '=', 'new ', '\\(', ';', '.', ' '];
  let seed = 7;
  const random = n => { seed = (seed * 48271) % 2147483647; return seed % n; };
  for (const [, text] of stacks) {
    for (let i = 0; i < 300; i++) {
      const at = random(text.length + 1);
      const broken = i % 3 === 0 ? text.slice(0, at) : text.slice(0, at) + pieces[random(pieces.length)] + text.slice(at + random(4));
      const info = scan(broken);
      for (const b of info.blocks) assert.ok(b.from <= b.to && b.to <= broken.length);
      blockAt(info, random(broken.length + 1));
      highlight(broken);
    }
  }
});

test('a missing brace ends the block where the indentation does', () => {
  const text = 'config {\n  services {\n    ["web"] {\n      image = "nginx"\n    ["db"] {\n      image = "postgres"\n    }\n  }\n}\n';
  const info = scan(text);
  const services = info.blocks.find(b => b.name === 'services');
  assert.deepEqual([...services.set.keys()], ['web', 'db']);
});

test('strings hold braces, quotes and interpolation', () => {
  const info = scan('config {\n  name = "a { \\("}" + x["y"]) b"\n  other = #"a " { "#\n  text = """\n    } \n    """\n}\n');
  assert.equal(info.unbalanced, false);
  assert.deepEqual([...info.blocks[1].set.keys()], ['name', 'other', 'text']);
  assert.equal(info.blocks[1].set.get('name').value[0].computed, true);
});

test('a number keeps its unit, and a method is not one', () => {
  const [size, , method] = scan('a = 256.mib\nb = 1.5.gib\nc = 5.plus(1)').tokens.filter(t => t.t === 'num');
  assert.equal(size.unit, 'mib');
  assert.equal(method.v, '5');
});

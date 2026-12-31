import { test } from 'node:test';
import assert from 'node:assert/strict';
import { StringStream } from '@codemirror/language';
import { Line } from '../internal/web/assets/editor/line.js';
import { pklParser } from '../internal/web/assets/editor/parser.js';
import { formatOf, tooLarge } from '../internal/web/assets/editor/formats.js';
import { MODES } from '../internal/web/assets/editor/modes.js';

test('a file is known by its name', () => {
  const names = {
    'compose.pkl': 'pkl', PklProject: 'pkl',
    'a.yml': 'yaml', 'rules/a.YAML': 'yaml', 'a.json': 'json', 'a.jsonc': 'json', 'a.toml': 'toml',
    'a.ini': 'ini', 'conf.d/php.ini': 'ini', 'a.conf': 'conf', 'a.cfg': 'conf', 'a.properties': 'conf',
    'a.lua': 'lua', 'a.sh': 'shell', 'a.bash': 'shell', 'a.xml': 'xml',
    Dockerfile: 'dockerfile', 'Dockerfile.dev': 'dockerfile', 'app.dockerfile': 'dockerfile', Containerfile: 'dockerfile',
    'nginx.conf': 'nginx', 'conf/nginx.conf': 'nginx', 'nginx/site.conf': 'nginx', 'conf.d/default.conf': 'nginx',
    'nginx/mime.types': 'nginx', 'nginx/a.lua': 'lua',
    'a.txt': '', README: '', Caddyfile: '', 'config.alloy': '', 'main.hcl': '', yml: '', 'a.constructor': '', 'a.pkl.bak': '',
  };
  for (const [name, format] of Object.entries(names)) assert.equal(formatOf(name), format, name);
});

// Every token of a text, read through a stream class.
function read(mode, text, Stream) {
  const state = mode.startState?.(2) ?? {};
  const found = [];
  for (const line of text.split('\n')) {
    if (!line) { mode.blankLine?.(state, 2); continue; }
    const stream = new Stream(line, 2, 2);
    for (let steps = 0; !stream.eol() && steps < 1000; steps++) {
      stream.start = stream.pos;
      const name = mode.token(stream, state);
      found.push([line.slice(stream.start, stream.pos), name]);
    }
  }
  return found;
}

// What a text's tokens are called, as theme colours know them.
const tokens = (format, text) => Object.fromEntries(read(MODES[format], text, StringStream)
  .filter(([, name]) => name).map(([part, name]) => [part.trim(), name]));

const samples = {
  yaml: ['# c\njobs:\n  - n: 5', { '# c': 'comment', jobs: 'typeName', '-': 'punctuation', 5: 'number' }],
  json: ['{"a": "s", "b": true} // c', { '"a"': 'typeName', '"s"': 'string', true: 'number', '// c': 'comment' }],
  toml: ['[srv]\nk = "v" # c', { '[srv]': 'typeName', k: 'typeName', '"v"': 'string', '# c': 'comment' }],
  ini: ['[s]\n; c', { '[s]': 'keyword', '; c': 'comment' }],
  conf: ['# c\nk=v', { '# c': 'comment', k: 'typeName', v: 'string' }],
  lua: ['local x = 5 -- c', { local: 'keyword', 5: 'number', '-- c': 'comment' }],
  shell: ['if true; then echo "a"; fi # c', { if: 'keyword', echo: 'typeName', '# c': 'comment' }],
  nginx: ['server {\n  listen 80; # c', { server: 'keyword', listen: 'keyword', '# c': 'comment' }],
  xml: ['<!-- c --><a b="v"/>', { '<!-- c -->': 'comment', a: 'keyword', b: 'typeName', '"v"': 'string' }],
  dockerfile: ['# c\nFROM alpine', { '# c': 'comment', FROM: 'keyword' }],
};

// What makes a mode look back, ahead or at the indentation: tabs, blocks,
// strings and comments over several lines, and a last one left open.
const harder = {
  yaml: 'a: |\n  text\n\n\tmore\nb: &x [1, {c: "d"}]\n---\n? e\n: *x',
  json: '{\n\t"a": [1.5e3, -2, null],\n\n  /* c\n  */ "b": "\\"q"\n}',
  toml: '[[a.b]]\n\tk = """\nlong\n"""\nd = 1979-05-27T07:32:00Z\ns = \'x',
  ini: '[a]\nk = v \\\n  more\n\t; c\nk: v # not',
  conf: 'a.b=c\nd\\\ne\n! c\n  [x',
  lua: '--[[ c\n]] local s = [==[\nx]==]\nfunction t:f(...)\n\treturn { a = 0x1F, "b\\\nc" }\nend',
  shell: '#!/bin/sh\ncat <<-EOF\n\t$HOME ${x:-y} $(date)\n\tEOF\nf() { echo `id` \'a\nb\' --n=2; }',
  nginx: '@media x {}\nlocation ~ \\.php$ {\n\tset $a "b c"; /* d\n */ include x/*.conf;\n}',
  xml: '<?xml version="1.0"?>\n<!DOCTYPE a>\n<a\n\tb=\'c\' d=e><![CDATA[\n<x>]]>&lt;</a></b>',
  dockerfile: 'FROM a AS b\nRUN set -e && \\\n\techo "$X" # c\nENV A="b c" D=${E}\nCOPY --from=b ["x", "y"]\nHEALTHCHECK CMD true',
  pkl: 'amends "a"\n/* c\n*/ @Deprecated\nx: String = #"""\n  y\n  """#\n\tn = 5.min + 0xFF',
};

test('the page\'s own stream finds the tokens CodeMirror\'s does', () => {
  assert.deepEqual(Object.keys(harder).sort(), [...Object.keys(MODES), 'pkl'].sort());
  for (const [format, text] of Object.entries(harder)) {
    const mode = MODES[format] ?? pklParser;
    for (const each of [text, samples[format]?.[0]].filter(Boolean)) {
      assert.deepEqual(read(mode, each, Line), read(mode, each, StringStream), format);
    }
  }
});

test('each format is coloured', () => {
  assert.deepEqual(Object.keys(samples).sort(), Object.keys(MODES).sort());
  const known = new Set(['comment', 'string', 'number', 'keyword', 'typeName', 'meta', 'punctuation']);
  for (const [format, [text, want]] of Object.entries(samples)) {
    const found = tokens(format, text);
    for (const [part, name] of Object.entries(want)) assert.equal(found[part], name, `${format}: ${part} in ${JSON.stringify(found)}`);
    for (const name of Object.values(found)) assert.ok(known.has(name), `${format}: ${name}`);
    assert.ok(MODES[format].languageData.commentTokens, format);
  }
});

test('a very long line or file is not coloured', () => {
  assert.equal(tooLarge('a'.repeat(5000) + '\nb'), false);
  assert.equal(tooLarge('a\n' + 'b'.repeat(5001)), true);
  assert.equal(tooLarge('line\n'.repeat(40001)), true);
});

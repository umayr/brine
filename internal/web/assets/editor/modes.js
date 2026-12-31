// CodeMirror's stream modes for the formats of formats.js, with the names they
// give a token turned into the ones theme colours exist for.
import { dockerFile } from '@codemirror/legacy-modes/mode/dockerfile';
import { json } from '@codemirror/legacy-modes/mode/javascript';
import { lua } from '@codemirror/legacy-modes/mode/lua';
import { nginx } from '@codemirror/legacy-modes/mode/nginx';
import { properties } from '@codemirror/legacy-modes/mode/properties';
import { shell } from '@codemirror/legacy-modes/mode/shell';
import { toml } from '@codemirror/legacy-modes/mode/toml';
import { xml } from '@codemirror/legacy-modes/mode/xml';
import { yaml } from '@codemirror/legacy-modes/mode/yaml';

const NAMES = {
  comment: 'comment', string: 'string', 'string-2': 'string', quote: 'string', number: 'number', atom: 'number', bool: 'number',
  keyword: 'keyword', controlKeyword: 'keyword', operator: 'keyword', tag: 'keyword', header: 'keyword',
  property: 'typeName', attribute: 'typeName', builtin: 'typeName', type: 'typeName', def: 'typeName',
  meta: 'meta', punctuation: 'punctuation', bracket: 'punctuation', angleBracket: 'punctuation',
};

// Where a format's modes use a name for something else: YAML's and TOML's "atom"
// is a key or a table, and YAML's "meta" is a colon or a dash.
const OWN = {
  yaml: { atom: 'typeName', meta: 'punctuation', def: 'punctuation' },
  toml: { atom: 'typeName' },
};

const format = (name, mode, commentTokens) => {
  const names = { ...NAMES, ...OWN[name] };
  return {
    ...mode,
    name,
    token(stream, state) {
      const found = mode.token(stream, state);
      if (!found) return null;
      // JSON calls a key "string property".
      if (found.split(' ').includes('property')) return 'typeName';
      const first = found.split(/[ .]/)[0];
      return Object.hasOwn(names, first) ? names[first] : null;
    },
    languageData: { ...mode.languageData, commentTokens },
  };
};

const hash = { line: '#' };

export const MODES = {
  yaml: format('yaml', yaml, hash),
  json: format('json', json, { line: '//', block: { open: '/*', close: '*/' } }),
  toml: format('toml', toml, hash),
  ini: format('ini', properties, { line: ';' }),
  conf: format('conf', properties, hash),
  lua: format('lua', lua, { line: '--', block: { open: '--[[', close: ']]' } }),
  shell: format('shell', shell, hash),
  nginx: format('nginx', nginx, hash),
  xml: format('xml', xml, { block: { open: '<!--', close: '-->' } }),
  dockerfile: format('dockerfile', dockerFile, hash),
};

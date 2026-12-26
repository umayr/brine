'use strict';
const fs = require('node:fs');
const path = require('node:path');

// A run that names its spec files starts only the servers those files use. Each
// server takes about 50 MB, and there are more than thirty.

const tests = path.join(__dirname, '..');

// What a file says, with the helpers it requires.
function text(file, seen = new Set()) {
  if (seen.has(file) || path.basename(file) === 'ports.cjs') return '';
  seen.add(file);
  const said = fs.readFileSync(file, 'utf8');
  const helpers = [...said.matchAll(/require\('(\.[^']+)'\)/g)].map(m => require.resolve(path.resolve(path.dirname(file), m[1])));
  return [said, ...helpers.map(helper => text(helper, seen))].join('\n');
}

// neededServers is the servers that the spec files among args use, or all of
// them where args name anything else, or no file.
function neededServers(servers, args, base, env = process.env) {
  const named = args.filter(arg => /\.spec\.js(:\d+)*$/.test(arg)).map(arg => path.join(tests, path.basename(arg).replace(/(:\d+)+$/, '')));
  if (!named.length || !named.every(file => fs.existsSync(file))) return servers;
  const said = named.map(file => text(file)).join('\n');
  const ports = new Set([...said.matchAll(/test(?:URL|Port)\((\d+)/g)].map(m => base + Number(m[1])));
  for (const [, name] of said.matchAll(/process\.env\.(BRINE_\w+)/g)) {
    const value = env[name] ?? '';
    ports.add(Number(URL.canParse(value) ? new URL(value).port : value));
  }
  return servers.filter(server => ports.has(Number(new URL(server.url).port)));
}

module.exports = { neededServers };

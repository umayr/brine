'use strict';
// Starts the browser tests' servers. Playwright starts its webServer entries one
// after another, so it is given this one program for all of them: it builds each
// Go program once, starts every server at the same time, says so when all of them
// answer, and stops them all when it is stopped or when one of them fails.
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');

const READY = 'all test servers answer';
const START_TIMEOUT = 120000;
const STOP_TIMEOUT = 4000;

const goRun = command => command.match(/^go run (\.\/cmd\/[\w-]+)(?: (.*))?$/);

const running = new Set();
let stopping = false;

function start(program, args, env) {
  const child = spawn(program, args, { stdio: ['ignore', 'ignore', 'inherit'], env });
  running.add(child);
  child.ended = new Promise(resolve => {
    const end = why => { running.delete(child); child.why ??= why; resolve(child.why); };
    child.once('error', error => end(error.message));
    child.once('exit', (code, signal) => end(signal ? `ended by ${signal}` : `exited with code ${code}`));
  });
  return child;
}

async function stopAll() {
  stopping = true;
  const left = [...running];
  for (const child of left) child.kill('SIGTERM');
  const force = setTimeout(() => left.forEach(child => child.kill('SIGKILL')), STOP_TIMEOUT);
  await Promise.all(left.map(child => child.ended));
  clearTimeout(force);
}

function taken(port) {
  return new Promise(resolve => {
    const socket = net.connect(port, '127.0.0.1');
    socket.once('connect', () => { socket.destroy(); resolve(true); });
    socket.once('error', () => resolve(false));
  });
}

// Answering is what Playwright takes for it: any status below 404.
function answers(url) {
  return new Promise(resolve => {
    const request = http.get(url, { agent: false, timeout: 2000 }, response => {
      response.resume();
      resolve(response.statusCode < 404);
    });
    request.once('timeout', () => request.destroy());
    request.once('error', () => resolve(false));
  });
}

async function serve(server, programs) {
  const run = goRun(server.command);
  const [program, ...args] = run
    ? [programs.get(run[1]), ...(run[2] ?? '').split(' ').filter(Boolean)]
    : server.command.split(' ');
  const env = { ...process.env };
  if (programs.has('./cmd/brine')) env.BRINE_CREDENTIAL_FIXTURE_PROGRAM = programs.get('./cmd/brine');
  const child = start(program, args, env);
  const failed = why => new Error(`test server ${server.url} (${server.command}) ${why}`);
  const deadline = Date.now() + START_TIMEOUT;
  while (!stopping) {
    const up = await answers(server.url);
    if (child.why) throw failed(`did not start: it ${child.why}`);
    if (up) break;
    if (Date.now() > deadline) throw failed(`did not answer within ${START_TIMEOUT / 1000} s`);
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  child.ended.then(why => { if (!stopping) console.error(failed(`stopped during the run: it ${why}`).message); });
}

async function build(servers, into) {
  const packages = new Set(servers.map(server => goRun(server.command)?.[1]).filter(Boolean));
  // The credential fixture is a script, which runs Brine itself.
  if (servers.some(server => server.command.includes('credential-browser-fixture'))) packages.add('./cmd/brine');
  if (!packages.size) return new Map();
  const child = start('go', ['build', '-o', into + path.sep, ...packages]);
  const why = await child.ended;
  if (child.exitCode !== 0) throw new Error(`building the test servers (go build ${[...packages].join(' ')}) failed: it ${why}`);
  return new Map([...packages].map(name => [name, path.join(into, path.basename(name))]));
}

async function main() {
  const servers = JSON.parse(process.env.BRINE_TEST_SERVERS);
  delete process.env.BRINE_TEST_SERVERS;
  const into = fs.mkdtempSync(path.join(os.tmpdir(), 'brine-test-servers-'));
  const alive = setInterval(() => {}, 60000);
  let ending;
  const end = code => ending ??= stopAll().then(() => {
    fs.rmSync(into, { recursive: true, force: true });
    clearInterval(alive);
    process.exitCode = code;
  });
  for (const signal of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(signal, () => end(0));
  process.on('exit', () => running.forEach(child => child.kill('SIGKILL')));
  try {
    // A server of another run would answer in place of one of these.
    for (const server of servers) {
      if (await taken(Number(new URL(server.url).port))) {
        throw new Error(`test server ${server.url} (${server.command}) cannot start: something already listens there`);
      }
    }
    const programs = await build(servers, into);
    if (stopping) return;
    await Promise.all(servers.map(server => serve(server, programs)));
    if (!stopping) console.log(READY);
  } catch (error) {
    if (stopping) return;
    console.error(error.message);
    await end(1);
  }
}

if (require.main === module) main();

// The config with its servers, listed in webServer, started by this program.
function startTogether({ webServer: servers, ...config }) {
  return {
    ...config,
    servers,
    webServer: {
      command: 'exec node tests/helpers/start-servers.cjs',
      env: { BRINE_TEST_SERVERS: JSON.stringify(servers) },
      wait: { stdout: new RegExp(READY) },
      gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 },
      // Long enough to build the programs from nothing.
      timeout: 600000,
    },
  };
}

module.exports = { startTogether };

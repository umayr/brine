import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import net from 'node:net';
import test from 'node:test';

const starter = new URL('./helpers/start-servers.cjs', import.meta.url).pathname;
const answering = port => `${process.execPath} -e require('http').createServer((q,s)=>s.end()).listen(${port},'127.0.0.1')`;

const freePort = () => new Promise(resolve => {
  const server = net.createServer().listen(0, '127.0.0.1', () => {
    const { port } = server.address();
    server.close(() => resolve(port));
  });
});
const listens = port => new Promise(resolve => {
  const socket = net.connect(port, '127.0.0.1', () => { socket.destroy(); resolve(true); });
  socket.once('error', () => resolve(false));
});

function run(servers) {
  const child = spawn(process.execPath, [starter], { env: { ...process.env, BRINE_TEST_SERVERS: JSON.stringify(servers) } });
  let out = '', err = '';
  child.stderr.on('data', data => { err += data; });
  const ready = new Promise(resolve => child.stdout.on('data', data => { if ((out += data).includes('all test servers answer')) resolve(); }));
  const ended = new Promise(resolve => child.once('close', code => resolve({ code, err })));
  return { child, ready, ended };
}

test('says when every server answers, and stops them all when stopped', async () => {
  const ports = [await freePort(), await freePort()];
  const { child, ready, ended } = run(ports.map(port => ({ command: answering(port), url: `http://127.0.0.1:${port}/` })));
  await Promise.race([ready, ended.then(({ err }) => assert.fail(err))]);
  for (const port of ports) assert.equal(await listens(port), true);
  child.kill('SIGTERM');
  assert.equal((await ended).code, 0);
  for (const port of ports) assert.equal(await listens(port), false);
});

test('a server that fails to start fails the run, names it and why, and stops the others', async () => {
  const good = await freePort(), bad = await freePort();
  const { ended } = run([
    { command: answering(good), url: `http://127.0.0.1:${good}/` },
    { command: `${process.execPath} -e process.exit(3)`, url: `http://127.0.0.1:${bad}/` },
  ]);
  const { code, err } = await ended;
  assert.equal(code, 1);
  assert.match(err, new RegExp(`127\\.0\\.0\\.1:${bad}/ \\(.*process\\.exit\\(3\\)\\) did not start: it exited with code 3`));
  assert.equal(await listens(good), false);
});

test('a port that something else holds fails the run', async () => {
  const holder = net.createServer();
  await new Promise(resolve => holder.listen(0, '127.0.0.1', resolve));
  const { port } = holder.address();
  const { code, err } = await run([{ command: answering(port), url: `http://127.0.0.1:${port}/` }]).ended;
  holder.close();
  assert.equal(code, 1);
  assert.match(err, /something already listens there/);
});

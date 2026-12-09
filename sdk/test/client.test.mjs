import test from 'node:test';
import assert from 'node:assert/strict';
import { BrineApiError, BrineClient } from '../dist/index.js';

const client = (origin = 'https://brine.example') => new BrineClient({ origin, token: 'secret-token' });

test('lists stacks with bearer authorization and validates fields', async () => {
  const prior = globalThis.fetch;
  globalThis.fetch = async (url, init) => {
    assert.equal(url.href, 'https://brine.example/api/stacks');
    assert.equal(init.headers.Authorization, 'Bearer secret-token');
    assert.equal(init.redirect, 'error');
    return Response.json([{ name: 'demo', entrypoint: 'compose.pkl' }]);
  };
  try { assert.deepEqual(await client().listStacks(), [{ name: 'demo', entrypoint: 'compose.pkl' }]); }
  finally { globalThis.fetch = prior; }
});

test('recipe inventory uses its own endpoint and rejects incomplete metadata', async () => {
  const prior = globalThis.fetch;
  try {
    globalThis.fetch = async (url, init) => {
      assert.equal(url.pathname, '/api/recipes');
      assert.equal(init.redirect, 'error');
      return Response.json(null);
    };
    assert.deepEqual(await client().listRecipes(), []);
    globalThis.fetch = async () => Response.json([{name:'wrong shape',entrypoint:'compose.pkl'}]);
    await assert.rejects(client().listRecipes(), BrineApiError);
  } finally { globalThis.fetch = prior; }
});

test('null means empty and malformed fields are rejected', async () => {
  const prior = globalThis.fetch;
  globalThis.fetch = async () => Response.json(null);
  try { assert.deepEqual(await client().listStacks(), []); }
  finally { globalThis.fetch = prior; }
  globalThis.fetch = async () => Response.json({ stacks: [{ id: 1, name: 'bad' }] });
  try { await assert.rejects(client().listStacks(), BrineApiError); }
  finally { globalThis.fetch = prior; }
});

test('rejects insecure or credential-bearing origins', () => {
  for (const origin of ['http://localhost', 'http://example.com', 'https://user:pass@example.com', 'https://example.com/path']) {
    assert.throws(() => client(origin), TypeError);
  }
  assert.doesNotThrow(() => client('http://127.0.0.1:8080'));
});

test('HTTP errors do not disclose credentials', async () => {
  const prior = globalThis.fetch;
  globalThis.fetch = async () => new Response('secret-token', { status: 503 });
  try {
    await assert.rejects(client().listStacks(), error => error.status === 503 && !error.message.includes('secret-token'));
  } finally { globalThis.fetch = prior; }
});

# @brine/sdk

A small Node.js client for listing stacks and recipe metadata from Brine. Requires Node.js 18 or newer (native `fetch`).

```sh
cd sdk
npm ci && npm pack
# In your script project:
npm install /absolute/path/to/brine/sdk/brine-sdk-0.1.0.tgz
```

```js
import { BrineClient } from '@brine/sdk';

const brine = new BrineClient({
  origin: 'https://brine.example',
  token: process.env.BRINE_TOKEN,
});
const stacks = await brine.listStacks();
console.log(stacks);
```

The origin must be HTTPS; plain HTTP is permitted only for `127.0.0.1` or `::1` loopback development. The client sends the token as a bearer credential and rejects redirects. `listStacks({ signal })` accepts an optional `AbortSignal`:

```js
const stacks = await brine.listStacks({ signal: AbortSignal.timeout(5000) });
```

Stack responses are expected to be an array. Each stack must have string `entrypoint` and `name` fields. A JSON `null` response is deliberately treated as an empty list. HTTP and response-shape failures reject with `BrineApiError`; transport errors are sanitized and do not include credentials. Cancellation propagates the platform abort error.

`listRecipes({ signal })` reads `/api/recipes` and returns `RecipeSummary[]` (slug, name, category, description and creation/update timestamps). It does not fetch recipe bodies. Use a scoped key with `recipes:list`; `stacks:list` alone does not grant this operation.

For a revision-pinned local check that **does not call Brine**, see [offline Procedures](../docs/offline-procedures.md). The offline runner deliberately has no API credential or network; it is not an SDK execution environment.

## Development

```sh
npm install
npm test
npm pack --dry-run
# Exercise the built client against Brine itself, with no real engine socket:
go build -o ../bin/sdk-test-brine ../cmd/brine
node scripts/check-process.mjs ../bin/sdk-test-brine
```

# @brine/sdk

A Node.js (18+) client that lists stacks and recipes from Brine.

```sh
cd sdk && npm ci && npm pack
# in your project:
npm install /absolute/path/to/brine/sdk/brine-sdk-0.1.0.tgz
```

```js
import { BrineClient } from '@brine/sdk';

const brine = new BrineClient({ origin: 'https://brine.example.com', token: process.env.BRINE_TOKEN });
console.log(await brine.listStacks({ signal: AbortSignal.timeout(5000) }));
console.log(await brine.listRecipes());
```

- `origin` must be HTTPS (plain HTTP only for `127.0.0.1` or `[::1]`), with no path or credentials.
- The token is the owner's API token, which can also change Brine: keep it private. Redirects are rejected.
- `listStacks` returns objects with `name` and `entrypoint`. `listRecipes` returns slug, name, category, description and timestamps, not bodies. A `null` response is an empty list.
- HTTP and response-shape errors throw `BrineApiError`; transport errors carry no credentials. Aborting throws the platform's abort error.

## Development

```sh
npm ci && npm test && npm pack --dry-run
# against a real Brine, with no engine:
go build -o ../bin/sdk-test-brine ../cmd/brine
node scripts/check-process.mjs ../bin/sdk-test-brine
```

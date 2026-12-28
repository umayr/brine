// The one place a spec builds a stack's address: its host's name, then its own.
// 'local' is Brine's own machine.
const stackPath = (name, host = 'local') => `/stacks/${host}/${name}`;
const apiStackPath = (name, host = 'local') => `/api/stacks/${host}/${name}`;
const webStackPath = (name, host = 'local') => `/web/stacks/${host}/${name}`;

module.exports = { stackPath, apiStackPath, webStackPath };

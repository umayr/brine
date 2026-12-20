'use strict';
// Every port the browser tests use is BRINE_TEST_PORT_BASE plus a fixed offset.
// The default base, 18000, keeps the ports the suite has always used; another
// base lets a second checkout run the suite at the same time.
const DEFAULT_BASE = 18000;
const MAX_OFFSET = 299;

function portBase() {
  const raw = process.env.BRINE_TEST_PORT_BASE;
  if (raw === undefined || raw === '') return DEFAULT_BASE;
  const base = Number(raw);
  if (!/^\d+$/.test(raw) || base < 1024 || base + MAX_OFFSET > 65535) {
    throw new Error(`BRINE_TEST_PORT_BASE must be a whole number from 1024 to ${65535 - MAX_OFFSET}`);
  }
  return base;
}

function testPort(offset) {
  if (!Number.isInteger(offset) || offset < 0 || offset > MAX_OFFSET) throw new Error(`test port offset ${offset} is out of range`);
  return portBase() + offset;
}

const testURL = (offset, path = '') => `http://127.0.0.1:${testPort(offset)}${path}`;

module.exports = { DEFAULT_BASE, testPort, testURL };

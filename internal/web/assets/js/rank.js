// What the command palette lists for what is typed, in what order. No DOM here: app.js
// gives the things and draws the answer (tests/palette-rank.test.mjs).

// Stacks before containers before what is run before pages.
const KINDS = { stack: 0, container: 1, action: 2 };
const wordStarts = name => [...name.matchAll(/(^|[-_ ./])(?=[^-_ ./])/g)].map(match => match.index + match[1].length);
const letters = (name, query, from) => {
  let at = from;
  for (const letter of query.replace(/ /g, '')) {
    at = name.indexOf(letter, at) + 1;
    if (!at) return false;
  }
  return true;
};

// 0 the name, 1 its start, 2 the start of a word in it, 3 inside it, 4 loosely from the
// start of a word, 5 only by what else it is known by, -1 not at all.
export function tier(name, query, also = '') {
  const n = name.toLowerCase();
  const q = query.toLowerCase().trim().replace(/\s+/g, ' ');
  if (!q) return 0;
  if (n === q) return 0;
  if (n.startsWith(q)) return 1;
  const starts = wordStarts(n);
  if (starts.some(at => n.startsWith(q, at))) return 2;
  if (n.includes(q)) return 3;
  if (starts.some(at => n[at] === q[0] && letters(n, q, at))) return 4;
  const all = `${n} ${also.toLowerCase()}`;
  return also && q.split(' ').every(term => all.includes(term)) ? 5 : -1;
}

// The things that match, best first. On a tie the current page's stack leads; otherwise
// they keep the order given.
export function rank(things, query, current = '') {
  const own = thing => current && thing.stack === current ? 0 : 1;
  return things
    .map(thing => ({ thing, tier: tier(thing.name, query, thing.also) }))
    .filter(found => found.tier >= 0)
    .sort((a, b) => a.tier - b.tier
      || (KINDS[a.thing.kind] ?? 3) - (KINDS[b.thing.kind] ?? 3)
      || own(a.thing) - own(b.thing))
    .map(found => found.thing);
}

// "<action> <stack>" as typed: the actions meant and what is typed of the stack. An
// action may be shortened once something follows it; alone it must be whole.
export function typed(query, verbs) {
  const words = query.toLowerCase().trimStart().split(/\s+/);
  let stack = '';
  const meant = verbs.filter(verb => {
    const size = verb.split(' ').length;
    const head = words.slice(0, size).join(' ');
    const found = words.length > size ? head.length > 1 && verb.startsWith(head) : head === verb;
    if (found) stack = words.slice(size).join(' ').trim();
    return found;
  });
  return meant.length ? { verbs: meant, stack } : null;
}

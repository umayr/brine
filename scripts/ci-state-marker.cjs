'use strict';
// A Brine leaves a state marker on its engine, an empty volume naming its state
// folder, and `dill` refuses an engine that has those of several folders.
// Returns what removes, by name, the markers that are not there yet.
module.exports = docker => {
  const markers = () => docker('volume', 'ls', '-q', '--filter', 'label=dill.state-marker').split(/\s+/).filter(Boolean);
  const before = new Set(markers());
  return () => { for (const name of markers()) if (!before.has(name)) docker('volume', 'rm', name); };
};

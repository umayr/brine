// What format a stack's file is, by its name. The table is for the editor and the
// Compose tab both. It imports nothing, so that app.js does not load the modes.
const EXTENSIONS = {
  pkl: 'pkl', yml: 'yaml', yaml: 'yaml', json: 'json', jsonc: 'json', toml: 'toml',
  ini: 'ini', conf: 'conf', cfg: 'conf', properties: 'conf',
  lua: 'lua', sh: 'shell', bash: 'shell', xml: 'xml', dockerfile: 'dockerfile',
};

// The format of the file at path, or '' for plain text.
export function formatOf(path) {
  const folders = path.toLowerCase().split('/');
  const name = folders.pop();
  if (path === 'PklProject' || path.endsWith('/PklProject')) return 'pkl';
  const dot = name.lastIndexOf('.');
  const found = Object.hasOwn(EXTENSIONS, name.slice(dot + 1)) && dot >= 0 ? EXTENSIONS[name.slice(dot + 1)] : '';
  if (name === 'nginx.conf') return 'nginx';
  // A .conf or a file of no known kind below these is nginx's.
  if ((!found || found === 'conf') && folders.some(f => f === 'nginx' || f === 'conf.d')) return 'nginx';
  if (name === 'dockerfile' || name === 'containerfile' || (!found && /^(dockerfile|containerfile)\./.test(name))) return 'dockerfile';
  return found;
}

// Past these a file is shown without colour, so that it cannot hold up the page.
export const tooLarge = text => text.length > 200_000 || /[^\n]{5001}/.test(text);

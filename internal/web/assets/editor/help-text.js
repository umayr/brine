// The schema's comments, as plain text.
export const plain = doc => (doc || '').replace(/`/g, '').replace(/\s+/g, ' ').trim();
export const helpText = p => plain(p?.doc).split(/(?<=\.) (?=[A-Z"])/)[0] || '';

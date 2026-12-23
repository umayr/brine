// What every part of the editor's help reads: the schema and what the file is
// built on.
import { Facet, StateEffect, StateField } from '@codemirror/state';
import data from '../../../editorschema/schema.json' with { type: 'json' };
import { baseOf, createModel } from './model.js';

export const setModel = StateEffect.define();

export const modelOf = StateField.define({
  create: () => createModel(data),
  update(model, tr) {
    for (const effect of tr.effects) if (effect.is(setModel)) return effect.value;
    return model;
  },
});

// A building block is a piece of a file: entries of services.
export const fragment = Facet.define({ combine: values => values.some(Boolean) });

// Only the head of a file says what it amends and imports.
const look = state => ({ ...baseOf(state.doc.sliceString(0, 8000)), fragment: state.facet(fragment) });

export const fileOf = StateField.define({
  create: look,
  update: (value, tr) => (tr.docChanged ? look(tr.state) : value),
});

export const schemaState = [modelOf, fileOf];

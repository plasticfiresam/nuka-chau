'use strict';

// A single delta process receives source text only for changed documents. All
// dependencies are bundled adapters, never modules from the analyzed project.
const {json} = require('node:stream/consumers');
const kind = process.argv[2];
if (kind !== 'php' && kind !== 'nuxt') throw new Error(`Unknown AST adapter: ${kind}`);
const analyze = require(kind === 'php' ? './php.cjs' : './nuxt.cjs');
const {extract, position} = require('./document.cjs');

function serialize(path, text) {
  const {symbols, defs, refs, lines, summary, error} = extract(analyze, path, text);
  if (error) return {path, error};
  const pos = at => position(lines, at);
  let compact;
  if (kind === 'php' && summary) {
    compact = {
      classes: [...summary.classes].map(([name, info]) => [name, {
        base: info.base,
        methods: [...info.methods],
        properties: [...info.properties]
      }]),
      uses: summary.uses,
      lines: summary.uses.length ? lines : []
    };
  }
  return {
    path, symbols,
    declarations: [...defs].map(([at, keys]) => ({at: pos(at), keys})),
    postings: Object.fromEntries([...refs].map(([key, offsets]) => [key, offsets.map(pos)])),
    summary: compact
  };
}

function link(summaries) {
  const dispatch = new Map();
  const index = require('./php-index.cjs')();
  const keys = new Set();
  for (const [path, summary] of summaries) {
    const classes = new Map(summary.classes.map(([name, info]) => [name, {
      base: info.base,
      methods: new Map(info.methods),
      properties: new Map(info.properties)
    }]));
    index.set(path, {classes, uses: summary.uses});
    for (const [name, info] of classes) {
      for (const method of info.methods.keys()) keys.add(`${name}::${method}`);
    }
  }
  for (const key of keys) {
    const locations = index.references(key);
    if (!locations) continue;
    const postings = [];
    for (const [path, offsets] of locations) {
      const {lines} = summaries.get(path);
      for (const at of offsets) postings.push({path, at: position(lines, at)});
    }
    if (postings.length) dispatch.set(key, postings);
  }
  return Object.fromEntries(dispatch);
}

// stdin may be nonblocking. A project-sized batch spans many pipe buffers;
// wait for EOF instead of reading synchronously between two writes.
json(process.stdin).then(input => {
  const documents = input.changed.map(({path, text}) => serialize(path, text));
  let dispatch;
  if (kind === 'php') {
    const summaries = new Map((input.summaries || []).map(({path, summary}) => [path, summary]));
    for (const doc of documents) {
      if (doc.summary) summaries.set(doc.path, doc.summary);
    }
    dispatch = link(summaries);
  }
  process.stdout.write(JSON.stringify({documents, dispatch}));
});

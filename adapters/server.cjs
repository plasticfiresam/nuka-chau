'use strict';

// Only the documents supplied by the Go host are indexed, including Git
// overlays. Never load code, plugins or dependencies from the target project.
const { createConnection, TextDocumentSyncKind, ResponseError } = require('vscode-languageserver/node');
const { fileURLToPath } = require('node:url');
const { relative, sep } = require('node:path');
const analyze = process.argv[2] === 'php' ? require('./php.cjs') : require('./nuxt.cjs');
const index = analyze.createIndex?.();
const {extract, position} = require('./document.cjs');
const connection = createConnection();
const documents = new Map();
const reverse = new Map();
let root;

connection.onInitialize(params => {
  root = fileURLToPath(params.workspaceFolders[0].uri);
  return {capabilities:{textDocumentSync:TextDocumentSyncKind.Full, documentSymbolProvider:true, referencesProvider:true}};
});

function forget(uri) {
  const doc = documents.get(uri);
  if (!doc) return;
  for (const key of doc.refs.keys()) {
    const locations = reverse.get(key);
    locations.delete(uri);
    if (!locations.size) reverse.delete(key);
  }
  documents.delete(uri);
  index?.delete(uri);
}

function update(uri, text) {
  forget(uri);
  const path = relative(root, fileURLToPath(uri)).split(sep).join('/');
  const {symbols, defs, refs, lines, summary, error} = extract(analyze, path, text);
  if (summary) index?.set(uri, summary);
  for (const [key, offsets] of refs) {
    let locations = reverse.get(key);
    if (!locations) reverse.set(key, locations=new Map());
    locations.set(uri,offsets);
  }
  // Retain offsets and outlines, not parser trees or the entire source text.
  documents.set(uri,{symbols,defs,refs,lines,error});
}

function current(uri) {
  const doc = documents.get(uri);
  if (doc?.error) throw new ResponseError(-32603,doc.error);
  return doc;
}
connection.onDidOpenTextDocument(({textDocument:d}) => update(d.uri,d.text));
connection.onDidChangeTextDocument(({textDocument:d,contentChanges}) => update(d.uri,contentChanges.at(-1).text));
connection.onDidCloseTextDocument(({textDocument:d}) => forget(d.uri));
connection.onDocumentSymbol(({textDocument:d}) => current(d.uri)?.symbols || []);
connection.onReferences(({textDocument:d,position:p}) => {
  const doc = current(d.uri);
  if (!doc) return [];
  const keys = doc.defs.get(doc.lines[p.line]+p.character) || [];
  const result = [];
  for (const key of keys) {
    for (const locations of [reverse.get(key),index?.references(key)]) {
      if (!locations) continue;
      for (const [uri, offsets] of locations) {
        const {lines} = current(uri);
        for (const at of offsets) result.push({uri, range:{start:position(lines, at), end:position(lines, at+1)}});
      }
    }
  }
  return result;
});
connection.listen();

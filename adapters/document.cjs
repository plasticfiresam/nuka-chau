'use strict';

// Positions refer to UTF-16 code units in the original document (including
// the Vue wrapper). Neither adapter keeps the source or parser tree alive.
function position(lines, offset) {
  let lo = 0, hi = lines.length;
  while (lo + 1 < hi) {
    const mid = (lo + hi) >>> 1;
    if (lines[mid] <= offset) lo = mid; else hi = mid;
  }
  return {line: lo, character: offset - lines[lo]};
}

function extract(analyze, path, text) {
  const lines = [0];
  for (let i = text.indexOf('\n'); i >= 0; i = text.indexOf('\n', i + 1)) lines.push(i + 1);
  const range = (start, end) => ({start: position(lines, start), end: position(lines, end)});
  const symbols = [], defs = new Map(), refs = new Map();
  const doc = {path, text, declare(name, kind, start, end, at, keys, parent) {
    const node = {name, kind, range: range(start, end), selectionRange: range(at, at + name.length), children: []};
    (parent ? parent.children : symbols).push(node);
    defs.set(at, keys);
    return node;
  }, use(key, at) {
    if (!key || !Number.isInteger(at)) return;
    let offsets = refs.get(key);
    if (!offsets) refs.set(key, offsets = []);
    offsets.push(at);
  }};
  try {
    const summary = text.trim() ? analyze(doc) : undefined;
    return {symbols, defs, refs, lines, summary};
  } catch (error) {
    return {refs: new Map(), error: `${path}: ${error.message}`};
  }
}

module.exports = {extract, position};

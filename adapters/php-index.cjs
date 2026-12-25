'use strict';

// Parse each changed document once. Cross-file dispatch uses only declarations,
// compact receiver expressions and offsets; no source or parser nodes survive.
module.exports = () => {
  const documents = new Map();
  let reverse = null;
  function rebuild() {
    const classes = new Map(), members = new Map(), types = new WeakMap();
    reverse = new Map();
    for (const summary of documents.values()) for (const [name,info] of summary.classes) {
      // Conflicting declarations cannot identify one receiver unambiguously.
      classes.set(name,classes.has(name) ? null : info);
    }
    function member(receiver, name, field) {
      const key=`${field}:${receiver}::${name}`;
      if (members.has(key)) return members.get(key);
      let owner=receiver, found=null;
      const seen=new Set();
      while (owner && !seen.has(owner)) {
        seen.add(owner);
        const info=classes.get(owner);
        if (!info) break;
        if (info[field].has(name)) { found={owner,type:info[field].get(name)}; break; }
        owner=info.base;
      }
      members.set(key,found);
      return found;
    }
    function result(found, receiver) {
      if (!found) return null;
      switch (found.type) {
        case '@self': return found.owner;
        case '@static': return receiver;
        case '@parent': return classes.get(found.owner)?.base || null;
        default: return found.type;
      }
    }
    function typeOf(expression) {
      if (!expression || typeof expression==='string') return expression;
      if (types.has(expression)) return types.get(expression);
      const receiver=typeOf(expression.call || expression.property);
      const type=receiver ? result(member(receiver,expression.name,expression.call ? 'methods' : 'properties'),expression.late || receiver) : null;
      types.set(expression,type);
      return type;
    }
    for (const [uri,summary] of documents) for (const use of summary.uses) {
      const receiver=typeOf(use.receiver);
      const found=receiver && member(receiver,use.name,'methods');
      if (!found) continue;
      const key=`${found.owner}::${use.name}`;
      let locations=reverse.get(key);
      if (!locations) reverse.set(key,locations=new Map());
      let offsets=locations.get(uri);
      if (!offsets) locations.set(uri,offsets=[]);
      offsets.push(use.at);
    }
  }
  return {
    set(uri, summary) { documents.set(uri,summary); reverse=null; },
    delete(uri) { if (documents.delete(uri)) reverse=null; },
    references(key) {
      if (!reverse) rebuild();
      return reverse.get(key);
    }
  };
};

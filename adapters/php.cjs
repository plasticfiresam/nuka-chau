'use strict';

const PHP = require('php-parser');
const parser = new PHP({parser:{version:'8.4',suppressErrors:true},ast:{withPositions:true}});
const classes = new Set(['class','interface','trait','enum']);
const lower = name => name.replace(/^\\/,'').toLowerCase();
const method = (type, name) => type && `${type}::${name.toLowerCase()}`;
const start = node => node.loc.start.offset;
const end = node => node.loc.end.offset;

module.exports = doc => {
  const tree = parser.parseCode(doc.text,doc.path);
  const summary = {classes:new Map(), uses:[]};
  function scope(nodes, namespace) {
    const aliases = new Map(), expressions = new WeakMap();
    const local = name => lower(namespace ? `${namespace}\\${name}` : name);
    function resolve(name) {
      if (name.startsWith('\\')) return lower(name);
      const [head,...tail] = name.toLowerCase().split('\\');
      if (head==='namespace') return local(tail.join('\\'));
      return aliases.has(head) ? [aliases.get(head),...tail].join('\\') : local(name);
    }
    function declaredType(node) {
      switch (node?.kind) {
        case 'name': return resolve(node.name);
        case 'selfreference': return '@self';
        case 'staticreference': return '@static';
        case 'parentreference': return '@parent';
        case 'typereference': return node.name==='static' ? '@static' : null;
        case 'uniontype': {
          const types = node.types.filter(t => t.kind!=='typereference' || t.name!=='null');
          return types.length===1 ? declaredType(types[0]) : null;
        }
        default: return null;
      }
    }
    for (const n of nodes) {
      if (n.kind!=='usegroup') continue;
      for (const item of n.items) {
        if (item.type || n.type) continue;
        const type = lower(n.name ? `${n.name}\\${item.name}` : item.name);
        aliases.set(item.alias?.name.toLowerCase() || type.split('\\').at(-1),type);
        doc.use(type,start(item));
      }
    }
    function declare(node, kind, key, parent) {
      return doc.declare(node.name.name,kind,start(node),end(node),start(node.name),[key],parent);
    }
    function expression(node, ctx) {
      if (!node) return null;
      if (expressions.has(node)) return expressions.get(node);
      let value = null;
      switch (node.kind) {
        case 'name': value=resolve(node.name); break;
        case 'staticreference': case 'selfreference': value=ctx.type; break;
        case 'parentreference': value=ctx.base; break;
        case 'new': value=expression(node.what,ctx); break;
        case 'variable': value=node.name==='this' ? ctx.type : ctx.vars.get(node.name); break;
        case 'assign': value=expression(node.right,ctx); break;
        case 'call': {
          const call=node.what;
          if (call.offset?.kind==='identifier') {
            const receiver=expression(call.what,ctx);
            if (receiver) {
              value={call:receiver,name:call.offset.name.toLowerCase()};
              // parent:: dispatches on the base but forwards the called class.
              if (call.what.kind==='parentreference') value.late=ctx.type;
            }
          }
          break;
        }
        case 'propertylookup': case 'nullsafepropertylookup':
          if (node.offset?.kind==='identifier') {
            const receiver=expression(node.what,ctx);
            if (receiver) value={property:receiver,name:node.offset.name};
          }
          break;
      }
      expressions.set(node,value || null);
      return value || null;
    }
    function use(receiver, name, at) {
      if (receiver) summary.uses.push({receiver,name:name.toLowerCase(),at});
    }
    function walk(node, ctx) {
      if (!node || typeof node!=='object') return;
      if (Array.isArray(node)) { for (const child of node) walk(child,ctx); return; }
      if (!node.kind || node.kind==='usegroup') return;
      switch (node.kind) {
        case 'namespace': scope(node.children,node.name); return;
        case 'method': case 'function': case 'closure': case 'arrowfunc': {
          if (node.name?.name) {
            if (node.kind==='method') declare(node,6,method(ctx.type,node.name.name),ctx.parent);
            else declare(node,12,'fn:'+local(node.name.name));
          }
          ctx={...ctx,vars:node.kind==='closure' || node.kind==='arrowfunc' ? new Map(ctx.vars) : new Map()};
          for (const p of node.arguments || []) {
            let type=declaredType(p.type);
            if (type==='@self' || type==='@static') type=ctx.type;
            if (type==='@parent') type=ctx.base;
            if (type) ctx.vars.set(p.name.name,type);
          }
          break;
        }
        case 'assign':
          if (node.left.kind==='variable') ctx.vars.set(node.left.name,expression(node.right,ctx));
          break;
        case 'call': {
          const call = node.what;
          if (call.kind==='name') doc.use('fn:'+resolve(call.name),start(call));
          else if (call.offset?.kind==='identifier') use(expression(call.what,ctx),call.offset.name,start(call.offset));
          break;
        }
        case 'new': case 'staticlookup': {
          const type=expression(node.what,ctx);
          if (node.what.kind==='name') doc.use(type,start(node.what));
          if (node.kind==='new') use(type,'__construct',start(node.what));
          break;
        }
        case 'array': {
          // Laravel route actions: [Controller::class, 'show'].
          const [controller, action] = node.items || [];
          const ref=controller?.value;
          if (ref?.kind==='staticlookup' && ref.offset?.name==='class' && action?.value?.kind==='string') {
            use(expression(ref.what,ctx),action.value.value,start(action.value));
          }
          break;
        }
      }
      if (classes.has(node.kind) && node.name?.name) {
        const type=local(node.name.name), base=declaredType(node.extends);
        const info={base,methods:new Map(),properties:new Map()};
        summary.classes.set(type,info);
        ctx={type,base,vars:new Map(),parent:declare(node,5,type)};
        for (const member of node.body) {
          if (member.kind==='method') {
            info.methods.set(member.name.name.toLowerCase(),declaredType(member.type));
            if (member.name.name.toLowerCase()==='__construct') {
              for (const p of member.arguments) if (p.flags) info.properties.set(p.name.name,declaredType(p.type));
            }
          }
          if (member.kind==='propertystatement') for (const p of member.properties) {
            info.properties.set(p.name.name,declaredType(p.type || member.type));
          }
        }
      }
      for (const [field,child] of Object.entries(node)) {
        if (field==='loc' || !child || typeof child!=='object') continue;
        if (['type','extends','implements','traits'].includes(field)) {
          for (const t of Array.isArray(child)?child:[child]) if (t.kind==='name') doc.use(resolve(t.name),start(t));
        }
        walk(child,ctx);
      }
    }
    walk(nodes,{vars:new Map()});
  }
  scope(tree.children,'');
  return summary;
};

module.exports.createIndex = require('./php-index.cjs');

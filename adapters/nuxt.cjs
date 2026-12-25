'use strict';

const ts = require('typescript');
const {parse} = require('@vue/compiler-sfc');
const {posix:path} = require('node:path');
const pascal = text => text.replace(/(?:^|[-_/])([a-zA-Z0-9])/g, (_,c)=>c.toUpperCase());
const moduleName = file => file.replace(/\.(?:[mc]?[jt]sx?)$/, '').replace(/\/index$/, '');
const key = (file, name) => `${file}#${name}`;
const exported = node => node.modifiers?.some(m=>m.kind===ts.SyntaxKind.ExportKeyword);
function eachBinding(name, visit) {
  if (ts.isIdentifier(name)) visit(name);
  else for (const element of name.elements) if (ts.isBindingElement(element)) eachBinding(element.name,visit);
}

// Nuxt 4: ~ is the source directory, ~~ is the repository root. Do not
// attempt to load nuxt.config, execute Vite, or resolve arbitrary npm code.
function resolve(file, spec) {
  if (spec.startsWith('.')) return moduleName(path.join(path.dirname(file),spec));
  if (/^(?:~~|@@)\//.test(spec)) return moduleName(spec.slice(3));
  if (/^[~@]\//.test(spec)) return moduleName('app/'+spec.slice(2));
  if (spec.startsWith('#shared/')) return moduleName(spec.slice(1));
  if (spec==='#components' || spec==='#imports') return spec;
}

module.exports = doc => {
  const file=moduleName(doc.path), vue=file.endsWith('.vue');
  const sfc = vue ? parse(doc.text,{filename:doc.path,sourceMap:false}).descriptor : null;
  const bindings=new Map(), namespaces=new Map(), scripts=[], initializers=new Map();
  const autoImports=/^app\/(?:composables|utils)\//.test(file);
  let component;
  if (vue) {
    const name=path.basename(file,'.vue');
    const keys=[key(file,'default')];
    if (file.startsWith('app/components/')) {
      const segments=file.slice('app/components/'.length,-4).split('/').map(pascal);
      if (segments.at(-1)==='Index') segments.pop();
      const auto=segments.reduce((prefix,part)=>part.startsWith(prefix) ? part : prefix+part,'');
      keys.push(key('#components',auto));
    }
    component=doc.declare(name,5,0,doc.text.length,0,keys);
  }
  const chunks=vue ? [sfc.script,sfc.scriptSetup].filter(Boolean) : [{content:doc.text,loc:{start:{offset:0}}}];
  for (const chunk of chunks) {
    const offset=chunk.loc.start.offset;
    const fileAST=ts.createSourceFile(doc.path,chunk.content,ts.ScriptTarget.Latest,true,doc.path.endsWith('.tsx')?ts.ScriptKind.TSX:ts.ScriptKind.TS);
    scripts.push({fileAST,offset});
    const aliases=new Map(), declarations=new Set(), reexports=[];
    for (const stmt of fileAST.statements) if (ts.isExportDeclaration(stmt) && !stmt.moduleSpecifier) {
      for (const spec of stmt.exportClause?.elements || []) {
        const original=(spec.propertyName||spec.name).text;
        if (!aliases.has(original)) aliases.set(original,[]);
        aliases.get(original).push(spec.name.text);
      }
    }
    const declare=(node, name, kind, isDefault=false, isExported=exported(node))=>{
      if (!name || !ts.isIdentifier(name)) return;
      const id=name.text, local=key(file,id), keys=[local];
      if (isDefault && !vue) keys.push(key(file,'default'));
      if (autoImports && isExported) keys.push(key('#imports',id));
      for (const alias of aliases.get(id) || []) {
        if (alias!==id) keys.push(key(file,alias));
        if (autoImports && alias!=='default' && (alias!==id || !isExported)) keys.push(key('#imports',alias));
      }
      bindings.set(id,local);
      declarations.add(id);
      doc.declare(id,kind,offset+node.getStart(fileAST),offset+node.end,offset+name.getStart(fileAST),keys,component);
    };
    for (const stmt of fileAST.statements) {
      if (ts.isImportDeclaration(stmt)) {
        const source=resolve(doc.path,stmt.moduleSpecifier.text), clause=stmt.importClause;
        if (!clause) continue;
        // External imports shadow similarly named Nuxt auto-imports.
        if (clause.name) bindings.set(clause.name.text,source && key(source,'default'));
        const named=clause.namedBindings;
        if (named && ts.isNamespaceImport(named)) {
          namespaces.set(named.name.text,source);
          bindings.set(named.name.text,undefined);
        }
        for (const spec of named?.elements || []) bindings.set(spec.name.text,source && key(source,(spec.propertyName||spec.name).text));
      } else if (ts.isExportDeclaration(stmt)) {
        reexports.push(stmt);
      } else if (ts.isVariableStatement(stmt)) {
        for (const decl of stmt.declarationList.declarations) {
          if (ts.isIdentifier(decl.name)) {
            declare(decl,decl.name,13,false,exported(stmt));
            continue;
          }
          const positions=[];
          function declareBindings(name) {
            if (ts.isIdentifier(name)) {
              declare(name.parent,name,13,false,exported(stmt));
              positions.push(offset+name.getStart(fileAST));
            } else for (const element of name.elements) if (ts.isBindingElement(element)) {
              const first=positions.length;
              declareBindings(element.name);
              if (element.initializer) initializers.set(element.initializer,positions.slice(first));
            }
          }
          declareBindings(decl.name);
          // One initializer supplies every destructured binding. Its dependencies
          // belong to each leaf, not to an arbitrary first overlapping outline.
          if (decl.initializer) initializers.set(decl.initializer,positions);
        }
      } else if (ts.isFunctionDeclaration(stmt) || ts.isClassDeclaration(stmt) || ts.isTypeAliasDeclaration(stmt) || ts.isInterfaceDeclaration(stmt) || ts.isEnumDeclaration(stmt)) {
        declare(stmt,stmt.name,ts.isFunctionDeclaration(stmt)?12:ts.isClassDeclaration(stmt)?5:11,stmt.modifiers?.some(m=>m.kind===ts.SyntaxKind.DefaultKeyword));
      }
    }
    for (const stmt of reexports) {
      const source=stmt.moduleSpecifier && resolve(doc.path,stmt.moduleSpecifier.text);
      for (const spec of stmt.exportClause?.elements || []) {
        const original=(spec.propertyName||spec.name).text;
        if (!stmt.moduleSpecifier && declarations.has(original)) continue;
        const target=source?key(source,original):!stmt.moduleSpecifier && bindings.get(original);
        if (!target) continue;
        declare(spec,spec.name,12,false,true);
        doc.use(target,offset+spec.getStart(fileAST));
      }
    }
  }
  const use=(name,at)=>doc.use(bindings.has(name)?bindings.get(name):key('#imports',name),at);
  for (const {fileAST,offset} of scripts) {
    const reference=(node,owners,target)=>{
      doc.use(target,offset+node.getStart(fileAST));
      if (owners) for (const at of owners) doc.use(target,at);
    };
    function walk(node,shadow,owners) {
      if (ts.isImportDeclaration(node) || ts.isExportDeclaration(node)) return;
      owners=initializers.get(node) || owners;
      if (ts.isFunctionLike(node) || ts.isBlock(node) || ts.isCatchClause(node)) {
        shadow=new Set(shadow);
        const hide=name=>eachBinding(name,id=>shadow.add(id.text));
        for (const p of node.parameters || []) hide(p.name);
        if (ts.isFunctionExpression(node) && node.name) hide(node.name);
        if (ts.isCatchClause(node) && node.variableDeclaration) hide(node.variableDeclaration.name);
        for (const stmt of node.statements || []) {
          if (ts.isVariableStatement(stmt)) for (const d of stmt.declarationList.declarations) hide(d.name);
          else if ((ts.isFunctionDeclaration(stmt) || ts.isClassDeclaration(stmt)) && stmt.name) hide(stmt.name);
        }
      }
      if (ts.isIdentifier(node) && !shadow.has(node.text)) {
        const parent=node.parent;
        if ((parent.name===node && !ts.isShorthandPropertyAssignment(parent)) || (ts.isBindingElement(parent) && parent.propertyName===node)) {
          if (ts.isPropertyAccessExpression(parent) && ts.isIdentifier(parent.expression) && !shadow.has(parent.expression.text)) {
            const source=namespaces.get(parent.expression.text);
            if (source) reference(node,owners,key(source,node.text));
          }
        } else if (bindings.has(node.text) || /^(use|define|on|format|create)[A-Z]/.test(node.text) || ts.isCallExpression(parent)) {
          reference(node,owners,bindings.has(node.text)?bindings.get(node.text):key('#imports',node.text));
        }
      }
      ts.forEachChild(node,child=>walk(child,shadow,owners));
    }
    walk(fileAST,new Set());
  }
  if (!sfc?.template?.ast) return;
  const scan=ts.createScanner(ts.ScriptTarget.Latest,true);
  function template(node) {
    if (node.type===1) {
      if (node.tagType===1) {
        const name=pascal(node.tag);
        const target=bindings.has(name)?bindings.get(name):key('#components',name.replace(/^Lazy(?=[A-Z])/,'') );
        doc.use(target,node.loc.start.offset+1);
      }
      for (const prop of node.props) if (prop.exp) template(prop.exp);
    } else if (node.type===5) template(node.content);
    else if (node.type===4 && !node.isStatic) {
      scan.setText(node.content);
      let prev;
      for (let token=scan.scan();token!==ts.SyntaxKind.EndOfFileToken;token=scan.scan()) {
        if (token===ts.SyntaxKind.Identifier && prev!==ts.SyntaxKind.DotToken && prev!==ts.SyntaxKind.QuestionDotToken) {
          use(scan.getTokenText(),node.loc.start.offset+scan.getTokenStart());
        }
        prev=token;
      }
    }
    for (const child of node.children || []) template(child);
  }
  template(sfc.template.ast);
};

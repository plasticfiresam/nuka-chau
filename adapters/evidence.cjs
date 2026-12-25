'use strict'

// Inspect only the selected use sites. No filesystem, tsconfig or plugins:
// the checker binds lexical variables in this document, not external types.
function binder(ts, sf) {
  let checker
  return id => {
    if (!checker) {
      const opts = { noLib: true, noResolve: true, allowJs: true, target: ts.ScriptTarget.Latest }
      const host = { getSourceFile: name => name === sf.fileName ? sf : undefined,
        getDefaultLibFileName: () => '', getCurrentDirectory: () => '', getDirectories: () => [],
        fileExists: name => name === sf.fileName, readFile: name => name === sf.fileName ? sf.text : undefined,
        getCanonicalFileName: name => name, useCaseSensitiveFileNames: () => true, getNewLine: () => '\n' }
      checker = ts.createProgram([sf.fileName], opts, host).getTypeChecker()
    }
    if (ts.isShorthandPropertyAssignment(id.parent)) return checker.getShorthandAssignmentValueSymbol(id.parent)
    return checker.getSymbolAtLocation(id)
  }
}

exports.importUses = (ts, sf, stmt, line) => {
  const clause = stmt.importClause
  if (!clause) return []
  const binding = binder(ts, sf)
  const symbols = new Set()
  const add = id => { if (id && binding(id)) symbols.add(binding(id)) }
  add(clause.name)
  const named = clause.namedBindings
  if (named && ts.isNamespaceImport(named)) add(named.name)
  else for (const spec of named?.elements || []) add(spec.name)
  const lines = new Set()
  function visit(n) {
    if (ts.isImportDeclaration(n)) return
    if (ts.isIdentifier(n) && symbols.has(binding(n))) lines.add(line(n.getStart(sf)))
    ts.forEachChild(n, visit)
  }
  visit(sf)
  return [...lines]
}

exports.script = (ts, doc, sf, offset) => {
  const binding = binder(ts, sf)
  const sample = n => doc.sample(offset + n.getStart(sf), offset + n.end)
  function uses(decl) {
    const found = [], seen = new Set(), symbol = binding(decl.name)
    if (!symbol) return found
    function visit(n) {
      if (found.length === 5 || n.end <= decl.end) return
      if (ts.isPropertyAccessExpression(n) && ts.isIdentifier(n.expression) && n.expression.text === decl.name.text &&
          !seen.has(n.name.text) && binding(n.expression) === symbol) {
        const call = ts.isCallExpression(n.parent) && n.parent.expression === n
        found.push({ operation: call ? 'call' : 'read', ...sample(call ? n.parent : n) })
        seen.add(n.name.text)
      }
      ts.forEachChild(n, visit)
    }
    visit(decl.parent.parent.parent)
    return found
  }
  function field(ctor, slot) {
    const p = ctor.parameters[slot - 1]
    if (!p || !ts.isIdentifier(p.name) || p.dotDotDotToken) return
    function location(name, assignment) {
      return { name: name.text, at: sf.getLineAndCharacterOfPosition(name.getStart(sf)), ...sample(assignment) }
    }
    if (ts.isParameterPropertyDeclaration(p, ctor)) return location(p.name, p)
    for (const stmt of ctor.body?.statements || []) {
      if (!ts.isExpressionStatement(stmt)) continue
      const e = stmt.expression
      if (ts.isBinaryExpression(e) && e.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
          ts.isPropertyAccessExpression(e.left) && e.left.expression.kind === ts.SyntaxKind.ThisKeyword &&
          ts.isIdentifier(e.right) && e.right.text === p.name.text) return location(e.left.name, stmt)
    }
  }
  for (const s of doc.sites) {
    const at = s.offset - offset
    if (at < 0 || at >= sf.text.length) continue
    let n = ts.getTokenAtPosition(sf, at)
    const out = s.result
    if (s.slot) {
      while (n && !ts.isClassLike(n)) n = n.parent
      const bodies = n?.members.filter(m => ts.isConstructorDeclaration(m) && m.body)
      if (bodies?.length === 1) out.field = field(bodies[0], s.slot)
      continue
    }
    if (s.source) {
      while (n && !ts.isFunctionLike(n) && !ts.isVariableDeclaration(n) && !ts.isClassLike(n)) n = n.parent
      if (!n) continue
      const fn = n.initializer && ts.isFunctionLike(n.initializer) ? n.initializer : n
      if (fn.body && !Array.isArray(fn.body)) out.signature = doc.sample(offset + n.getStart(sf), offset + fn.body.getStart(sf)).text
      const calls = new Set()
      function visit(m) {
        if (calls.size === 5) return
        if (ts.isCallExpression(m) || ts.isNewExpression(m)) calls.add(sample(m.expression).text)
        ts.forEachChild(m, visit)
      }
      visit(n)
      if (calls.size) out.calls = [...calls]
      continue
    }
    for (let child = n, p = n.parent; p; child = p, p = p.parent) {
      if (ts.isImportDeclaration(p)) out.operation = 'import'
      else if (ts.isCallExpression(p) || ts.isNewExpression(p)) {
        if (child === p.expression) out.operation ||= 'call'
        else if (!out.argument) {
          const slot = p.arguments?.indexOf(child) ?? -1
          if (slot >= 0) {
            out.argument = { callee: sample(p.expression).text, position: slot + 1 }
            if (ts.isNewExpression(p) && ts.isIdentifier(p.expression) && !p.arguments.slice(0, slot + 1).some(ts.isSpreadElement)) {
              out.constructorAt = sf.getLineAndCharacterOfPosition(p.expression.getStart(sf))
            }
          }
        }
      } else if (ts.isConditionalExpression(p) && child === p.condition ||
          (ts.isIfStatement(p) || ts.isWhileStatement(p) || ts.isSwitchStatement(p)) && child === p.expression) out.operation = 'condition'
      else if (ts.isReturnStatement(p) || ts.isArrowFunction(p) && p.body === child && !ts.isBlock(child)) out.operation ||= 'return'
      else if (ts.isPropertyAccessExpression(p)) out.operation ||= 'read'
      else if (ts.isVariableDeclaration(p) && ts.isIdentifier(p.name) && child === p.initializer) {
        out.operation ||= 'assignment'
        if (ts.isCallExpression(child) && child.expression.getStart(sf) <= at && at < child.expression.end) out.uses = uses(p)
      }
      if (ts.isFunctionLike(p) || ts.isStatement(p)) break
    }
    if (!out.operation && out.argument) out.operation = 'argument'
  }
}

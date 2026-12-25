'use strict'

// Coordinates are offsets in the original document, including the SFC wrapper.
// Shapes are compared, not executed or type-evaluated. Only an identical parse
// AND identical non-layout tokens may remove a file from the impact frontier.
const { createConnection } = require('vscode-languageserver/node')
const connection = createConnection()
connection.onInitialize(() => ({ capabilities: {} }))
connection.onRequest('nuka/compare', ({ path, before, after }) => {
  try {
    return compare(parse(path, before), parse(path, after))
  } catch (e) {
    return { kind: 'unknown', reason: e.message }
  }
})
connection.onRequest('nuka/evidence', ({ path, text, sites }) => {
  const doc = parse(path, text, sites)
  return doc.sites.map(s => s.result)
})
connection.listen()

function parse(path, text, sites) {
  const lines = [0]
  for (let i = text.indexOf('\n'); i !== -1; i = text.indexOf('\n', i + 1)) lines.push(i + 1)
  function line(at) {
    let l = 0, r = lines.length
    while (l + 1 < r) {
      const m = (l + r) >> 1
      if (lines[m] <= at) l = m
      else r = m
    }
    return l + 1
  }
  function sample(at, end) {
    const raw = text.slice(at, end).trimEnd()
    return { line: line(at), text: raw.length > 220 ? raw.slice(0, 219) + '…' : raw }
  }
  const doc = { text, line, sample, shapes: [], facts: new Map(), units: [],
    sites: sites?.map(s => ({ ...s, offset: lines[s.line - 1] + s.column - 1, result: {} })),
    fact(kind, symbol, start, end, shape, uses) {
      if (sites) return
      const key = `${kind}:${symbol}`
      if (!this.facts.has(key)) this.facts.set(key, [])
      this.facts.get(key).push({ kind, symbol, start, end, shape, uses })
    },
    unit(start, end, shape) {
      // A Git target has only line precision. Don't mask a line shared with
      // another statement, or a method nested inside a changed declaration.
      const first = line(start), last = line(end)
      if (!text.slice(lines[first - 1], start).trim() && !text.slice(end, lines[last]).trim()) {
        this.units.push({ first, last, shape })
      }
    },
  }
  if (path.endsWith('.vue')) vue(doc, path)
  else if (path.endsWith('.php')) php(doc)
  else script(doc, path, text, 0)
  return doc
}

function compare(a, b) {
  if (a.shapes.length === b.shapes.length && a.shapes.every((v, i) => v === b.shapes[i])) {
    return { kind: 'formatting' }
  }
  const effects = [], oldUses = [], newUses = []
  let truncated = false
  for (const key of new Set([...a.facts.keys(), ...b.facts.keys()])) {
    const old = a.facts.get(key) || [], next = b.facts.get(key) || []
    let l = 0, i = old.length, j = next.length
    while (l < i && l < j && old[l].shape === next[l].shape) l++
    while (l < i && l < j && old[i - 1].shape === next[j - 1].shape) { i--; j-- }
    for (let k = l; k < Math.max(i, j); k++) {
      const left = k < i && old[k], right = k < j && next[k]
      if (left && right && left.shape === right.shape) continue
      if (left?.uses) oldUses.push(...left.uses())
      if (right?.uses) newUses.push(...right.uses())
      if (effects.length >= 8) { truncated = true; continue }
      const { kind, symbol } = left || right
      effects.push({ kind, symbol, before: left ? a.sample(left.start, left.end) : undefined,
        after: right ? b.sample(right.start, right.end) : undefined })
    }
  }
  if (!effects.length) effects.push({ kind: 'implementation' })
  const result = { kind: 'modified', effects, truncated, oldUses, newUses }
  // Mask whole unchanged top-level declarations only at the same ordinal.
  // Reordering initializers can itself change program behavior.
  if (a.units.length === b.units.length) {
    for (let i = 0; i < a.units.length; i++) {
      if (a.units[i].shape !== b.units[i].shape) continue
      for (const [key, unit] of [['oldSkip', a.units[i]], ['newSkip', b.units[i]]]) {
        (result[key] ??= []).push({ first: unit.first, last: unit.last })
      }
    }
  }
  return result
}

function script(doc, path, text, offset) {
  const ts = require('typescript')
  const sf = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true)
  if (sf.parseDiagnostics.length) throw Error(`Syntax error at line ${doc.line(offset + sf.parseDiagnostics[0].start)}`)
  if (doc.sites) {
    return require('./evidence.cjs').script(ts, doc, sf, offset)
  }
  // Include the parse hierarchy (notably return + ASI), raw literals, JSX
  // whitespace, modifiers and comments/directives. Do not normalize strings.
  const tokens = []
  const shape = from => tokens.slice(from).join('')
  let cursor = 0
  function visit(n, scope) {
    const begin = tokens.length
    tokens.push('(' + n.kind + ':')
    if (ts.isToken(n)) {
      const start = ts.isJsxText(n) ? n.pos : n.getStart(sf)
      const trivia = text.slice(cursor, start).trim()
      if (trivia) tokens.push(JSON.stringify(trivia))
      tokens.push(JSON.stringify(text.slice(start, n.end)), ')')
      cursor = n.end
      return
    }
    const named = ts.isFunctionLike(n) || ts.isClassLike(n) || ts.isVariableDeclaration(n) || ts.isInterfaceDeclaration(n) || ts.isTypeAliasDeclaration(n)
    if (named && n.name) scope = scope ? scope + '.' + n.name.getText(sf) : n.name.getText(sf)
    const fact = (kind, part = n, key = shape(begin)) => doc.fact(kind, scope, offset + part.getStart(sf), offset + part.end, key)
    for (const child of n.getChildren(sf)) {
      if (child.kind >= ts.SyntaxKind.FirstJSDocNode && child.kind <= ts.SyntaxKind.LastJSDocNode) continue
      const mark = tokens.length
      if (ts.isFunctionLike(n) && child === n.body) {
        doc.fact('signature', scope, offset + n.getStart(sf), offset + child.getStart(sf), shape(begin))
      }
      visit(child, scope)
      if (child === n.expression && (ts.isIfStatement(n) || ts.isWhileStatement(n) || ts.isDoStatement(n) || ts.isSwitchStatement(n)) ||
          child === n.condition && (ts.isConditionalExpression(n) || ts.isForStatement(n))) fact('condition', child, shape(mark))
      if (ts.isArrowFunction(n) && child === n.body && !ts.isBlock(child)) fact('return', child, shape(mark))
      if (ts.isVariableDeclaration(n) && child === n.initializer && !ts.isFunctionLike(child)) fact('value', child, shape(mark))
    }
    tokens.push(')')
    if (ts.isReturnStatement(n)) fact('return')
    else if (ts.isThrowStatement(n)) fact('throw')
    else if (ts.isCallExpression(n) || ts.isNewExpression(n)) fact('call')
    else if (ts.isImportDeclaration(n)) {
      doc.fact('import', scope, offset + n.getStart(sf), offset + n.end, shape(begin),
        () => require('./evidence.cjs').importUses(ts, sf, n, at => doc.line(offset + at)))
    } else if (ts.isExportDeclaration(n)) fact('import')
    else if (ts.isInterfaceDeclaration(n) || ts.isTypeAliasDeclaration(n) || ts.isFunctionLike(n) && !n.body) fact('signature')
    else if (ts.isBinaryExpression(n)) {
      if (ts.isAssignmentOperator(n.operatorToken.kind)) fact('assignment')
      else if ([ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(n.operatorToken.kind)) fact('condition')
    }
    if (n.parent === sf && (ts.isFunctionDeclaration(n) || ts.isClassDeclaration(n) || ts.isVariableStatement(n))) {
      doc.unit(offset + n.getStart(sf), offset + n.end, shape(begin))
    }
  }
  visit(sf, '')
  doc.shapes.push(tokens.join(''))
}

function vue(doc, path) {
  const { descriptor: d, errors } = require('@vue/compiler-sfc').parse(doc.text, { filename: path, sourceMap: false })
  if (errors.length) throw Error('Invalid Vue SFC: ' + (errors[0].message || errors[0]))
  const scripts = [d.script, d.scriptSetup].filter(Boolean).sort((a, b) => a.loc.start.offset - b.loc.start.offset)
  let previous = 0
  for (const block of scripts) {
    const lang = block.lang || 'js'
    if (!/^(?:js|jsx|ts|tsx)$/.test(lang)) throw Error('Unsupported Vue script language: ' + lang)
    doc.shapes.push(doc.text.slice(previous, block.loc.start.offset))
    script(doc, path + '.' + lang, block.content, block.loc.start.offset)
    previous = block.loc.end.offset
  }
  // Template text, style, custom blocks and even wrapper attributes may be
  // significant to a plugin. Preserve them verbatim rather than guessing.
  doc.shapes.push(doc.text.slice(previous))
  for (const block of [d.template, ...d.styles].filter(Boolean)) {
    const { start, end } = block.loc
    doc.fact(block.type, '', start.offset, end.offset, block.content)
    for (const s of doc.sites || []) {
      if (s.offset >= start.offset && s.offset < end.offset) s.result.operation = block.type
    }
  }
}

function php(doc) {
  const Parser = require('php-parser')
  const ast = new Parser({ parser: { version: '8.4', extractDoc: true }, ast: { withPositions: true } }).parseCode(doc.text)
  const shape = n => JSON.stringify(n, (k, v) => k === 'loc' ? undefined : v)
  const sensitive = /\b(?:__LINE__|__halt_compiler)\b/i.test(doc.text)
  if (!doc.sites) {
    doc.shapes.push(shape(ast))
    if (sensitive) doc.shapes.push(doc.text)
  }
  function visit(n, scope, parents) {
    if (!n?.kind || !n.loc) return
    const start = n.loc.start.offset, end = n.loc.end.offset
    const fn = n.kind === 'method' || n.kind === 'function'
    if ((fn || n.kind === 'class' || n.kind === 'interface' || n.kind === 'trait') && n.name?.name) {
      scope = scope ? scope + '.' + n.name.name : n.name.name
    }
    if (doc.sites) {
      for (const s of doc.sites) {
        if (s.offset < start || s.offset >= end) continue
        if (s.source && fn) s.result.signature = doc.sample(start, n.body?.loc.start.offset ?? end).text
        if (n.kind === 'call' || n.kind === 'new') {
          const slot = n.arguments?.findIndex(a => a.loc.start.offset <= s.offset && s.offset < a.loc.end.offset)
          if (slot >= 0) s.result.argument = { callee: doc.sample(n.what.loc.start.offset, n.what.loc.end.offset).text, position: slot + 1 }
          else s.result.operation = 'call'
        }
        if (n.kind === 'return' || n.kind === 'throw' || n.kind === 'assign') s.result.operation = n.kind
        if (n.test?.loc && n.test.loc.start.offset <= s.offset && s.offset < n.test.loc.end.offset) s.result.operation = 'condition'
        if (n.kind === 'propertylookup' && !s.result.operation) s.result.operation = 'read'
      }
    } else {
      if (fn) doc.fact('signature', scope, start, n.body?.loc.start.offset ?? end, shape({ ...n, body: null }))
      if (n.test?.loc) doc.fact('condition', scope, n.test.loc.start.offset, n.test.loc.end.offset, shape(n.test))
      const kind = { return: 'return', throw: 'throw', assign: 'assignment', call: 'call', new: 'call', usegroup: 'import' }[n.kind]
      if (kind) doc.fact(kind, scope, start, end, shape(n))
      if (!sensitive && n.kind === 'function' && ['program', 'namespace'].includes(parents)) doc.unit(start, end, shape(n))
    }
    for (const [key, value] of Object.entries(n)) {
      if (key === 'loc' || !value) continue
      if (Array.isArray(value)) { for (const child of value) visit(child, scope, n.kind) }
      else if (value.kind) visit(value, scope, n.kind)
    }
  }
  visit(ast, '', '')
}

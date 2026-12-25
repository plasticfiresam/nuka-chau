'use strict';

const $ = id => document.getElementById(id);
const basename = path => path.split('/').pop();
const tint = level => 'tint' + Math.min(level, 3);
const tools = document.querySelector('.tools');
const viewport = $('viewport');
const tree = $('tree');
const fileNodes = new Map();
let snapshot, model, rankedFiles = [], view = 'files', unlimited = false;
let project, feed, depth, manual, sources = [], files = [], selected, nodes = [];
let zoom = 1, minZoom = .3, autoFit = true, vertical = false, layout, previousShape = '';

function el(tag, cls, text) {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text !== undefined) node.textContent = text;
  return node;
}

async function get(path) {
  const response = await fetch(path);
  if (!response.ok) throw new Error(await response.text());
  return response.json();
}

function status(text, busy) {
  $('status').textContent = text;
  $('status').classList.toggle('busy', busy);
}

function setMode(useSymbol) {
  manual = useSymbol;
  $('git').setAttribute('aria-pressed', !manual);
  $('manual').setAttribute('aria-pressed', manual);
  $('basis').hidden = manual;
  $('query').hidden = !manual;
}

async function loadSymbols(name = '') {
  const input = $('file').value.trim();
  const select = $('symbol');
  select.replaceChildren(new Option('Весь файл', ''));
  select.disabled = true;
  if (!input || /[:#]/.test(input)) {
    if (input) select.options[0].text = 'По указанной позиции';
    return;
  }
  if (!project.files.includes(input)) return;
  try {
    const symbols = await get('/api/symbols?' + new URLSearchParams({file: input}));
    if (input !== $('file').value.trim()) return;
    select.replaceChildren(new Option('Весь файл', ''));
    for (const sym of symbols) select.add(new Option(`${sym.symbol}  ·  ${sym.line}`, sym.symbol));
    select.value = name;
    if (select.selectedIndex < 0) select.selectedIndex = 0;
    select.disabled = !symbols.length;
  } catch (error) {
    if (input === $('file').value.trim()) select.options[0].text = error.message;
  }
}

function showTarget(input) {
  const [file, name] = input.split('#');
  $('file').value = file;
  loadSymbols(name);
}

function useManual() {
  if (manual) return $('file').focus();
  setMode(true);
  if (sources.length) connect();
  else {
    feed?.close();
    clearView('Выберите точку анализа', 'Укажите файл, строку или символ. Менять код для этого не нужно.');
    status('Выбор точки', true);
    $('file').focus();
  }
}

$('manual').onclick = $('choose').onclick = useManual;
$('git').onclick = () => { setMode(false); connect(); };
$('file').oninput = () => loadSymbols();
$('file').onfocus = async () => {
  try { setPaths((await get('/api/project')).files); } catch { status('Нет связи', true); }
};
function submitTarget(append) {
  const file = $('file').value.trim();
  if (!file) return $('file').focus();
  const target = file + ($('symbol').value ? '#' + $('symbol').value : '');
  if (!append) sources = [target];
  else if (!sources.includes(target)) sources.push(target);
  selected = null;
  connect();
}
$('query').onsubmit = event => { event.preventDefault(); submitTarget(false); };
$('addSource').onclick = () => submitTarget(true);

function renderSeeds() {
  const list = $('seeds');
  list.hidden = sources.length < 2;
  list.replaceChildren();
  if (list.hidden) return;
  sources.forEach((source,index) => {
    const remove = el('button','seed');
    remove.type = 'button';
    remove.append(el('span','',source),el('b','','×'));
    remove.title = 'Убрать: ' + source;
    remove.onclick = () => {
      sources.splice(index,1);
      showTarget(sources[0]);
      connect();
    };
    list.append(remove);
  });
}
function setPaths(paths) {
  project.files = paths;
  $('paths').replaceChildren(...paths.map(p => new Option(p, p)));
}

function changeDepth(delta) {
  depth = Math.max(0, depth + delta);
  $('depth').value = unlimited ? 'все' : depth;
  $('shallower').disabled = unlimited || depth === 0;
  $('deeper').disabled = unlimited;
  $('unlimited').setAttribute('aria-pressed', unlimited);
  if (!manual || sources.length) connect();
}
$('shallower').onclick = () => changeDepth(-1);
$('deeper').onclick = () => changeDepth(1);

$('unlimited').onclick = () => { unlimited = !unlimited; changeDepth(0); };
$('view').onchange = () => {
  view = $('view').value;
  $('heading').textContent = view === 'tree' ? 'Дерево влияния' : 'Граф влияния';
  const url = new URL(location.href);
  url.searchParams.set('view', view);
  history.replaceState(null, '', url);
  if (files.length) {
    autoFit = true;
    draw();
  }
};

function connect() {
  feed?.close();
  renderSeeds();
  const params = new URLSearchParams({depth:unlimited ? 'all' : depth});
  if (manual) for (const input of sources) params.append('from', input);
  history.replaceState(null, '', '?' + params + '&view=' + view);
  status('Анализ…', true);
  feed = new EventSource('/api/events?' + params);
  feed.onerror = () => status('Переподключение…', true);
  feed.onmessage = event => {
    const result = JSON.parse(event.data);
    $('warnings').hidden = !result.warnings?.length;
    $('warnings').textContent = (result.warnings || []).join(' · ');
    status('Наблюдение', false);
    const time = new Date().toLocaleTimeString('ru-RU');
    $('timing').textContent = result.error ? '' : `${time}  ·  ${result.latencyMs || result.elapsedMs} мс`;
    $('timing').title = result.latencyMs ? 'От первого события до готового графа' : 'Время анализа';
    if (result.error) return clearView('Не удалось построить граф', result.error);
    if (!result.files.length) return clearView('Нет изменений в исходниках',
      `Сохраните файл в ${project.name} — граф появится автоматически. Или выберите символ, чтобы оценить влияние заранее.`);
    snapshot = result;
    files = result.files;
    rankedFiles = [...files].sort((a,b) => a.level-b.level || (b.score||0)-(a.score||0));
    $('message').hidden = true;
    tools.hidden = $('details').hidden = false;
    renderLegend();
    renderList();
    draw();
  };
}

function clearView(title, note) {
  files = rankedFiles = []; nodes = []; previousShape = '';
  selected = layout = model = snapshot = null;
  $('overview').textContent = '';
  fileNodes.clear();
  $('warnings').hidden = true;
  tree.replaceChildren();
  $('legend').replaceChildren();
  $('surface').style.cssText = '';
  $('message').hidden = false;
  $('headline').textContent = title;
  $('note').textContent = note;
  $('choose').hidden = manual;
  tools.hidden = $('details').hidden = true;
  renderList();
}

function renderLegend() {
  const counts = [0, 0, 0];
  for (const f of files) counts[Math.min(2, f.level)]++;
  $('legend').replaceChildren(...['Источники', 'Прямое', 'Косвенное'].map((label, i) => {
    const item = el('span', tint(i), label);
    item.append(el('b', '', counts[i]));
    return item;
  }));
}

function renderList() {
  $('count').textContent = files.length;
  const q = $('filter').value.toLowerCase();
  const list = $('files');
  list.replaceChildren();
  for (const f of rankedFiles) {
    if (!f.path.toLowerCase().includes(q)) continue;
    const item = el('button', tint(f.level));
    item.title = item.dataset.path = f.path;
    item.classList.toggle('active', f.path === selected?.path);
    const name = el('strong', '', basename(f.path));
    if (f.path.includes('/')) name.append(el('small', '', f.path.slice(0, f.path.lastIndexOf('/'))));
    item.append(el('span', 'badge', 'L' + f.level), name);
    if (f.score) {
      const score = el('span','score',f.score);
      score.title = `Баллы влияния · источников: ${f.contributors.length}`;
      item.append(score);
    }
    item.onclick = () => selectNode(fileNodes.get(f.path), true);
    list.append(item);
  }
  if (!list.childElementCount) list.append(el('p', '', files.length ? 'Нет совпадений' : 'Нет файлов'));
}
$('filter').oninput = renderList;

// The list shows one shortest path per file. A card, however, represents a
// specific step on a route, not necessarily that file's shortest path.
function forest() {
  const roots = new Map();
  fileNodes.clear();
  for (const file of files) {
    let branch = roots, parent;
    const steps = file.chain || [file];
    for (const [i, step] of steps.entries()) {
      if (step.path === parent?.path) continue; // keep local calls in the evidence panel
      const key = parent ? JSON.stringify([step, file.revision]) : step.path;
      let node = branch.get(key);
      if (!node) {
        node = {key, path:step.path, parent, children:new Map(), file, end:i + 1};
        branch.set(key, node);
      }
      parent = node;
      branch = node.children;
    }
    fileNodes.set(file.path, parent);
  }
  return roots;
}

function draw() {
  const W = project.qualified ? 242 : 214, H = project.qualified ? 98 : 79;
  model = view === 'tree' ? null : projectNetwork(snapshot,view,fileNodes);
  const roots = model ? null : forest();
  const byPath = new Map(files.map(f => [f.path,f]));
  tree.classList.toggle('graph', !!model);
  let row = 0, lastRow = 0, lastLevel = 0;
  nodes = [];
  function place(node, level) {
    const top = row;
    node.level = level;
    node.rank = level;
    nodes.push(node);
    if (!node.children.size) row++;
    for (const child of node.children.values()) place(child, level + 1);
    node.row = (top + row - 1) / 2;
    lastLevel = Math.max(lastLevel, level);
    lastRow = Math.max(lastRow, node.row);
  }
  if (model) {
    ({nodes,lastLevel,lastRow} = model);
    $('overview').textContent = `Узлов: ${nodes.length} · Связей: ${model.links.length}`;
  } else {
    for (const root of roots.values()) { place(root, 0); row += .25; }
    $('overview').textContent = '';
  }
  const gutter = model?.links.some(e => e.to.rank <= e.from.rank) ? 36 : 0;
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  function bounds(columns, rows, gap) {
    const dx = W + gap, dy = H + (gutter ? 52 : 31);
    return {dx, dy, gutter, width:W + dx * columns + gutter*2, height:H + dy * rows + gutter*2};
  }
  layout = {W, H, svg, across:bounds(lastLevel, lastRow, 66), down:bounds(lastRow, lastLevel, 24)};
  tree.replaceChildren(svg);
  if (model) drawLinks(svg,model.links);
  for (const n of nodes) {
    if (n.parent) {
      n.edge = document.createElementNS(svg.namespaceURI, 'path');
      svg.append(n.edge);
    }
    const card = n.card = el('button', `node ${tint(n.level)}`);
    card.classList.toggle('parent', !!n.children?.size);
    card.classList.toggle('root', !!n.root);
    card.classList.toggle('boundary', !!n.boundary);
    card.style.cssText = `width:${W}px;height:${H}px`;
    const top = el('span', 'top');
    const file = byPath.get(n.path);
    const title = view === 'folders' ? n.group : n.path;
    top.append(el('span', 'badge', 'L' + n.level), el('strong', 'name', basename(title)));
    if (file.score && view !== 'folders') top.append(el('span','score',file.score));
    const bottom = el('span', 'bottom');
    const at = model ? n.members.find(v=>v.symbol) || n.members[0] : n.level ? n.file.chain[n.end - 1] : n.file.sources?.[0];
    const via = model ? n.incoming[0]?.sites[0].via : at?.via;
    const extra = (model ? n.members.length : n.file.sources?.length || 0) - 1;
    const label = view === 'folders' ? `${new Set(n.members.map(v=>v.file)).size} файл(ов)` :
      at?.symbol || (n.level ? 'Импорт / ссылка' : 'Файл');
    bottom.append(el('span', 'fn', label), el('span', 'num', n.revision || (extra > 0 ? `+${extra}` : at?.line ? `:${at.line}` : '')));
    if (project.qualified) {
      const row = el('span', 'scope');
      row.append(el('b', '', n.path.split('/')[0]), el('span', '', via || ''));
      card.append(row);
    }
    card.append(top, bottom);
    card.title = [title, label, via, n.boundary && 'Граница глубины'].filter(Boolean).join(' · ');
    card.onclick = () => selectNode(n);
    tree.append(card);
  }
  const shape = nodes.map(n => `${n.path}:${n.rank}:${n.row}`).join('|');
  if (shape !== previousShape) autoFit = true;
  previousShape = shape;
  scale();
  // Preserve the selected branch on a new watcher snapshot, falling back
  // to the file's shortest route only if this branch has disappeared.
  function restore(n) {
    return n.parent ? restore(n.parent)?.children.get(n.key) : roots.get(n.key);
  }
  const prior = selected && (model ? model.groups.get(selected.key) : selected.file && restore(selected));
  selectNode(prior || fileNodes.get(selected?.path) || nodes[0]);
}

const changeLabels = {
  added:'Новый файл', deleted:'Файл удалён', formatting:'Только форматирование · без распространения',
  modified:'Изменение AST', unknown:'Семантика неизвестна', signature:'Сигнатура',
  return:'Возврат', condition:'Условие', call:'Вызов', import:'Импорт / экспорт',
  assignment:'Присваивание', value:'Значение', throw:'Исключение', implementation:'Реализация',
  template:'Шаблон', style:'Стили',
};

function showChange(credits, change) {
  credits.append(el('b','',changeLabels[change.kind]));
  if (change.reason) credits.append(el('span','',change.reason));
  for (const effect of change.effects || []) {
    const location = effect.after || effect.before;
    const label = [changeLabels[effect.kind],effect.symbol,location && ':' + location.line].filter(Boolean).join(' ');
    const item = el('span','credit',label);
    item.title = [effect.before && '− ' + effect.before.text,effect.after && '+ ' + effect.after.text].filter(Boolean).join('\n');
    credits.append(item);
  }
  if (change.truncated) credits.append(el('span','','…'));
}

function selectNode(active, focus = false) {
  selected?.card.classList.remove('active');
  if (selected?.incoming) {
    for (const link of selected.incoming) link.line.classList.remove('selected');
    for (const link of selected.outgoing.values()) link.line.classList.remove('selected');
  }
  for (let n = selected; n?.parent; n = n.parent) n.edge.classList.remove('selected');
  selected = active;
  active.card.classList.add('active');
  for (let n = active; n.parent; n = n.parent) n.edge.classList.add('selected');
  if (focus) {
    // At overview scale a large project can be smaller than a pixel per
    // label. A selection from the list should still be immediately legible.
    if (zoom < .6) changeZoom(1);
    else reveal(active);
  }
  const {path, file:f, level} = active;
  for (const btn of $('files').children) btn.classList.toggle('active', btn.dataset.path === path);
  const credits = $('credits');
  credits.replaceChildren();
  const impact = view !== 'folders' && files.find(item=>item.path===path);
  const change = impact && snapshot.changes?.find(item=>item.path===path);
  credits.hidden = !impact?.score && !change;
  if (change) showChange(credits,change);
  if (impact?.score) {
    credits.append(el('b','',`Влияние на файл: ${impact.score}`));
    for (const c of impact.contributors) {
      const item = el('button','credit',`+${c.points} · ${basename(c.path)} · L${c.level}`);
      item.title = c.path;
      item.onclick = () => selectNode(fileNodes.get(c.path), true);
      credits.append(item);
    }
  }
  if (model) return graphDetails(active,model,view);
  $('detailTitle').textContent = level ? 'Цепочка влияния' : 'Исходная точка';
  $('revision').textContent = f.revision ? 'Версия: ' + f.revision : '';
  const parts = f.chain || f.sources || [f];
  const count = level ? active.end : parts.length;
  const chain = $('chain');
  chain.replaceChildren();
  for (let i = 0; i < count; i++) {
    const p = parts[i];
    if (i && level) {
      const arrow = el('span', 'arr', '→');
      if (p.via) arrow.append(el('small', 'via', p.via));
      chain.append(arrow);
    }
    const part = el('div');
    part.title = p.path;
    part.append(el('strong', '', p.symbol || (level ? 'Импорт / ссылка' : 'Файл')),
      el('span', 'loc', p.path + (p.line ? ':' + p.line : '')));
    chain.append(part);
  }
  $('refocus').hidden = !level || !!f.revision;
  $('refocus').onclick = () => refocus(path,parts[count-1].symbol);
}

function refocus(path,sym) {
  sources = [path + (sym ? '#' + sym : '')];
  setMode(true);
  showTarget(sources[0]);
  connect();
}

function positionTree(size) {
  const {svg, W, H} = layout;
  layout.current = size;
  tree.classList.toggle('vertical', vertical);
  svg.style.width = size.width + 'px';
  svg.style.height = size.height + 'px';
  for (const n of nodes) {
    n.x = size.gutter + size.dx * (vertical ? n.row : n.rank);
    n.y = size.gutter + size.dy * (vertical ? n.rank : n.row);
    n.card.style.left = n.x + 'px';
    n.card.style.top = n.y + 'px';
    const p = n.parent;
    if (!p) continue;
    if (vertical) {
      const x = p.x + W/2, y = p.y + H, end = n.x + W/2, mid = (y + n.y)/2;
      n.edge.setAttribute('d', `M${x} ${y} C${x} ${mid} ${end} ${mid} ${end} ${n.y}`);
    } else {
      const x = p.x + W, y = p.y + H/2, end = n.y + H/2, mid = (x + n.x)/2;
      n.edge.setAttribute('d', `M${x} ${y} C${mid} ${y} ${mid} ${end} ${n.x} ${end}`);
    }
  }
  if (model) positionLinks(model.links,W,H,vertical);
}

function scale() {
  if (!layout) return;
  const w = viewport.clientWidth, h = viewport.clientHeight;
  if (!w || !h) return;
  // Leave 20px around the tree and an extra 40px for the zoom controls.
  const fit = size => Math.min(1, Math.max(1, w - 40)/size.width, Math.max(1, h - 80)/size.height);
  const {across, down} = layout;
  if (autoFit) vertical = fit(down) > fit(across) * 1.15;
  const size = vertical ? down : across;
  if (layout.current !== size) positionTree(size);
  const {width, height} = size;
  const fitted = fit(size);
  minZoom = Math.min(.3, fitted);
  if (autoFit) zoom = fitted;
  const sw = Math.max(w, width*zoom + 40), sh = Math.max(h, height*zoom + 80);
  $('surface').style.width = sw + 'px'; $('surface').style.height = sh + 'px';
  tree.style.transform = `translate(${(sw-width*zoom)/2}px,${(sh-height*zoom)/2-20}px) scale(${zoom})`;
  $('zoom').textContent = Math.round(100 * zoom) + '%';
  $('minus').disabled = zoom <= minZoom;
  $('plus').disabled = zoom >= 2;
}

function reveal(n) {
  viewport.scrollTo(20 + (n.x + layout.W/2)*zoom - viewport.clientWidth/2,
    40 + (n.y + layout.H/2)*zoom - viewport.clientHeight/2);
}

function changeZoom(value) {
  autoFit = false;
  zoom = Math.min(2, Math.max(minZoom, value));
  scale();
  if (selected) reveal(selected);
}
$('minus').onclick = () => changeZoom(zoom - .1);
$('plus').onclick = () => changeZoom(zoom + .1);
$('zoom').onclick = () => changeZoom(1);
$('fit').onclick = () => { autoFit = true; scale(); viewport.scrollTo(0,0); };
new ResizeObserver(scale).observe(viewport);
viewport.onpointerdown = e => {
  if (e.pointerType !== 'mouse' || e.target.closest('button')) return;
  viewport.setPointerCapture(e.pointerId);
  const x = e.clientX + viewport.scrollLeft, y = e.clientY + viewport.scrollTop;
  viewport.onpointermove = move => viewport.scrollTo(x - move.clientX, y - move.clientY);
};
viewport.onlostpointercapture = () => { viewport.onpointermove = null; };

async function init() {
  project = await get('/api/project');
  document.title = `Nuka Chau · ${project.name}`;
  $('repo').textContent = project.name;
  $('adapter').textContent = project.adapter;
  $('base').textContent = project.base;
  setPaths(project.files);
  const query = new URLSearchParams(location.search);
  sources = query.has('depth') || query.has('from') ? query.getAll('from') : (project.from || []);
  const limit = query.get('depth') ?? project.depth;
  unlimited = limit === 'all';
  depth = Number(limit);
  if (!Number.isSafeInteger(depth) || depth < 0) depth = 3;
  if (query.has('view')) {
    $('view').value = query.get('view');
    if (!$('view').value) $('view').value = 'files';
    $('view').onchange();
  }
  setMode(sources.length > 0);
  if (manual) showTarget(sources[0]);
  changeDepth(0);
}
init().catch(error => { status('Нет связи', true); clearView('Не удалось открыть проект', error.message); });

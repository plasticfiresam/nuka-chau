'use strict';

// Keep the report immutable: switching grouping never asks the server to
// recompute references. Aggregated links retain every original use site.
function projectNetwork(report, mode, fileNodes) {
  fileNodes.clear();
  const roots = new Set(report.roots), groups = new Map(), byId = new Map();
  const links = [];
  for (const v of report.nodes) {
    const folder = v.file.includes('/') ? v.file.slice(0, v.file.lastIndexOf('/')) : '.';
    const group = mode === 'folders' ? folder : v.file;
    const key = JSON.stringify(mode === 'symbols' ? [v.revision,v.file,v.kind,v.symbol,v.line,v.column] : [mode,v.revision,group]);
    let n = groups.get(key);
    if (!n) {
      n = {key, group, path:v.file, level:v.level, revision:v.revision, members:[], incoming:[], outgoing:new Map()};
      groups.set(key,n);
    }
    n.members.push(v);
    n.level = Math.min(n.level, v.level);
    n.root ||= roots.has(v.id);
    n.boundary ||= v.boundary;
    byId.set(v.id,n);
    const prev = fileNodes.get(v.file);
    if (!prev || n.level < prev.level || (n.level === prev.level && !prev.root && (n.root || prev.members[0].kind === 'reference'))) {
      fileNodes.set(v.file,n);
    }
  }
  for (const edge of report.edges) {
    const from = byId.get(edge.from), to = byId.get(edge.to);
    let link = from.outgoing.get(to);
    if (!link) {
      link = {from, to, sites:[]};
      from.outgoing.set(to,link);
      to.incoming.push(link);
      links.push(link);
    }
    link.sites.push(edge);
  }
  // Shortest hop rank (including local calls), independent of the file
  // distance badge. Back and lateral edges never recurse through the layout.
  const nodes = [...groups.values()];
  const queue = nodes.filter(n => n.root), layers = [];
  for (const root of queue) root.rank = 0;
  let widest = 0;
  for (const n of queue) {
    const layer = layers[n.rank] ??= [];
    layer.push(n);
    widest = Math.max(widest, layer.length);
    for (const child of n.outgoing.keys()) {
      if (child.rank !== undefined) continue;
      child.rank = n.rank + 1;
      queue.push(child);
    }
  }
  for (const layer of layers) {
    for (const n of layer) {
      let sum = 0, count = 0;
      for (const {from} of n.incoming) if (from.rank < n.rank) {sum += from.row; count++;}
      n.row = count ? sum/count : 0;
    }
    layer.sort((a,b) => a.row-b.row);
    layer.forEach((n,i) => {n.row = i + (widest - layer.length)/2;});
  }
  const items = new Map(report.nodes.map(n => [n.id,n]));
  return {nodes, links, items, groups, lastLevel:layers.length - 1, lastRow:widest - 1};
}

function drawLinks(svg, links) {
  const shape = name => document.createElementNS(svg.namespaceURI,name);
  const marker = shape('marker');
  marker.id = 'arrow';
  for (const [k,v] of Object.entries({viewBox:'0 0 10 10',refX:9,refY:5,markerWidth:6,markerHeight:6,orient:'auto'})) marker.setAttribute(k,v);
  const arrow = shape('polygon');
  arrow.setAttribute('points','0,0 10,5 0,10');
  arrow.setAttribute('fill','context-stroke');
  arrow.setAttribute('stroke','none');
  marker.append(arrow);
  const defs = shape('defs');
  defs.append(marker);
  svg.append(defs);
  for (const link of links) {
    const line = link.line = shape('path');
    if (link.from.rank >= link.to.rank) line.classList.add('return');
    line.setAttribute('marker-end','url(#arrow)');
    svg.append(line);
  }
}

// Work in rank/row coordinates and transpose for the vertical layout. Long
// return edges use the outer gutter rather than crossing intervening cards.
function positionLinks(links, W, H, vertical) {
  const point = (u,v) => vertical ? `${v} ${u}` : `${u} ${v}`;
  const along = n => vertical ? n.y : n.x, across = n => vertical ? n.x : n.y;
  const w = vertical ? H : W, h = vertical ? W : H;
  let lane = 0;
  for (const {from,to,line} of links) {
    const x = along(from)+w, y = across(from)+h/2, tx = along(to), ty = across(to)+h/2;
    let d;
    if (to.rank > from.rank) {
      const mid = (x+tx)/2;
      d = `M${point(x,y)} C${point(mid,y)} ${point(mid,ty)} ${point(tx-3,ty)}`;
    } else if (from === to) {
      d = `M${point(x,y-15)} C${point(x+36,y-29)} ${point(x+36,y+29)} ${point(x+3,y+15)}`;
    } else if (from.rank === to.rank) {
      const bend = x + (ty > y ? 23 : 38);
      d = `M${point(x,y)} C${point(bend,y)} ${point(bend,ty)} ${point(x+3,ty)}`;
    } else {
      const rail = 5 + lane++ % 5 * 5;
      d = `M${point(x,y-10)} L${point(x+18,y-10)} L${point(x+18,rail)} L${point(tx-18,rail)} L${point(tx-18,ty-10)} L${point(tx-3,ty-10)}`;
    }
    line.setAttribute('d',d);
  }
}

function graphDetails(n, model, view) {
  const panel = $('chain');
  panel.replaceChildren();
  const first = n.members[0];
  const isFolder = view === 'folders';
  const single = view === 'symbols';
  $('detailTitle').textContent = isFolder ? n.group : first.symbol && single ? first.symbol : basename(n.path);
  $('detailTitle').title = n.group;
  $('revision').textContent = [n.revision, n.boundary && 'Граница глубины'].filter(Boolean).join(' · ');
  const summary = el('div');
  summary.append(el('strong','', `Входящих: ${n.incoming.length}  ·  Исходящих: ${n.outgoing.size}`),
    el('span','loc', single ? n.path + (first.line ? ':'+first.line : '') : `${n.members.length} узлов · ${n.group}`));
  summary.title = n.group;
  panel.append(summary);
  const add = (link, other, incoming) => {
    link.line.classList.add('selected');
    for (const e of link.sites) {
      const node = model.items.get(incoming ? e.from : e.to), target = model.items.get(e.to);
      const part = el('button','relation');
      const direction = n === other ? '↻' : incoming ? '←' : '→';
      part.append(el('strong','',direction+' '+(node.symbol || basename(node.file))),
        el('span','loc',`${basename(target.file)}:${e.line}:${e.column} · ${e.via || e.kind}`));
      part.title = `${model.items.get(e.from).file} → ${target.file}:${e.line}:${e.column}`;
      part.onclick = () => selectNode(other,true);
      panel.append(part);
    }
  };
  for (const link of n.incoming) if (link.from !== n) add(link,link.from,true);
  for (const link of n.outgoing.values()) add(link,link.to,false);
  panel.scrollLeft = 0;
  const button = $('refocus');
  button.hidden = isFolder || !!n.revision || (single && first.kind === 'reference');
  button.onclick = () => refocus(n.path, single ? first.symbol : '');
}

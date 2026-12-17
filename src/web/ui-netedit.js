// ui-netedit.js: the network layout element on dashboards (docs/modules.md, Layouts): ui.network drawn from what
// layout-data.js's graph reads, live from the records tables it names (records:<table>, through ctx.records), and,
// with "edit": true for viewers who may write them, edited in place: nodes moved, added, edited, deleted, hidden in a
// view and linked, links edited and taken away, views made, renamed and deleted. ui-layout.js draws it with this;
// this file imports ui.js back, so it only uses those imports inside functions.
import * as ui from './ui.js';
import { graph, withOpts, itemVal, isTrue, NODE, LINK, MAIN_VIEW } from './layout-data.js';

export const KINDS = [['router', 'Router'], ['switch', 'Switch'], ['ap', 'Access point'], ['firewall', 'Firewall'], ['server', 'Server'],
  ['pc', 'PC'], ['laptop', 'Laptop'], ['printer', 'Printer'], ['phone', 'Phone'], ['iot', 'IoT device'], ['nas', 'NAS'], ['camera', 'Camera'],
  ['isp', 'Internet (ISP)'], ['unknown', 'Unknown']];
const LINK_KINDS = [['', 'Not said'], ['cable', 'Cable'], ['wifi', 'Wi-Fi'], ['vpn', 'VPN'], ['virtual', 'Virtual']];
const HUBS = ['switch', 'ap', 'router', 'firewall']; // kinds devices plug into

const table = p => typeof p === 'string' && p.startsWith('records:') ? p.slice(8) : '';
const colOf = (tpl, def) => /^\{([A-Za-z_][\w@-]*)\}$/.exec(tpl || '')?.[1] || def; // the column a template reads alone is the one an edit writes
const flagCol = p => /^[A-Za-z_][\w@-]*$/.test(p || '') ? p : ''; // a flag's path that is one column (hidden, guess)
const newId = () => 'm-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 7);
const merge = (edited, cols) => [...new Set([...Array.isArray(edited) ? edited : [], ...cols])];
const same = (a, b) => String(a ?? '') === String(b ?? '');

// dialog opens a modal with a title, its body and buttons (made with the dialog, to close it).
function dialog(title, body, buttons) {
  const d = ui.h('dialog', { class: 'modal ui-netedit', 'aria-label': title, onclose: () => ui.leave(d) });
  d.append(ui.h('h2', {}, title), ...body, ui.h('div', { class: 'buttons' }, ...buttons(d)));
  document.body.append(d);
  d.showModal();
  return d;
}

// netElement draws n, a resolved network element, for its spec (as module.json has it) and env (ui-layout.js's: the
// widget's ctx, its data md, and pick(key, value) for its choices). update(n) shows it again with new data.
export function netElement(n, spec, env) {
  const ctx = env.ctx, R = ctx.records, own = new Map(); // records path → its rows as fetched here, fresher than the layout's after a write
  let given = n, cur = n, local = null, editing = false, seen = false;
  const S = () => withOpts(spec, env.md?.opts || {}), T = () => ({ ...NODE, ...S().node }), L = () => ({ ...LINK, ...S().link });
  const tables = () => {
    const s = S();
    return { nodes: table(s.nodes), links: table(s.links), positions: table(s.positions), stats: [table(s.nodeStats), table(s.linkStats)] };
  };
  const may = t => !!(t && R?.canWrite?.(t));
  const canEdit = () => !!spec.edit && !!R && ['nodes', 'links', 'positions'].some(k => may(tables()[k]));
  const rows = k => own.get(S()[k]) || [];
  const nodeRow = id => rows('nodes').find(r => itemVal(T().id, r) === id);
  const linkRow = id => rows('links').find(r => (itemVal(L().id, r) || `${itemVal(L().from, r)}|${itemVal(L().to, r)}`) === id);
  const keyOf = (row, id) => row?.id ?? id;
  const optKey = /^\{opt\.(\w+)\}$/.exec(spec.view || '')?.[1]; // a view picked by a choice: picking one here picks it there too

  const net = ui.network({ nodes: [], links: [] }, {
    layout: S().layout === 'flow' ? undefined : 'tree', group: spec.group, lines: S().lines, height: n.height ?? 'fill', label: n.label || n.title || 'Network', detail: n.detail,
    tools: [], onclick: item => editing && (item.from != null ? linkDialog(item) : nodeDialog(item)),
    onmove: (node, x, y) => editing && !node.group && may(tables().positions) && write(tables().positions, () => R.put(tables().positions, `${cur.view}|${node.id}`, { view: cur.view, element: node.id, x, y, hidden: false })),
  });

  const show = () => {
    if (net.isConnected) seen = true;
    cur = own.size || local ? graph({ ...S(), ...local && { view: local } }, env.md, own) : given;
    net.set({ nodes: cur.nodes.map(x => ({ ...x, stats: x.stats.map(s => ({ label: s.label, value: s.text, tone: s.tone })) })), links: cur.links });
    tools();
  };

  // records: each table read is fetched here, again when it changes (another viewer, a scan, a write here)
  const load = async t => own.set('records:' + t, await R.list(t));
  const reload = async (...ts) => {
    await Promise.all(ts.filter(Boolean).map(t => load(t).catch(e => console.warn(`records ${t}: ${e.message}`))));
    show();
  };
  const offs = [];
  if (R) {
    const t = tables(), list = [...new Set([t.nodes, t.links, t.positions, ...t.stats].filter(Boolean))];
    for (const name of list) {
      offs.push(R.onChange?.(name, () => {
        if (seen && !net.isConnected) return offs.splice(0).forEach(off => off?.()); // taken off the page: stop listening
        reload(name);
      }));
    }
    reload(...list);
  }
  // write runs a change, says what went wrong, and fetches what it changed again
  const write = async (tbls, fn) => {
    try {
      await fn();
    } catch (e) {
      ui.toast(e.message || 'Not saved', { tone: 'bad' });
    }
    await reload(...[].concat(tbls));
  };
  // many writes rows of several tables, a batch for each (records batch one table at a time: each one's is atomic),
  // its rows carrying their key under the table's key column
  const many = (upsert, del) => {
    const by = new Map(), of = t => by.get(t) || by.set(t, { upsert: [], delete: [] }).get(t);
    for (const u of upsert) of(u.table).upsert.push({ ...u.cols, [ctx.manifest?.records?.[u.table]?.key || 'id']: u.key });
    for (const x of del) of(x.table).delete.push(x.key);
    return Promise.all([...by].map(([t, b]) => R.batch(t, b)));
  };

  // the tools: views for everyone when there are several, editing for those who may
  const viewPick = ui.h('select', { 'aria-label': 'View', onchange: () => pickView(viewPick.value) });
  const editBtn = ui.toggleButton('Edit', false, on => {
    editing = on;
    tools();
  }, { icon: 'pencil', title: 'Edit the map' });
  const addBtn = ui.button('Node', () => nodeDialog(null), { icon: 'plus', small: true, title: 'Add a node' });
  const linkBtn = ui.button('Link', () => linkDialog(null), { icon: 'activity', small: true, title: 'Link two nodes' });
  const hiddenBtn = ui.button('Hidden', () => hiddenDialog(), { small: true });
  const viewMenu = ui.menu('', [
    { label: 'New view…', icon: 'plus', onclick: () => viewDialog('new') },
    { label: 'Rename this view…', icon: 'pencil', onclick: () => viewDialog('rename') },
    { label: 'Delete this view', icon: 'trash', danger: true, onclick: () => deleteView() },
  ], { small: true, title: 'Views' });
  const bar = net.querySelector('.bar');
  bar.append(viewPick, editBtn, addBtn, linkBtn, hiddenBtn, viewMenu);
  const tools = () => {
    const t = tables(), ok = canEdit(), on = ok && editing;
    viewPick.replaceChildren(...cur.views.map(v => ui.h('option', { value: v }, v)));
    viewPick.value = cur.view;
    viewPick.hidden = cur.views.length < 2 && !on;
    editBtn.hidden = !ok;
    addBtn.hidden = !on || !may(t.nodes);
    linkBtn.hidden = !on || !may(t.links);
    hiddenBtn.hidden = !on || !cur.hidden.length;
    hiddenBtn.textContent = `Hidden (${cur.hidden.length})`;
    viewMenu.hidden = !on || !may(t.positions);
    net.classList.toggle('editing', on);
  };
  const pickView = v => {
    local = v;
    if (optKey && env.pick) env.pick(optKey, v);
    show();
  };

  // nodes: the fields of the form, read back as the columns they write
  const nodeForm = (r = {}) => {
    const c = { name: colOf(T().label, 'name'), kind: colOf(T().kind, 'kind'), icon: colOf(T().icon, 'icon'), ip: colOf(T().sub, 'ip'), feed: colOf(T().feed, 'tied') };
    const name = ui.input(r[c.name] ?? '', null, { label: 'Name' });
    const kind = ui.select(KINDS, r[c.kind] || 'unknown', null, { label: 'Kind' });
    const icon = ui.select([['', 'By its kind'], ...Object.keys(ui.ICONS).sort().map(k => [k, k])], r[c.icon] || '', null, { label: 'Icon' });
    const ip = ui.input(r[c.ip] ?? '', null, { label: 'IP address' });
    const feed = ui.input(r[c.feed] ?? '', null, { label: 'Feed', placeholder: 'desk/system' });
    return {
      els: [ui.field('Name', name), ui.grid(2, ui.field('Kind', kind), ui.field('Icon', icon)), ui.field('IP address', ip), ui.field('Feed', feed, 'The feed it shows the data of, if any')],
      read: () => ({ [c.name]: name.value.trim(), [c.kind]: kind.value, [c.icon]: icon.value, [c.ip]: ip.value.trim(), [c.feed]: feed.value.trim() }),
      first: name.input,
    };
  };
  const changed = (row, cols) => Object.fromEntries(Object.entries(cols).filter(([k, v]) => !same(row?.[k], v)));
  const say = () => ui.h('p', { class: 'hint', 'aria-live': 'polite' });

  const nodeDialog = node => {
    const t = tables(), row = node ? nodeRow(node.id) : null;
    if (node && !row) return ui.toast(`${node.label} isn't in ${t.nodes || 'a records table'}, so it can't be edited here`, { tone: 'warn' });
    const f = nodeForm(row || {}), err = say(), writable = may(t.nodes);
    const linksOf = node ? cur.links.filter(l => l.from === node.id || l.to === node.id) : [];
    const name = id => cur.nodes.find(x => x.id === id)?.label ?? id;
    const body = [...f.els, err];
    if (linksOf.length && may(t.links)) {
      body.push(ui.h('h3', {}, 'Links'), ui.col(...linksOf.map(l => ui.spread(ui.text(`${name(l.from)} → ${name(l.to)}${l.label ? ' · ' + l.label : ''}`),
        ui.button('Unlink', () => unlink(l).then(() => d.close()), { small: true })))));
    }
    const d = dialog(node ? node.label : 'Add a node', body, d => [
      node && writable && ui.button('Delete', () => {
        if (confirm(`Delete ${node.label}?`)) deleteNode(node, row).then(() => d.close());
      }, { kind: 'danger' }),
      node && may(t.positions) && ui.button('Hide in this view', () => write(t.positions, () => R.put(t.positions, `${cur.view}|${node.id}`, { view: cur.view, element: node.id, hidden: true })).then(() => d.close())),
      node && may(t.links) && ui.button('Link to…', () => (d.close(), linkDialog(null, node.id))),
      node && linksOf.length && may(t.links) && may(t.nodes) && ui.button('Add a node between…', () => (d.close(), betweenDialog(node))),
      node && HUBS.includes(node.kind) && may(t.links) && ui.button('Put devices behind it…', () => (d.close(), behindDialog(node))),
      ui.button('Cancel', () => d.close()),
      writable && ui.button(node ? 'Save' : 'Add', () => {
        const cols = f.read();
        if (!cols[colOf(T().label, 'name')]) return void (err.textContent = 'It needs a name.');
        if (!node) {
          const set = Object.fromEntries(Object.entries(cols).filter(([, v]) => v !== ''));
          return write(t.nodes, () => R.put(t.nodes, newId(), { ...set, found: 'manual', edited: Object.keys(set) })).then(() => d.close());
        }
        const ch = changed(row, cols);
        if (!Object.keys(ch).length) return void d.close();
        return write(t.nodes, () => R.put(t.nodes, keyOf(row, node.id), { ...row, ...ch, edited: merge(row.edited, Object.keys(ch)) })).then(() => d.close());
      }, { kind: 'primary' }),
    ].filter(Boolean));
    f.first?.focus();
  };

  // deleting: a node found by a scan is kept, hidden, so the next scan doesn't bring it back; one added by hand goes,
  // with the links added by hand to it and its places in the views, and the links it took over (Add a node between)
  // come back
  const deleteNode = (node, row) => {
    const t = tables();
    if (row.found !== 'manual') return write(t.nodes, () => R.put(t.nodes, keyOf(row, node.id), { ...row, hidden: true, edited: merge(row.edited, ['hidden']) }));
    const links = rows('links').filter(r => r.found === 'manual' && [itemVal(L().from, r), itemVal(L().to, r)].includes(node.id));
    const places = rows('positions').filter(r => same(r.element, node.id)), mark = 'under:' + node.id;
    const back = rows('links').filter(r => Array.isArray(r.edited) && r.edited.includes(mark))
      .map(r => ({ table: t.links, key: r.id, cols: { ...r, hidden: false, edited: r.edited.filter(e => e !== mark && e !== 'hidden') } }));
    return write([t.nodes, t.links, t.positions], () => many(back, [{ table: t.nodes, key: keyOf(row, node.id) },
      ...t.links ? links.map(r => ({ table: t.links, key: r.id })) : [], ...t.positions ? places.map(r => ({ table: t.positions, key: r.id })) : []]));
  };
  // unlinking: a link added by hand goes, and the links it took over from either end (Put devices behind it) come
  // back; a scan's is kept, hidden
  const unlink = l => {
    const t = tables(), row = linkRow(l.id);
    if (!row) return Promise.resolve(ui.toast(`That link isn't in ${t.links || 'a records table'}`, { tone: 'warn' }));
    if (row.found !== 'manual') return write(t.links, () => R.put(t.links, keyOf(row, l.id), { ...row, hidden: true, edited: merge(row.edited, ['hidden']) }));
    const a = itemVal(L().from, row), b = itemVal(L().to, row), ends = r => [itemVal(L().from, r), itemVal(L().to, r)];
    const back = rows('links').filter(r => Array.isArray(r.edited) && (r.edited.includes('under:' + a) && ends(r).includes(b) || r.edited.includes('under:' + b) && ends(r).includes(a)))
      .map(r => ({ table: t.links, key: r.id, cols: { ...r, hidden: false, edited: r.edited.filter(e => e !== 'under:' + a && e !== 'under:' + b && e !== 'hidden') } }));
    return write(t.links, () => back.length ? many(back, [{ table: t.links, key: keyOf(row, l.id) }]) : R.remove(t.links, keyOf(row, l.id)));
  };

  const linkDialog = (link, from = '') => {
    const t = tables(), row = link ? linkRow(link.id) : null;
    if (link && !row) return ui.toast(`That link isn't in ${t.links || 'a records table'}, so it can't be edited here`, { tone: 'warn' });
    const c = { from: colOf(L().from, 'from'), to: colOf(L().to, 'to'), kind: colOf(L().kind, 'kind'), fromPort: colOf(L().fromPort, 'from_port'), toPort: colOf(L().toPort, 'to_port') };
    const gc = flagCol(L().guess), guessed = !!(row && gc && isTrue(row[gc]));
    const nodes = [['', 'Pick one'], ...cur.nodes.map(x => [x.id, x.sub ? `${x.label} (${x.sub})` : x.label]).sort((a, b) => a[1].localeCompare(b[1]))];
    const a = ui.select(nodes, row ? itemVal(L().from, row) : from, null, { label: 'From' }), b = ui.select(nodes, row ? itemVal(L().to, row) : '', null, { label: 'To' });
    const pa = ui.input(row?.[c.fromPort] ?? '', null, { label: 'Port at the first', placeholder: 'eth0' }), pb = ui.input(row?.[c.toPort] ?? '', null, { label: 'Port at the second', placeholder: 'port 3' });
    const kind = ui.select(LINK_KINDS, row?.[c.kind] ?? '', null, { label: 'Kind' }), err = say();
    const kindHint = guessed ? `A guess: ${LINK_KINDS.find(k => k[0] === (row[c.kind] ?? ''))?.[1] || 'its kind'} is only likely. Confirm it, or pick what it is.` : null;
    // saving a kind, or confirming it, makes it sure: no longer a guess, and kept by the next scan
    const save = (d, cols, sure) => {
      const ch = changed(row, cols);
      if (gc && guessed && (sure || c.kind in ch)) ch[gc] = false;
      if (sure && !(c.kind in ch)) ch[c.kind] = row[c.kind] ?? '';
      if (!Object.keys(ch).length) return void d.close();
      return write(t.links, () => R.put(t.links, keyOf(row, link.id), { ...row, ...ch, edited: merge(row.edited, Object.keys(ch)) })).then(() => d.close());
    };
    const read = () => ({ [c.from]: a.value, [c.to]: b.value, [c.fromPort]: pa.value.trim(), [c.toPort]: pb.value.trim(), [c.kind]: kind.value });
    dialog(link ? 'Link' : 'Link two nodes', [ui.grid(2, ui.field('From', a), ui.field('To', b), ui.field('Port', pa), ui.field('Port', pb)), ui.field('Kind', kind, kindHint), err], d => [
      link && ui.button('Unlink', () => unlink(link).then(() => d.close()), { kind: 'danger' }),
      ui.button('Cancel', () => d.close()),
      guessed && ui.button('Confirm', () => save(d, { ...read(), [c.kind]: row[c.kind] ?? '' }, true), { title: 'It is what the guess says' }),
      ui.button(link ? 'Save' : 'Link', () => {
        const cols = read();
        if (!a.value || !b.value || a.value === b.value) return void (err.textContent = 'Pick two different nodes.');
        if (!link) {
          const set = Object.fromEntries(Object.entries(cols).filter(([, v]) => v !== ''));
          return write(t.links, () => R.put(t.links, newId(), { ...set, found: 'manual', edited: Object.keys(set) })).then(() => d.close());
        }
        return save(d, cols, false);
      }, { kind: 'primary' }),
    ].filter(Boolean));
  };

  // a node between: a new node (an unmanaged switch, say, that no scan can see) linked to this one, and the links
  // picked moved to it; the old ones go as unlinking does
  const betweenDialog = node => {
    const t = tables(), cl = { from: colOf(L().from, 'from'), to: colOf(L().to, 'to'), kind: colOf(L().kind, 'kind') };
    const cn = { name: colOf(T().label, 'name'), kind: colOf(T().kind, 'kind') };
    const name = id => cur.nodes.find(x => x.id === id)?.label ?? id;
    const mine = cur.links.filter(l => l.from === node.id || l.to === node.id).map(l => ({ l, other: l.from === node.id ? l.to : l.from, row: linkRow(l.id) })).filter(x => x.row);
    const picks = mine.map(x => ui.h('input', { type: 'checkbox', 'aria-label': name(x.other) }));
    const label = ui.input('Switch', null, { label: 'Name' }), kind = ui.select(KINDS, 'switch', null, { label: 'Kind' }), err = say();
    dialog(`Add a node between ${node.label} and…`, [ui.grid(2, ui.field('Name', label), ui.field('Kind', kind)),
      ui.h('p', { class: 'hint' }, `Pick the nodes that are behind it. Their links to ${node.label} move to the new node.`),
      ui.col(...mine.map((x, i) => ui.h('label', { class: 'check' }, picks[i], ` ${name(x.other)}${x.l.label ? ' · ' + x.l.label : ''}`))), err], d => [
      ui.button('Cancel', () => d.close()),
      ui.button('Add', () => {
        const chosen = mine.filter((x, i) => picks[i].checked), nm = label.value.trim();
        if (!nm) return void (err.textContent = 'It needs a name.');
        if (!chosen.length) return void (err.textContent = 'Pick at least one node behind it.');
        const gc = flagCol(L().guess), id = newId();
        const lk = (from, to, k, guess) => ({ table: t.links, key: newId(), cols: { [cl.from]: from, [cl.to]: to, ...k && { [cl.kind]: k }, ...guess && { [gc]: true }, found: 'manual', edited: [cl.from, cl.to, ...k ? [cl.kind] : []] } });
        const up = [{ table: t.nodes, key: id, cols: { [cn.name]: nm, [cn.kind]: kind.value, found: 'manual', edited: [cn.name, cn.kind] } },
          lk(node.id, id, 'cable'), ...chosen.map(x => lk(id, x.other, x.row[cl.kind] || '', gc && isTrue(x.row[gc])))]; // a guessed kind stays a guess
        const del = chosen.filter(x => x.row.found === 'manual').map(x => ({ table: t.links, key: keyOf(x.row, x.l.id) }));
        // a scan's link is hidden, marked as taken over by the new node, which gives it back when it's deleted
        for (const x of chosen.filter(x => x.row.found !== 'manual')) up.push({ table: t.links, key: keyOf(x.row, x.l.id), cols: { ...x.row, hidden: true, edited: merge(x.row.edited, ['hidden', 'under:' + id]) } });
        return write([t.nodes, t.links], () => many(up, del)).then(() => d.close());
      }, { kind: 'primary' }),
    ]);
    label.input?.focus();
  };

  // devices behind a node (a switch, an access point): each linked to it by hand, and its links to the nodes this
  // one is linked to (its gateway, usually) unlinked, a scan's marked as taken over, which unlinking gives back
  const behindDialog = node => {
    const t = tables(), cl = { from: colOf(L().from, 'from'), to: colOf(L().to, 'to'), kind: colOf(L().kind, 'kind') }, gc = flagCol(L().guess);
    const ends = r => [itemVal(L().from, r), itemVal(L().to, r)], linkOf = (x, y) => cur.links.find(l => l.from === x && l.to === y || l.from === y && l.to === x);
    const near = new Set(cur.links.flatMap(l => l.from === node.id ? [l.to] : l.to === node.id ? [l.from] : []));
    const others = cur.nodes.filter(x => x.id !== node.id && !x.group && x.kind !== 'isp' && !linkOf(node.id, x.id)).sort((a, b) => a.label.localeCompare(b.label));
    const picks = others.map(x => ui.h('input', { type: 'checkbox', 'aria-label': x.label }));
    const err = say();
    dialog(`Devices behind ${node.label}`, [ui.h('p', { class: 'hint' }, `Pick what's plugged into ${node.label}. Each is linked to it, and its links to ${node.label}'s other links' ends move here.`),
      ui.col(...others.map((x, i) => ui.h('label', { class: 'check' }, picks[i], ` ${x.label}${x.sub && x.sub !== x.label ? ' · ' + x.sub : ''}`))), err], d => [
      ui.button('Cancel', () => d.close()),
      ui.button('Put behind', () => {
        const chosen = others.filter((x, i) => picks[i].checked);
        if (!chosen.length) return void (err.textContent = 'Pick at least one.');
        const up = [], del = [];
        for (const x of chosen) {
          const old = rows('links').filter(r => !isTrue(r.hidden) && ends(r).includes(x.id) && ends(r).some(e => near.has(e) && e !== x.id));
          const was = old[0] || rows('links').find(r => ends(r).includes(x.id)); // its kind, still a guess if it was
          up.push({ table: t.links, key: newId(), cols: { [cl.from]: node.id, [cl.to]: x.id, ...was?.[cl.kind] && { [cl.kind]: was[cl.kind] }, ...gc && was && isTrue(was[gc]) && { [gc]: true }, found: 'manual', edited: [cl.from, cl.to, ...was?.[cl.kind] ? [cl.kind] : []] } });
          for (const r of old) {
            if (r.found === 'manual') del.push({ table: t.links, key: r.id });
            else up.push({ table: t.links, key: r.id, cols: { ...r, hidden: true, edited: merge(r.edited, ['hidden', 'under:' + node.id]) } });
          }
        }
        return write(t.links, () => many(up, del)).then(() => d.close());
      }, { kind: 'primary' }),
    ]);
  };

  // hidden nodes come back: a deleted one is shown again (its hand edit kept, so a scan leaves it), one hidden in this
  // view gets its place back
  const hiddenDialog = () => {
    const t = tables();
    const back = h => h.why === 'deleted'
      ? write(t.nodes, () => {
        const row = nodeRow(h.id);
        return R.put(t.nodes, keyOf(row, h.id), { ...row, hidden: false, edited: merge(row?.edited, ['hidden']) });
      })
      : write(t.positions, () => {
        const row = rows('positions').find(r => same(r.view, cur.view) && same(r.element, h.id));
        return R.put(t.positions, row?.id ?? `${cur.view}|${h.id}`, { ...row, view: cur.view, element: h.id, hidden: false });
      });
    const d = dialog('Hidden nodes', [ui.col(...cur.hidden.map(h => ui.spread(ui.row(ui.text(h.label), ui.badge(h.why === 'deleted' ? 'deleted' : 'hidden in this view', 'neutral')),
      ui.button('Show', () => back(h).then(() => d.close()), { small: true, disabled: !may(h.why === 'deleted' ? t.nodes : t.positions) }))))], d => [ui.button('Close', () => d.close())]);
  };

  // views: a new one starts from where the nodes are now; renaming one moves its places; deleting one takes them away
  const viewDialog = how => {
    const t = tables(), name = ui.input(how === 'rename' ? cur.view : '', null, { label: 'Name' }), err = say();
    dialog(how === 'rename' ? `Rename ${cur.view}` : 'New view', [ui.field('Name', name), err], d => [
      ui.button('Cancel', () => d.close()),
      ui.button(how === 'rename' ? 'Rename' : 'Make it', () => {
        const v = name.value.trim();
        if (!v || v.includes('|')) return void (err.textContent = 'It needs a name, without |.');
        if (cur.views.includes(v)) return void (err.textContent = `There's a view called ${v} already.`);
        const mine = rows('positions').filter(r => same(r.view, cur.view));
        const up = how === 'rename' ? mine.map(r => ({ table: t.positions, key: `${v}|${r.element}`, cols: { ...r, id: `${v}|${r.element}`, view: v } }))
          : Object.entries(net.positions()).map(([id, [x, y]]) => ({ table: t.positions, key: `${v}|${id}`, cols: { view: v, element: id, x, y } }));
        const del = how === 'rename' ? mine.map(r => ({ table: t.positions, key: r.id })) : [];
        local = v;
        if (optKey && env.pick) env.pick(optKey, v);
        return write(t.positions, () => many(up, del)).then(() => d.close());
      }, { kind: 'primary' }),
    ]);
    name.input.focus();
  };
  const deleteView = () => {
    const t = tables(), mine = rows('positions').filter(r => same(r.view, cur.view));
    if (!confirm(`Delete the view ${cur.view}? Its nodes stay; their places in it go.`)) return;
    local = cur.views.find(v => v !== cur.view) || MAIN_VIEW;
    if (optKey && env.pick) env.pick(optKey, local);
    write(t.positions, () => many([], mine.map(r => ({ table: t.positions, key: r.id }))));
  };

  net.update = m => {
    if (m.view !== given.view) local = null; // the choice moved on: follow it
    given = m;
    show();
    return net;
  };
  net.update(n);
  return net;
}

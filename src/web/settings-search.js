// settings-search.js: what the search bar of a settings page shows (docs/dashboards.md, Finding a setting), without
// drawing it. app.js (searchSettings) reads the page into a tree, plan marks what stays, find says which words to mark.
//
// A node is { text, kids } for a group (a section, form, fieldset or list; text is its heading) or { text } for a
// field, row or hint. A kid with pair goes with the kid before it (a hint under its field); one with keep (a row of
// buttons) shows whenever its group does.

// fold is s in lower case without accents, so "resume" finds "Résumé".
export const fold = s => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase();

// find returns the [start, end) ranges of text that q, folded, matches.
export function find(text, q) {
  if (!q) return [];
  let f = '';
  const from = [], to = []; // where in text each folded character comes from
  for (let i = 0; i < text.length;) {
    const c = String.fromCodePoint(text.codePointAt(i)), fc = fold(c);
    for (let k = 0; k < fc.length; k++) from.push(i), to.push(i + c.length);
    f += fc;
    i += c.length;
  }
  const out = [];
  for (let i = f.indexOf(q); i >= 0; i = f.indexOf(q, i + q.length)) out.push([from[i], to[i + q.length - 1]]);
  return out;
}

// plan sets show on node and what's in it for the query q (folded), and returns node.show. A group whose heading
// matches shows whole; otherwise it shows the kids that match, and shows if any does. An empty query shows all.
export function plan(node, q, all = !q) {
  const whole = all || (!!q && fold(node.text || '').includes(q));
  if (!node.kids) return (node.show = whole);
  let any = false;
  for (const k of node.kids) if (!k.keep && !k.pair) any = plan(k, q, whole) || any;
  node.kids.forEach((k, i) => {
    if (!k.pair) return;
    const before = node.kids[i - 1];
    if (plan(k, q, whole || !!before?.show) && before && !before.show) plan(before, q, true);
    any ||= k.show;
  });
  node.show = whole || any;
  for (const k of node.kids) if (k.keep) plan(k, q, node.show);
  return node.show;
}

// leaves counts the fields, rows and hints in node: short forms get no search bar.
export const leaves = n => n.kids ? n.kids.reduce((s, k) => s + leaves(k), 0) : 1;

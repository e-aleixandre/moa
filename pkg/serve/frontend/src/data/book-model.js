// book-model.js — an owner's book as its reader sees it: pages with a title
// and a date, in groups with ordinary names. Pure decisions; the screens live
// in components/Owners/OwnerBook.jsx.

const GROUPS = {
  work: { name: 'In progress', one: 'In progress' },
  decisions: { name: 'Decisions', one: 'Decision' },
  areas: { name: 'Areas', one: 'Area' },
  '': { name: 'General', one: 'General' },
  archivo: { name: 'Archive', one: 'Archived' },
};
const ORDER = ['work', 'decisions', 'areas'];
const LAST = ['', 'archivo'];

export const SUMMARY_PATH = 'PROJECT.md';
export const ARCHIVE = 'archivo';

const sentence = (s) => {
  const words = s.replace(/[-_]+/g, ' ').trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
};

export function groupId(path) {
  const slash = String(path || '').indexOf('/');
  return slash < 0 ? '' : path.slice(0, slash);
}

// groupName — a group's name, or with `one` what a single page of it is
// called. A folder the book made up on its own keeps its name.
export function groupName(id, one = false) {
  const g = GROUPS[id];
  return g ? (one ? g.one : g.name) : sentence(id);
}

// bookGroups — the groups that hold something, in reading order: what is in
// progress, what was decided, the areas, the book's own folders, the loose
// pages, and the archive last.
export function bookGroups(files) {
  const count = new Map();
  for (const f of files || []) {
    if (f.path === SUMMARY_PATH) continue;
    const id = groupId(f.path);
    count.set(id, (count.get(id) || 0) + 1);
  }
  const own = [...count.keys()].filter((id) => !ORDER.includes(id) && !LAST.includes(id)).sort((a, b) => a.localeCompare(b));
  return [...ORDER, ...own, ...LAST].filter((id) => count.has(id)).map((id) => ({ id, name: groupName(id), n: count.get(id) }));
}

// pageTitle — what a page is called: its own title, or its file name as words.
export function pageTitle({ path, title } = {}) {
  if (path === SUMMARY_PATH) return 'Project summary';
  const own = String(title || '').replace(/\*\*|`+/g, '').trim();
  if (own) return own;
  const parts = String(path || '').replace(/\.md$/i, '').split('/');
  const base = parts[parts.length - 1];
  if (/^readme$/i.test(base) && parts.length > 1) return groupName(parts[parts.length - 2]);
  return sentence(base.replace(/^\d{4}-\d{2}-\d{2}-(?=.)/, ''));
}

const time = (f) => Date.parse(f.modified) || 0;

// bookPages — a group's pages, or with no group every page but the archive's,
// the last changed first.
export function bookPages(files, group = null) {
  return (files || [])
    .filter((f) => f.path !== SUMMARY_PATH && (group == null ? groupId(f.path) !== ARCHIVE : groupId(f.path) === group))
    .sort((a, b) => time(b) - time(a) || a.path.localeCompare(b.path));
}

export function livePageCount(files) {
  return (files || []).filter((f) => groupId(f.path) !== ARCHIVE).length;
}

// frontmatterLength — how much of a page is its frontmatter: a block between
// `---` lines that opens the file and holds nothing but fields, one of the
// book's own among them (pkg/book, schema.go). A page can also open with a
// separator, and that text is the reader's.
const FIELD = /^(title|aliases|coverage|verified_at|verified_commit|key_files)[ \t]*:/im;
const FIELD_LINE = /^(\s*|\s*#.*|[A-Za-z_][\w-]*[ \t]*:.*|\s+\S.*|-(\s.*)?)$/;
function frontmatterLength(text) {
  const m = /^---[ \t]*\r?\n([\s\S]*?)\r?\n---[ \t]*(\r?\n|$)/.exec(text);
  return m && FIELD.test(m[1]) && m[1].split(/\r?\n/).every((l) => FIELD_LINE.test(l)) ? m[0].length : 0;
}

// pageBody — a page's text without what the screen already says: its
// frontmatter, and its first heading when that is the title.
export function pageBody(content, title) {
  let text = String(content || '');
  text = text.slice(frontmatterLength(text));
  const h1 = /^\s*#[ \t]+(.+?)[ \t]*#*[ \t]*(?:\r?\n|$)/.exec(text);
  if (h1 && pageTitle({ path: '', title: h1[1] }) === title) text = text.slice(h1[0].length);
  return text;
}

// pageLink — the page a link inside `from` points at: relative to that page,
// or to the book's root, which is how the owner writes many of them. '' for
// anything that is not a page of this book.
export function pageLink(from, href, files) {
  let target = String(href || '').split(/[?#]/)[0];
  try { target = decodeURIComponent(target); } catch { /* as written */ }
  if (!target) return '';
  const known = new Set((files || []).map((f) => f.path));
  const at = from.includes('/') ? from.slice(0, from.lastIndexOf('/')) : '';
  for (const base of [at, '']) {
    const parts = [];
    for (const p of `${base}/${target}`.split('/')) {
      if (p === '..') parts.pop();
      else if (p && p !== '.') parts.push(p);
    }
    if (known.has(parts.join('/'))) return parts.join('/');
  }
  return '';
}

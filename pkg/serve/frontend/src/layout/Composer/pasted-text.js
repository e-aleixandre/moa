// pasted-text.js — long text pasted into the composer travels as an attached
// document (the same pipeline as a .txt/.md picked from `+`), so the agent
// gets the original, whole, instead of a wall of text inside the message.
// Everything here is pure; Composer.jsx owns the state and the DOM.

export const LONG_PASTE_CHARS = 2000;
export const LONG_PASTE_LINES = 30;

export function isLongPaste(text) {
  if (typeof text !== "string" || !text) return false;
  if (text.length >= LONG_PASTE_CHARS) return true;
  return text.split("\n").length >= LONG_PASTE_LINES;
}

export function looksLikeMarkdown(text) {
  return /^#{1,6}\s+\S/m.test(text) || /^```/m.test(text);
}

function firstHeading(text) {
  const m = /^#\s+(.+?)\s*#*\s*$/m.exec(text);
  return m ? m[1] : "";
}

export function slugify(title, max = 40) {
  const slug = title
    .normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  return slug.slice(0, max).replace(/-+$/g, "");
}

// pastedFileName picks `<slug>.md` for Markdown with a `# Title`, `pasted.md`
// for other Markdown and `pasted.txt` for plain text, adding `-2`, `-3`… when
// the message already carries a file of that name.
export function pastedFileName(text, taken = []) {
  const md = looksLikeMarkdown(text);
  const ext = md ? "md" : "txt";
  const base = (md && slugify(firstHeading(text))) || "pasted";
  const used = new Set(taken.map((n) => String(n).toLowerCase()));
  let name = `${base}.${ext}`;
  for (let n = 2; used.has(name); n++) name = `${base}-${n}.${ext}`;
  return name;
}

export function buildPastedFile(text, taken = []) {
  const md = looksLikeMarkdown(text);
  return new File([text], pastedFileName(text, taken), { type: md ? "text/markdown" : "text/plain" });
}

function splitExt(name) {
  const i = name.lastIndexOf(".");
  return i > 0 && i < name.length - 1 ? [name.slice(0, i), name.slice(i)] : [name, ""];
}

// renamedFile validates what was typed in the chip: empty means "keep", and a
// name typed without an extension keeps the old one.
export function renamedFile(oldName, typed) {
  const name = String(typed ?? "").replace(/[\\/\0]/g, "-").trim();
  if (!name) return null;
  const [, oldExt] = splitExt(oldName);
  const [, newExt] = splitExt(name);
  return newExt || !oldExt ? name : name + oldExt;
}

export function renameAttachment(list, idx, typed) {
  const next = list[idx] && !list[idx].isImage ? renamedFile(list[idx].name, typed) : null;
  if (!next || next === list[idx].name) return list;
  return list.map((a, i) => (i === idx ? { ...a, name: next } : a));
}

// insertLiteral splices text into value at [start, end) with no separator
// magic: "Paste as text" must give back exactly what was on the clipboard.
export function insertLiteral(value, start, end, text) {
  return { value: value.slice(0, start) + text + value.slice(end), caret: start + text.length };
}

// pasteClipboardAsFile backs `+` → "Paste as file": whatever is on the
// clipboard becomes a document, however short. It reports why it could not.
export async function pasteClipboardAsFile({ clipboard, attach, toast }) {
  if (!clipboard?.readText) {
    toast({ title: "Clipboard unavailable", detail: "This browser cannot read the clipboard. Paste into the message instead.", type: "info" });
    return false;
  }
  let text;
  try {
    text = await clipboard.readText();
  } catch {
    toast({ title: "Clipboard blocked", detail: "Allow clipboard access for moa, or paste into the message instead.", type: "info" });
    return false;
  }
  if (!text || !text.trim()) {
    toast({ title: "Clipboard is empty", detail: "Copy some text first.", type: "info" });
    return false;
  }
  attach(text);
  return true;
}

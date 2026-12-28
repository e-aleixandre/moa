import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import { Archive, CircleDashed, FileText, Folder, Gavel, Layers, NotebookText, Pencil, Search, X } from "lucide-preact";
import { store } from "../../data/store.js";
import { useStore } from "../../hooks/useStore.js";
import { Field } from "../../primitives/Field/Field.jsx";
import { Button } from "../../primitives/Button/Button.jsx";
import { SearchSnippet } from "../MessageSearch/SearchSnippet.jsx";
import { addToast } from "../../data/notifications.js";
import { MIN_QUERY_CHARS, SEARCH_DEBOUNCE_MS, cleanSnippet, queryTerms, searchWhen } from "../../data/message-search.js";
import { bookPagePanelPage, parsePanelPage, setSessionPanelPage } from "../../data/session-panel.js";
import {
  loadOwnerBook, openBookFile, ownersSlice, refreshOwnerBook, dropBookDraft, draftBehind, draftDirty, saveBookDraft, searchOwnerBook, startBookDraft, typeBookDraft,
} from "../../data/owners.js";
import {
  ARCHIVE, SUMMARY_PATH, bookGroups, bookPages, groupId, groupName, livePageCount, pageBody, pageLink, pageTitle,
} from "../../data/book-model.js";
import { renderMarkdown } from "../../data/util/markdown.js";
import "../AssistantDocument/AssistantDocument.css";
import "./OwnerBook.css";

// OwnerBook — an owner's book in its panel: a list to find a page in, and the
// page itself, each a page of the panel so ‹ and Escape walk back.

const ICONS = { work: CircleDashed, decisions: Gavel, areas: Layers, "": FileText, [ARCHIVE]: Archive };

// A long book draws in steps: what is below is drawn when the reader nears it.
const STEP = 60;

// Where the reader was on each page they went forward from: coming back takes
// it, so a page opened anew starts at its top.
const places = new Map();
export function __resetBookPlacesForTests() { places.clear(); }

const scrollerOf = (el) => el?.closest(".zl-panel-body");

// usePlace restores the scroll of `key` once its content is on screen, and
// hands back what leaving it for another page has to call.
function usePlace(ref, key, ready) {
  useLayoutEffect(() => {
    const kept = ready && places.get(key);
    const scroller = kept && scrollerOf(ref.current);
    if (!scroller) return;
    places.delete(key);
    scroller.scrollTop = kept.top;
  }, [key, ready]);
  return (view = {}) => places.set(key, { top: scrollerOf(ref.current)?.scrollTop || 0, ...view });
}

export function OwnerBookPage({ ownerId, page, phone }) {
  const slice = useStore(ownersSlice);
  const mine = slice.bookOwnerId === ownerId;
  const { kind, id, trail } = parsePanelPage(page);
  // The listing on hand shows at once; opening the book reads it again behind.
  useEffect(() => {
    if (!mine || slice.bookStatus === "idle") loadOwnerBook(ownerId);
    else if (kind !== "bookPage" && slice.bookStatus !== "loading") refreshOwnerBook(ownerId);
  }, [ownerId]);
  const files = mine ? slice.bookFiles : [];
  if (kind === "bookPage") return <BookPage ownerId={ownerId} path={id} trail={trail} files={files} slice={slice} />;
  return <BookList ownerId={ownerId} files={files} status={mine ? slice.bookStatus : "loading"} draft={slice.bookDrafts?.[ownerId]} phone={phone} />;
}

// ── The list ─────────────────────────────────────────────────────────────

function BookList({ ownerId, files, status, draft, phone }) {
  const key = `${ownerId}|book`;
  const [kept] = useState(() => places.get(key));
  const [query, setQuery] = useState(kept?.query || "");
  const [group, setGroup] = useState(kept?.group ?? null);
  const [archive, setArchive] = useState(!!kept?.archive);
  const [found, setFound] = useState(kept?.found || { status: "idle", hits: [], total: 0, query: "" });
  const [drawn, setDrawn] = useState(kept?.drawn || STEP);
  const root = useRef(null);
  const input = useRef(null);
  const seq = useRef(0);
  const ready = status === "ready";
  const leave = usePlace(root, key, ready);

  const groups = useMemo(() => bookGroups(files), [files]);
  const pages = useMemo(() => bookPages(files, group), [files, group]);
  const byPath = useMemo(() => new Map(files.map((f) => [f.path, f])), [files]);
  const summary = byPath.get(SUMMARY_PATH);
  const archived = groups.find((g) => g.id === ARCHIVE)?.n || 0;
  const inArchive = archive || group === ARCHIVE;

  const q = query.trim();
  const searching = q.length >= MIN_QUERY_CHARS;
  // One request per pause in the typing; the last answer stays until the next.
  useEffect(() => {
    const at = ++seq.current;
    if (!searching) { setFound({ status: "idle", hits: [], total: 0, query: "" }); return undefined; }
    if (found.status === "done" && found.query === q && found.archive === inArchive) return undefined;
    const timer = setTimeout(() => {
      searchOwnerBook(ownerId, q, { archive: inArchive })
        .then((r) => { if (at === seq.current) setFound({ status: "done", hits: r?.hits || [], total: r?.total || 0, query: q, archive: inArchive }); })
        .catch(() => { if (at === seq.current) setFound({ status: "error", hits: [], total: 0, query: q }); });
    }, SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [q, inArchive]);

  // Coming back to a group past the edge of the phone's line, bring it in.
  // Sideways only: the list's own place is already restored.
  useEffect(() => {
    const on = kept?.group != null && root.current?.querySelector(".bk-group.is-on");
    if (on) on.parentElement.scrollLeft = on.offsetLeft - (on.parentElement.clientWidth - on.offsetWidth) / 2;
  }, []);

  const toTop = () => { const s = scrollerOf(root.current); if (s) s.scrollTop = 0; };
  const pick = (id) => { setGroup(id); setDrawn(STEP); toTop(); };
  const open = (path) => {
    leave({ query, group, archive, found, drawn });
    setSessionPanelPage(bookPagePanelPage([path]));
  };
  const clear = () => { setQuery(""); setArchive(false); input.current?.focus(); };

  if (status === "error") {
    return (
      <div class="bk-state" role="alert">
        <span class="bk-state-t">The book didn't open</span>
        <span>Check the connection and try again.</span>
        <button type="button" class="ow-btn" onClick={() => loadOwnerBook(ownerId)}>Try again</button>
      </div>
    );
  }
  if (ready && files.length === 0) {
    return (
      <div class="bk-state">
        <span class="bk-state-t">Nothing written yet</span>
        <span>The owner writes here what you decide and what is in progress.</span>
      </div>
    );
  }
  const terms = queryTerms(found.query);
  const hits = found.hits;
  return (
    <div class={`bk${phone ? " is-phone" : ""}`} ref={root}>
      <div class="bk-top" role="search">
        <Field
          variant="inset"
          size={phone ? "lg" : "md"}
          class="bk-search"
          inputRef={input}
          leading={<Search size={16} />}
          trailing={query ? <button type="button" class="bk-clear" aria-label="Clear search" onClick={clear}><X size={15} /></button> : null}
          type="search"
          enterkeyhint="search"
          autocomplete="off"
          autocapitalize="off"
          spellcheck={false}
          aria-label="Search the book"
          placeholder={ready && livePageCount(files) ? `Search ${count(livePageCount(files), "page")}` : "Search"}
          value={query}
          // The server reads the book as the field is taken, before the first word.
          onFocus={() => { searchOwnerBook(ownerId, "").catch(() => {}); }}
          onInput={(e) => { setQuery(e.currentTarget.value); toTop(); }}
          onKeyDown={(e) => {
            if (e.key === "Escape" && query) { e.preventDefault(); e.stopPropagation(); clear(); }
            else if (e.key === "Enter") { if (searching && hits.length && found.query === q) open(hits[0].path); }
          }}
        />
        {!searching && (groups.length > 1 || archived > 0) && (
          <div class="bk-groups" role="tablist" aria-label="Groups">
            {[{ id: null, name: "All" }, ...groups].map((g) => (
              <button key={g.id ?? "*"} type="button" role="tab" aria-selected={group === g.id} class={`ow-filter-pill bk-group${group === g.id ? " is-on" : ""}`} onClick={() => pick(g.id)}>
                {g.name}{g.n > 0 && <span class="bk-n">{g.n}</span>}
              </button>
            ))}
          </div>
        )}
      </div>

      {!ready && !files.length && <p class="bk-note" role="status">Opening the book…</p>}

      {searching ? (
        <>
          <p class="bk-note" role="status">
            {found.status === "error" ? "The search didn't work. Try again in a moment."
              : found.status !== "done" ? "Searching…"
                : !hits.length ? `Nothing matches “${found.query}”. Try another word.`
                  : found.total > hits.length ? `The best ${hits.length} of ${found.total}. Add a word to narrow it down.`
                    : count(found.total, "page")}
          </p>
          {hits.map((h) => (
            <PageRow key={h.path} file={{ ...h, modified: byPath.get(h.path)?.modified }} terms={terms} snippet={h.snippet} onOpen={open} />
          ))}
          {archived > 0 && !inArchive && found.status === "done" && (
            <button type="button" class="bk-also" onClick={() => setArchive(true)}><Archive size={15} aria-hidden="true" />Search the archive too</button>
          )}
        </>
      ) : (
        <>
          {summary && group == null && (
            <button type="button" class="bk-row is-summary" data-path={SUMMARY_PATH} onClick={() => open(SUMMARY_PATH)}>
              <span class="bk-ico" aria-hidden="true"><NotebookText size={16} /></span>
              <span class="bk-main">
                <span class="bk-t">{pageTitle(summary)}</span>
                <span class="bk-d">{draftDirty(draft) ? <span class="bk-unsaved">Your changes are not saved</span> : <>What every session here knows · {changed(summary)}</>}</span>
              </span>
            </button>
          )}
          {ready && !pages.length && !summary && <p class="bk-note">Every page here is in the archive.</p>}
          {pages.slice(0, drawn).map((f) => <PageRow key={f.path} file={f} grouped={group != null} onOpen={open} />)}
          {drawn < pages.length && <More key={drawn} onNear={() => setDrawn(drawn + STEP)} />}
        </>
      )}
    </div>
  );
}

// changed — when a page last changed, as the message search dates a result.
const changed = (file) => searchWhen(file.modified).replace(" · ", " ");

const count = (n, word) => `${n} ${word}${n === 1 ? "" : "s"}`;

// PageRow — a page by its title: what group it belongs to and when it last
// changed under it. A search result also says where the words are.
function PageRow({ file, terms, snippet, grouped, onOpen }) {
  const id = groupId(file.path);
  const Icon = ICONS[id] || Folder;
  const title = pageTitle(file);
  // The words were found in the title itself: once is enough.
  const excerpt = cleanSnippet(snippet);
  return (
    <button type="button" class="bk-row" data-path={file.path} onClick={() => onOpen(file.path)}>
      <span class="bk-ico" aria-hidden="true"><Icon size={16} /></span>
      <span class="bk-main">
        <span class="bk-t">{terms ? <SearchSnippet text={title} terms={terms} /> : title}</span>
        {excerpt && excerpt !== title && <span class="bk-snip"><SearchSnippet text={excerpt} terms={terms} /></span>}
        <span class="bk-d">{[!grouped && groupName(id, true), changed(file)].filter(Boolean).join(" · ")}</span>
      </span>
    </button>
  );
}

// More — the end of what is drawn: nearing it draws the next step.
function More({ onNear }) {
  const ref = useRef(null);
  useEffect(() => {
    const io = new IntersectionObserver((entries) => { if (entries.some((e) => e.isIntersecting)) onNear(); }, { root: scrollerOf(ref.current), rootMargin: "800px" });
    io.observe(ref.current);
    return () => io.disconnect();
  }, []);
  return <div ref={ref} class="bk-more" aria-hidden="true" />;
}

// ── A page ───────────────────────────────────────────────────────────────

function BookPage({ ownerId, path, trail, files, slice }) {
  const root = useRef(null);
  const file = files.find((f) => f.path === path) || { path };
  const here = slice.openOwnerId === ownerId && slice.openPath === path;
  const status = here ? slice.openStatus : "loading";
  const ready = status === "ready";
  const draft = path === SUMMARY_PATH ? slice.bookDrafts?.[ownerId] : undefined;
  const editing = ready && slice.openEditable && draft != null;
  const title = pageTitle(file);
  const html = useMemo(() => (ready ? renderMarkdown(pageBody(slice.openBody, title)) : ""), [ready, slice.openBody, title]);
  const leave = usePlace(root, `${ownerId}|${trail.join(">")}`, ready);
  useEffect(() => { openBookFile(ownerId, path); }, [ownerId, path]);

  // A link to another page opens it here; anything else that is not on the
  // web leads nowhere from the book.
  const onClick = (e) => {
    const a = e.target.closest?.("a[href]");
    if (!a) return;
    const href = a.getAttribute("href");
    if (/^(https?:|mailto:)/i.test(href)) { a.target = "_blank"; a.rel = "noopener noreferrer"; return; }
    e.preventDefault();
    const to = pageLink(path, href, files);
    if (to) { leave(); setSessionPanelPage(bookPagePanelPage([...trail, to])); }
    else if (!href.startsWith("#")) addToast({ title: "That page isn't in the book", type: "info" });
  };

  if (status === "error") {
    return (
      <div class="bk-state" role="alert">
        <span class="bk-state-t">This page didn't open</span>
        <span>It may have moved. Try again, or go back to the book.</span>
        <button type="button" class="ow-btn" onClick={() => openBookFile(ownerId, path)}>Try again</button>
      </div>
    );
  }
  if (editing) return <EditPage ownerId={ownerId} path={path} title={title} slice={slice} draft={draft} />;
  return (
    <article class="bk-page" ref={root} aria-busy={!ready}>
      <h1 class="bk-page-t">{title}</h1>
      <div class="bk-page-meta">
        <span>{file.modified ? `Last changed ${lower(changed(file))}` : ""}</span>
        {ready && slice.openEditable && (
          <button type="button" class="ow-btn bk-edit-btn" onClick={() => startBookDraft(ownerId)}><Pencil size={14} aria-hidden="true" />Edit</button>
        )}
      </div>
      {ready && <div class="zl-prose bk-prose" onClick={onClick} dangerouslySetInnerHTML={{ __html: html }} />}
    </article>
  );
}

const lower = (s) => s.replace(/^(Today|Yesterday)/, (w) => w.toLowerCase());

// EditPage — the project summary is the one page the server lets the user
// write: every session here starts from it. What is typed waits in the store
// (data/owners.js), so ‹ never loses it. When the owner wrote the page
// meanwhile, neither text is lost: both can be read, and replacing the new one
// is asked for by name.
function EditPage({ ownerId, path, title, slice, draft }) {
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  const [latest, setLatest] = useState(false);
  const [again, setAgain] = useState(false);
  const dirty = draftDirty(draft);
  const behind = draftBehind(draft, slice.openRevision);
  useEffect(() => {
    if (!asking) return undefined;
    const timer = setTimeout(() => setAsking(false), 4000);
    return () => clearTimeout(timer);
  }, [asking]);
  // Leaving with nothing typed leaves nothing behind.
  useEffect(() => () => {
    if (!draftDirty(ownersSlice(store.get()).bookDrafts?.[ownerId])) dropBookDraft(ownerId);
  }, [ownerId]);
  const save = () => {
    setBusy(true);
    saveBookDraft(ownerId, path, { over: behind })
      // Refused twice, the screen would look the same: show what is new.
      .then((r) => { if (r === "changed" && behind) { setAgain(true); setLatest(true); } else if (r === "saved") { setAgain(false); setLatest(false); } })
      .catch((error) => addToast({ title: "Not saved. Your text is still here", detail: String(error.message || error), type: "error" }))
      .finally(() => setBusy(false));
  };
  return (
    <div class="bk-edit">
      {behind && (
        <div class="bk-behind" role="alert">
          <span>{again
            ? "The owner changed it again, so your text was not saved. Read the new version before you replace it."
            : "The owner changed this page while you were writing. Copy what you need before you replace it."}</span>
          <span class="bk-behind-tabs" role="tablist" aria-label="Versions">
            <button type="button" role="tab" aria-selected={!latest} class={`ow-filter-pill${latest ? "" : " is-on"}`} onClick={() => setLatest(false)}>Your text</button>
            <button type="button" role="tab" aria-selected={latest} class={`ow-filter-pill${latest ? " is-on" : ""}`} onClick={() => setLatest(true)}>The owner's</button>
          </span>
        </div>
      )}
      {behind && latest
        ? <Field key="latest" as="textarea" mono class="bk-edit-f" readOnly value={slice.openBody} spellcheck={false} aria-label={`${title}, the owner's version`} />
        : <Field key="mine" as="textarea" mono class="bk-edit-f" value={draft.text} spellcheck={false} aria-label={title} onInput={(e) => typeBookDraft(ownerId, e.currentTarget.value)} />}
      <div class="bk-edit-foot">
        <button type="button" class={`ow-btn is-quiet${asking ? " is-asking" : ""}`} disabled={busy} onClick={() => (dirty && !asking ? setAsking(true) : dropBookDraft(ownerId))}>
          {asking ? "Discard your text?" : "Cancel"}
        </button>
        <Button variant="solid" size="lg" disabled={!dirty || busy} onClick={save}>{busy ? "Saving…" : behind ? "Replace with yours" : "Save"}</Button>
      </div>
    </div>
  );
}

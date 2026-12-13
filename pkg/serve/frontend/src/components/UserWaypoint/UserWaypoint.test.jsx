import { expect, mock, test } from "bun:test";

const css = await Bun.file(new URL("./UserWaypoint.css", import.meta.url)).text();

// These tests call UserWaypoint as a plain function, outside any render, and
// it uses useState. That worked only because another test file's global
// mock.module("preact/hooks") leaked into this one -- bun's module mocks are
// process-wide and are never restored. The leak was load-order dependent, so
// this file passed or failed depending on what ran beside it.
//
// Nothing to do with the migration itself: it surfaced when the status line
// stopped importing ModelPill and the import graph shifted. The fix is for
// this file to declare the hooks it needs instead of borrowing someone else's
// accident.
// Spread the real hooks first. bun's mock.module replaces the module for the
// whole process and never restores it, so a factory that lists only some hooks
// deletes the rest for every file loaded afterwards -- that is the
// "Export named 'useMemo' not found" that appears only when these files run
// beside one another.
const realHooks = await import("preact/hooks");
mock.module("preact/hooks", () => ({
  ...realHooks,
  useState(initial) { return [typeof initial === "function" ? initial() : initial, () => {}]; },
  useEffect() {},
  useLayoutEffect() {},
  useRef(initial) { return { current: initial }; },
  useCallback(callback) { return callback; },
  useMemo(factory) { return factory(); },
  useContext(context) { return context?._defaultValue; },
  useReducer(reducer, initial) { return [initial, () => {}]; },
  useErrorBoundary() { return [undefined, () => {}]; },
  useId() { return "test-id"; },
  useDebugValue() {},
  useImperativeHandle() {},
}));

const { Reply, RotateCcw } = await import("lucide-preact");
const { UserWaypoint, RewindConfirm } = await import("./UserWaypoint.jsx");
const {
  WaypointAttachments,
  AttachmentRow,
  attachmentImageSrc,
  attachmentBytes,
  attachmentType,
} = await import("./WaypointAttachments.jsx");

function descendants(node, nodes = []) {
  if (node == null || typeof node === "string") return nodes;
  if (Array.isArray(node)) {
    for (const child of node) descendants(child, nodes);
    return nodes;
  }
  nodes.push(node);
  const children = node.props?.children;
  for (const child of Array.isArray(children) ? children : [children]) descendants(child, nodes);
  return nodes;
}

function byClass(node, className) {
  return descendants(node).find((child) => child.props?.class === className);
}

function textContent(node) {
  if (node == null) return "";
  if (typeof node === "string") return node;
  if (typeof node === "number") return String(node);
  const children = node.props?.children;
  return (Array.isArray(children) ? children : [children]).map(textContent).join("");
}

// A row is an AttachmentRow component (it holds its own broken-thumbnail
// state), so a static vnode walk of the skirt does not expand it: render the
// row itself when the assertion is about what a row paints.
function rows(node) {
  return descendants(node).filter((child) => child.props?.attachment != null);
}

function imageNode(node) {
  return descendants(node).find((child) => child.type === "img");
}

function renderRow(attachment, sessionId, onOpenImage) {
  return AttachmentRow({ attachment, sessionId, onOpenImage });
}

test("user message text preserves authored line breaks", () => {
  // ConversationStream gives each waypoint one raw-text paragraph. Keeping
  // whitespace here lets that paragraph retain its intentional newlines
  // without turning each line into a separate paragraph and its margin.
  expect(css).toMatch(/\.zl-user-body\s*\{[^}]*white-space:\s*pre-wrap\s*;/s);
});

test("the hour reaches the DOM as an hour, never as an epoch", () => {
  // The bug this component shipped with: the projection handed it
  // `msg.timestamp` (epoch seconds) and the old markup printed `time`
  // verbatim, so a fix that only renamed the field would have painted
  // 1789423841 on screen.
  const waypoint = UserWaypoint({ time: 1789423841, children: <p>hi</p> });
  const text = textContent(waypoint);
  expect(text).not.toContain("1789423841");
  expect(text).toMatch(/\d{1,2}:\d{2}/);
});

test("a message with no time renders no hour and no placeholder", () => {
  const waypoint = UserWaypoint({ children: <p>hi</p> });
  expect(byClass(waypoint, "zl-user-clock")).toBeUndefined();
  expect(textContent(waypoint)).toBe("hi");
});

test("the foot is always present, so a message without an hour keeps its rhythm", () => {
  const waypoint = UserWaypoint({ children: <p>hi</p> });
  expect(byClass(waypoint, "zl-user-foot")).toBeDefined();
  expect(byClass(waypoint, "zl-user-gutter")).toBeUndefined();
});

test("the user foot places reactions before the right-aligned actions, separator and time", () => {
  const waypoint = UserWaypoint({ reactionPills: "👀", time: "09:12", onQuote() {}, onRewind() {} });
  const foot = byClass(waypoint, "zl-user-foot");
  const [pills, rail, separator, time] = foot.props.children;
  expect(pills).toBe("👀");
  expect(rail.props.class).toBe("zl-user-rail");
  expect(rail.props.children.filter(Boolean).map((button) => button.props.title)).toEqual(["Quote", "Rewind here"]);
  expect(separator.props.class).toBe("zl-user-sep");
  expect(time.type).toBe("time");
  expect(textContent(time)).toBe("09:12");
  expect(css).toMatch(/\.zl-user-foot\s*\{[^}]*justify-content:\s*flex-end;/);
});

test("the user foot has no dangling separator with just the time or just actions", () => {
  for (const props of [{ time: "09:12" }, { onQuote() {} }, { onRewind() {} }]) {
    const foot = byClass(UserWaypoint(props), "zl-user-foot");
    expect(byClass(foot, "zl-user-sep")).toBeUndefined();
    expect(foot.props.children.filter(Boolean)).toHaveLength(1);
  }
});

test("an image attachment with data renders a data URL thumbnail", () => {
  let opened = null;
  const attachment = { type: "image", data: "aGVsbG8=", mime_type: "image/png", filename: "proof.png" };
  const row = renderRow(attachment, undefined, (a) => {
    opened = a;
  });
  const image = imageNode(row);

  expect(row.type).toBe("button");
  expect(image.props.src).toBe("data:image/png;base64,aGVsbG8=");
  expect(textContent(row)).toContain("proof.png");
  row.props.onClick();
  expect(opened).toEqual(attachment);
});

test("a persisted image attachment renders an endpoint thumbnail", () => {
  const row = renderRow(
    { type: "image", attachment_id: "att_1", mime_type: "image/png", filename: "proof.png" },
    "session/1"
  );

  expect(imageNode(row).props.src).toBe("/api/sessions/session%2F1/attachments/att_1");
});

test("a persisted image without a session renders an unavailable chip", () => {
  const row = renderRow({ type: "image", attachment_id: "att_1", mime_type: "image/png", filename: "proof.png" });

  expect(row.props.class).toContain("wp-attachment-chip");
  expect(imageNode(row)).toBeUndefined();
});

test("a persisted image with a non-inline MIME renders an unavailable chip", () => {
  const row = renderRow(
    { type: "image", attachment_id: "att_1", mime_type: "image/svg+xml", filename: "proof.svg" },
    "s1"
  );

  expect(row.props.class).toContain("wp-attachment-chip");
  expect(imageNode(row)).toBeUndefined();
});

test("attachmentImageSrc prefers inline data and otherwise requires a session-backed raster attachment", () => {
  expect(attachmentImageSrc({ type: "image", data: "aGVsbG8=", mime_type: "image/png" }, "s1"))
    .toBe("data:image/png;base64,aGVsbG8=");
  expect(attachmentImageSrc({ type: "image", attachment_id: "att_1", mime_type: "image/jpeg" }, "s1"))
    .toBe("/api/sessions/s1/attachments/att_1");
  expect(attachmentImageSrc({ type: "image", attachment_id: "att_1", mime_type: "image/png" }))
    .toBeNull();
  expect(attachmentImageSrc({ type: "image", attachment_id: "att_1", mime_type: "image/svg+xml" }, "s1"))
    .toBeNull();
});

test("a stripped image attachment renders an image chip, not an image", () => {
  const row = renderRow({ type: "image", data: "", mime_type: "image/jpeg", filename: "Image" });

  expect(row.props.class).toContain("wp-attachment-chip");
  expect(imageNode(row)).toBeUndefined();
  expect(textContent(row)).toContain("Image");
});

test("a document attachment with no session renders an unavailable row", () => {
  const row = renderRow({ type: "document", data: "", mime_type: "application/pdf", filename: "notes.pdf" });

  expect(row.props.class).toContain("wp-attachment-chip");
  expect(textContent(row)).toContain("notes.pdf");
});

test("an optimistic document is an unavailable chip rather than a download link", () => {
  const row = renderRow({ type: "document", mime_type: "application/vnd.ms-excel", filename: "informe.xls" }, "s1");

  expect(row.type).toBe("span");
  expect(row.props.class).toContain("wp-attachment-chip");
  expect(textContent(row)).toContain("informe.xls");
});

test("a persisted document row downloads from its attachment endpoint", () => {
  const row = renderRow(
    { type: "document", attachment_id: "att_file", mime_type: "text/csv", filename: "report.csv" },
    "session/1"
  );

  expect(row.type).toBe("a");
  expect(row.props.href).toBe("/api/sessions/session%2F1/attachments/att_file");
  expect("download" in row.props).toBe(true);
});

test("a single attachment is one row with no header", () => {
  const skirt = WaypointAttachments({
    attachments: [{ type: "image", attachment_id: "a1", attachment_size: 1024, mime_type: "image/png", filename: "one.png" }],
    sessionId: "s1",
  });

  expect(skirt.props.class).toContain("skirt");
  expect(byClass(skirt, "skirt-head")).toBeUndefined();
  expect(rows(skirt)).toHaveLength(1);
});

test("several attachments get a header with the count and total weight", () => {
  const skirt = WaypointAttachments({
    attachments: [
      { type: "image", attachment_id: "a1", attachment_size: 2048, mime_type: "image/png", filename: "one.png" },
      { type: "document", attachment_id: "a2", attachment_size: 1024, mime_type: "application/pdf", filename: "two.pdf" },
      { type: "document", attachment_id: "a3", attachment_size: 1024, mime_type: "text/csv", filename: "three.csv" },
    ],
    sessionId: "s1",
  });

  expect(textContent(byClass(skirt, "skirt-head"))).toContain("3 attachments");
  expect(textContent(byClass(skirt, "skirt-head"))).toContain("4.0 KB");
  expect(rows(skirt)).toHaveLength(3);
});

test("eight attachments show three rows and fold the rest behind N more", () => {
  const attachments = Array.from({ length: 8 }, (_, i) => ({
    type: "document",
    attachment_id: `a${i}`,
    attachment_size: 1024,
    mime_type: "text/plain",
    filename: `file-${i}.txt`,
  }));
  const skirt = WaypointAttachments({ attachments, sessionId: "s1" });
  const fold = descendants(skirt).find((node) => Array.isArray(node.props?.rest));

  expect(rows(skirt)).toHaveLength(3);
  expect(fold.props.rest).toHaveLength(5);
  expect(fold.props.rest.map((a) => a.filename)).toContain("file-3.txt");
  expect(textContent(skirt)).not.toContain("file-7.txt");
});

test("attachmentBytes falls back to the base64 payload length", () => {
  expect(attachmentBytes({ attachment_size: 4096 })).toBe(4096);
  expect(attachmentBytes({ data: "aGVsbG8=" })).toBe(5);
  expect(attachmentBytes({})).toBe(0);
});

test("attachmentType prefers the filename extension over the mime subtype", () => {
  expect(attachmentType({ filename: "pricing.tsx", mime_type: "text/plain" })).toBe("TSX");
  expect(attachmentType({ mime_type: "image/svg+xml" })).toBe("SVG");
});

test("a text-only waypoint has no attachments strip", () => {
  expect(WaypointAttachments({ attachments: [] })).toBeNull();
});

test("a parent task is an ordinary cell carrying a marked label", () => {
  const waypoint = UserWaypoint({
    tone: "parent",
    accent: "teal",
    label: "From the parent agent",
    children: <p>Review this change.</p>,
  });
  const card = descendants(waypoint).find((node) =>
    String(node.props?.class || "").split(/\s+/).includes("zl-user")
    && String(node.props?.class || "").split(/\s+/).includes("is-parent")
  );

  expect(card).toBeDefined();
  // The accent still travels with it — the mark is painted from this variable
  // (UserWaypoint.css `.is-parent .zl-user-label::before`), so losing it would
  // lose the mark, not just a colour.
  expect(card.props.style).toEqual({ "--waypoint-accent": "var(--teal)" });
  expect(textContent(waypoint)).toContain("From the parent agent");
  expect(textContent(waypoint)).not.toContain("You");
});

// The cell itself must stay an ordinary user message: the whole difference is
// the label's mark. An edge down the cell made the one message on the screen
// that is NOT the user's the only one wearing a rule.
test("a parent task wears no edge of its own", () => {
  expect(css).not.toMatch(/\.zl-user\.is-parent \.zl-user-cell/);
  expect(css).toMatch(/\.zl-user\.is-parent \.zl-user-label::before/);
});

test("an ordinary user message is a bare cell, not a You label", () => {
  const waypoint = UserWaypoint({ time: "09:12", children: <p>Steer the child.</p> });
  const card = descendants(waypoint).find((node) =>
    String(node.props?.class || "").split(/\s+/).includes("zl-user")
  );

  expect(card).toBeDefined();
  expect(String(card.props.class).split(/\s+/)).not.toContain("is-parent");
  expect(textContent(waypoint)).not.toContain("You");
  expect(textContent(waypoint)).toContain("09:12");
  expect(textContent(waypoint)).toContain("Steer the child.");
});

// A folded message (the owner's assignments). useState is stubbed above, so
// only the shut state renders here; opening is exercised in the browser.
test("folded, the owner's message shows its summary and not its body", () => {
  const waypoint = UserWaypoint({
    time: "09:12",
    label: "From the owner · Moa",
    tone: "parent",
    collapsible: true,
    summary: "Encargo: la skill book-init",
    children: <p>Cuatro mil caracteres de encargo.</p>,
  });
  const text = textContent(waypoint);
  const toggle = descendants(waypoint).find((node) =>
    String(node.props?.class || "").split(/\s+/).includes("zl-user-disc")
  );

  expect(toggle).toBeDefined();
  expect(toggle.props["aria-expanded"]).toBe(false);
  // The label is still there: folding must not cost the reader who is talking.
  expect(text).toContain("From the owner · Moa");
  expect(text).toContain("Encargo: la skill book-init");
  expect(text).not.toContain("Cuatro mil caracteres de encargo.");
});

test("a message that is not folded keeps the markup it always had", () => {
  const waypoint = UserWaypoint({
    time: "09:12",
    label: "From the owner · Moa",
    tone: "parent",
    children: <p>Pushea la rama.</p>,
  });
  const toggle = descendants(waypoint).find((node) =>
    String(node.props?.class || "").split(/\s+/).includes("zl-user-disc")
  );

  expect(toggle).toBeUndefined();
  expect(textContent(waypoint)).toContain("Pushea la rama.");
});

// Same disclosure grammar as the event block and the voice call: the chevron
// turns, and it does not move for a reader who asked for no motion.
test("the fold borrows the transcript's disclosure grammar", () => {
  expect(css).toMatch(/\.zl-user-disc\[aria-expanded="true"\] \.zl-user-chev/);
  expect(css).toMatch(/prefers-reduced-motion[\s\S]*\.zl-user-chev \{ transition: none; \}/);
});

test("Rewind from the user foot or menu goes through the same confirmation, never while busy", () => {
  const onRewind = mock(() => {});
  const onRewindOpenChange = mock(() => {});
  const draw = (rewindOpen, rewindDisabled) => UserWaypoint({ onRewind, onRewindOpenChange, rewindOpen, rewindDisabled, onQuote() {} });
  const buttons = node => byClass(node, "zl-user-rail").props.children.filter(Boolean);
  const confirmation = node => descendants(node).find(v => v.type === RewindConfirm).props;
  const [reply, rewind] = buttons(draw(false, false));
  expect(reply.props.children.type).toBe(Reply);
  expect(rewind.props.children.type).toBe(RotateCcw);
  for (const button of [reply, rewind]) expect(button.props.children.props).toMatchObject({ size: 14, strokeWidth: 1.75 });
  rewind.props.onClick();
  expect(onRewindOpenChange).toHaveBeenCalledWith(true);
  expect(onRewind).not.toHaveBeenCalled();
  const busy = draw(true, true);
  expect(buttons(busy)[1].props.disabled).toBe(true);
  expect(confirmation(busy).open).toBe(false);
  const dialog = confirmation(draw(true, false));
  expect(dialog.open).toBe(true);
  dialog.onConfirm();
  expect(onRewind).toHaveBeenCalledTimes(1);
});

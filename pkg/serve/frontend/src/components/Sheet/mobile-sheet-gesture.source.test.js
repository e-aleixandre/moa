import { test, expect } from "bun:test";
import fs, { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";

// Guardian for the mobile modal chassis (decisions/nav-sheets-settings.md):
// every surface a phone user can dismiss must be dismissible by gesture, and a
// grabber that does not drag is a lie. A new modal surface that is not built on
// useSheetDismiss / MobileSheet / PickerSheet / the generic Sheet (which wraps
// useSheetDismiss on the phone) fails here, naming the file.
//
// A surface that genuinely must not swipe away goes in EXEMPT with its reason;
// stale entries fail too, so the list can only shrink.

const SRC = new URL("../..", import.meta.url).pathname;

const GESTURE = /useSheetDismiss|<MobileSheet\b|<PickerSheet\b|<Sheet\b|useEdgeSwipeBack|useEdgeSwipeDrawer/;
const EXEMPT = {
  "layout/mobile/SessionDrawer/SessionDrawer.jsx": "side drawer: opens and closes with useEdgeSwipeDrawer, wired in the screen",
  "components/VoiceCall/VoiceCall.jsx": "a call takes the screen on purpose",
  "components/SessionPanel/SessionPanel.jsx": "the phone shows it inside MobileSheet (MobileConversationScreen); this is the desktop dialog",
  "components/Tasks/TasksScreen.jsx": "desktop-only dialog, no phone surface",
  "components/Tasks/SendLater.jsx": "phone uses MobileSheet from Composer; this is the desktop popover",
};

function jsxFiles(dir, out = []) {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name);
    if (statSync(full).isDirectory()) {
      if (name === "catalog") continue;
      jsxFiles(full, out);
    } else if (name.endsWith(".jsx") && !name.includes(".test.")) out.push(full);
  }
  return out;
}

const DIALOG = /role=(?:"dialog"|\{[^}]*["']dialog["'])/;

const files = jsxFiles(SRC).map((full) => ({ rel: full.slice(SRC.length), src: readFileSync(full, "utf8") }));
const fileOf = (rel) => files.find((f) => f.rel === rel);

test("every dialog surface has a dismiss gesture or a documented exemption", () => {
  const offenders = files
    .filter((f) => DIALOG.test(f.src))
    .filter((f) => !GESTURE.test(f.src) && !(f.rel in EXEMPT))
    .map((f) => f.rel);
  expect(offenders).toEqual([]);
});

test("exemptions are real: a listed file still exists and still needs the exemption", () => {
  for (const rel of Object.keys(EXEMPT)) {
    const f = fileOf(rel);
    expect(f, `${rel} no longer exists: drop it from EXEMPT`).toBeTruthy();
    expect(DIALOG.test(f.src) && !GESTURE.test(f.src), `${rel} is exempt but no longer needs to be`).toBe(true);
  }
});

test("a drawn grabber is wired to a drag", () => {
  const offenders = files
    .filter((f) => /class=["'`{][^"'`]*\b(?:grab|zi-grab|msheet-grab|sheet-grab)\b/.test(f.src))
    .filter((f) => !/useSheetDismiss|<MobileSheet\b|<PickerSheet\b/.test(f.src) && f.rel !== "components/Sheet/Sheet.jsx")
    .map((f) => f.rel);
  expect(offenders).toEqual([]);
});

test("the generic Sheet is a draggable bottom sheet on the phone", () => {
  const src = fileOf("components/Sheet/Sheet.jsx").src;
  expect(src).toContain("useSheetDismiss");
  expect(src).toContain('class="sheet-grab"');
  expect(src).toContain("dragBind");
  expect(src).toContain("viewerGrabAllowed");
});

test("the surfaces that drew a dead grabber now drag", () => {
  for (const rel of ["components/CommandPalette/CommandPalette.jsx", "components/InboxView/InboxView.jsx"]) {
    const src = fileOf(rel).src;
    expect(src, rel).toContain("useSheetDismiss");
    expect(src, rel).toContain("dragBind");
    expect(src, rel).toContain("veilRef");
  }
});

test("viewers close by dragging down; artifacts go back from the edge", () => {
  expect(fileOf("components/FileViewer/FileViewer.jsx").src).toMatch(/\n\s+viewer\n/);
  expect(fileOf("components/LivePreview/LivePreview.jsx").src).toMatch(/<Sheet [^>]*\bpage\b/);
  const artifacts = fileOf("components/Artifacts/ArtifactsDrawer.jsx").src;
  expect(artifacts).toContain("useEdgeSwipeBack");
  expect(artifacts).toContain("swipeBind");
});

test("the artifacts edge swipe leaves zoomed images, players and PDFs to themselves", () => {
  const src = fileOf("components/Artifacts/ArtifactsDrawer.jsx").src;
  expect(src).toMatch(/ignore:\s*'[^']*\.af-image-wrap\.is-zoomed[^']*\.mv-stage[^']*\.mv-pdf/);
  expect(fs.readFileSync(new URL("../../hooks/useEdgeSwipeBack.js", import.meta.url), "utf8")).toContain("closest?.(ignore)");
});

test("Settings is a place, not a sheet: no dialog, no scrim, a page goes back from the edge", () => {
  const src = fileOf("components/GlobalSettings/GlobalSettings.jsx").src;
  expect(DIALOG.test(src)).toBe(false);
  expect(src).not.toContain("useSheetDismiss");
  expect(src).not.toContain("zl-set-scrim");
  expect(src).toContain("useEdgeSwipeBack");
  expect(src).toContain("<PlaceMenu");
});

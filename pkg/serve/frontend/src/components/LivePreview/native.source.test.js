import { expect, test } from "bun:test";
import { readFileSync, readdirSync } from "node:fs";
import { PreviewLinkPills } from "./PreviewLinkPills.jsx";

const read = (name) => readFileSync(new URL(name, import.meta.url), "utf8");
const jsx = read("./LivePreview.jsx");
const css = read("./LivePreview.css");

// The redesign (decisions/live-preview-rediseno.md): the phone's iframe is a
// native surface. Nothing synthetic may come back over it.
test("nothing of moa's is laid over the app to catch its touches", () => {
  for (const gone of ["TouchZoomOverlay", "DesktopPanLayer", "zoomlayer", "panlayer", "lp-pill\"", "scroll-chain", "zoom.js"]) {
    expect(jsx).not.toContain(gone);
  }
  expect(css).not.toContain(".live-preview-zoomlayer");
  expect(css).not.toContain(".lp-pill {");
  const files = readdirSync(new URL(".", import.meta.url));
  expect(files).not.toContain("zoom.js");
  expect(files).not.toContain("scroll-chain.js");
});

test("the stage and the frame never opt out of native touch", () => {
  const stage = css.match(/\.live-preview-stage \{[^}]*\}/)[0];
  const scroller = css.match(/\.live-preview-scroller \{[^}]*\}/)[0];
  expect(stage).not.toContain("touch-action");
  expect(scroller).not.toContain("touch-action");
});

test("the frame can download and open popups that escape the sandbox", () => {
  expect(jsx).toContain("allow-downloads");
  expect(jsx).toContain("allow-popups-to-escape-sandbox");
});

test("closing the panel does not take the shared listener down, and the address is the server's", () => {
  expect(jsx).not.toContain("deactivatePreview");
  expect(jsx).not.toContain("localStorage");
  expect(jsx).toContain("session_url");
});

test("the desktop split has no stream and no compact composer beside the real chat", () => {
  // Both are mounted only in the non-split branch.
  const splitBranch = jsx.slice(jsx.indexOf("{split ? ("), jsx.indexOf(") : (\n          <>\n            {composerOpen"));
  expect(splitBranch).not.toContain("PreviewStream");
  expect(splitBranch).not.toContain("PreviewComposer");
});

test("Open in a tab is a real link, and the split offers Maximize", () => {
  expect(jsx).toContain('target="_blank"');
  expect(jsx).toContain('aria-label="Open in a new tab"');
  expect(jsx).toContain('"Maximize"');
});

test("a turn naming a local address offers one tap, and one without offers nothing", () => {
  const opened = [];
  const tree = PreviewLinkPills({ text: "Try http://localhost:5173/billing now", onOpen: (u) => opened.push(u) });
  const button = tree.props.children[0].props.children ? tree.props.children[0] : null;
  expect(button.props.onClick).toBeTruthy();
  button.props.onClick();
  expect(opened).toEqual(["http://localhost:5173/billing"]);
  expect(PreviewLinkPills({ text: "no address here", onOpen: () => {} })).toBeNull();
});

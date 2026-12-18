import { expect, test } from "bun:test";
import { render } from "preact";
import { installMiniDom } from "../../testing/mini-dom.js";
import { mentionTarget, renderPill } from "./MentionedText.jsx";

const owners = [{ id: "o1", name: "Infra", session_id: "s-infra" }];

test("an owner in the roster opens its conversation; one that is gone is deleted", () => {
  expect(mentionTarget({ type: "owner", id: "o1" }, owners, new Set())).toMatchObject({ open: "s-infra" });
  expect(mentionTarget({ type: "owner", id: "o9" }, owners, new Set())).toBeNull();
});

test("a session in the store opens itself; one that is not there is deleted", () => {
  expect(mentionTarget({ type: "session", id: "s1" }, owners, new Set(["s1"]))).toEqual({ open: "s1" });
  expect(mentionTarget({ type: "session", id: "s2" }, owners, new Set(["s1"]))).toBeNull();
});

test("the full mention stays in the title and only its label can truncate", () => {
  const restore = installMiniDom();
  const span = document.createElement("span");
  const mention = { type: "session", id: "s1", label: "Update Symfony on the backend" };
  try {
    renderPill(span, mention, { open: "s1" });
    const [label] = span.byClass("md-mention-label");
    expect(label.localName).toBe("span");
    expect(label.textContent).toBe(`@${mention.label}`);
    expect(span.title).toBe(label.textContent);
    expect(span.byClass("md-mention-tag")).toHaveLength(0);

    renderPill(span, mention, null);
    const [tag] = span.byClass("md-mention-tag");
    expect(tag.textContent).toBe("deleted");
    expect(tag.parentNode).toBe(span);
    expect(span.byClass("md-mention-label")[0].textContent).toBe(span.title);
  } finally {
    render(null, span);
    restore();
  }
});

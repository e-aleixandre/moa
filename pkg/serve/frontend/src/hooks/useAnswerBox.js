import { useEffect } from "preact/hooks";
import { onViewportSettled } from "./settled-viewport.js";

// useAnswerBox — while the conversation's own question is answered in words,
// the phone's screen is only what the keyboard leaves visible: `.mconv` gets
// `data-answering`, `--kb-top` and `--kb-height`, its stylesheet pushes what
// is under the transcript out of it, and the question's foot is brought into
// view with the field right above it.
//
// The composer goes with it, so in doubt there is no box. iOS shrinks only the
// visual viewport, which nothing else does. Android shrinks the page, as a
// split screen or a resized window also do: that counts only against the
// height the field was tapped at, and only right after the tap. The question
// owns the box: with no question, or no focus in it, there is none.
const KEYBOARD_MIN = 150;
const OPENS_WITHIN = 1500;
// Pressing Submit takes the focus away before the click, and the button must
// not move under the finger meanwhile.
const PRESS = 180;

export function useAnswerBox(ref, asking) {
  useEffect(() => {
    const card = ref.current;
    const screen = card?.closest?.(".zl-transcript")?.closest(".mconv");
    const vv = globalThis.visualViewport;
    if (!asking || !screen || !vv) return undefined;
    let width = window.innerWidth;
    let whole = window.innerHeight;
    let tapped = -Infinity;
    let height = 0; // the box's, 0 while there is none
    let leaving = null;

    const drop = () => {
      height = 0;
      screen.removeAttribute("data-answering");
    };
    const sync = () => {
      const active = document.activeElement;
      const field = isField(active) && card.contains(active);
      if (!field && !(height && (active === document.body || card.contains(active)))) {
        drop();
        return;
      }
      if (vv.scale > 1.01) return;
      if (window.innerWidth !== width) {
        width = window.innerWidth;
        whole = window.innerHeight;
      }
      const covered = window.innerHeight - vv.height > KEYBOARD_MIN;
      const shrunk = whole - window.innerHeight > KEYBOARD_MIN
        && (height > 0 || performance.now() - tapped < OPENS_WITHIN);
      if (!covered && !shrunk) {
        drop();
        return;
      }
      const less = !height || vv.height < height;
      height = vv.height;
      screen.setAttribute("data-answering", "");
      screen.style.setProperty("--kb-top", `${vv.offsetTop}px`);
      screen.style.setProperty("--kb-height", `${height}px`);
      if (field && less) reveal(card);
    };
    const tap = ({ target }) => {
      if (height || !isField(target)) return;
      width = window.innerWidth;
      whole = window.innerHeight;
      tapped = performance.now();
    };
    const focused = (event) => {
      if (card.contains(event.target)) tap(event);
      sync();
    };
    const left = () => {
      clearTimeout(leaving);
      leaving = setTimeout(() => {
        if (!card.contains(document.activeElement)) drop();
      }, PRESS);
    };
    // Typed in after scrolling away from it.
    const typed = ({ target }) => {
      if (height && isField(target)) reveal(card);
    };

    const stop = onViewportSettled(sync);
    card.addEventListener("pointerdown", tap);
    card.addEventListener("focusout", left);
    card.addEventListener("input", typed);
    document.addEventListener("focusin", focused);
    return () => {
      stop();
      clearTimeout(leaving);
      card.removeEventListener("pointerdown", tap);
      card.removeEventListener("focusout", left);
      card.removeEventListener("input", typed);
      document.removeEventListener("focusin", focused);
      drop();
    };
  }, [asking]);
}

const isField = (node) => !!node?.closest?.(".ask-free") && /^input$/i.test(node.localName);

const reveal = (card) => card.querySelector(".ask-user-prompt-foot")?.scrollIntoView({ block: "nearest" });

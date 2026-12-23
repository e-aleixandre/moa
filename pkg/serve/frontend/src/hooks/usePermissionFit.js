import { useLayoutEffect, useRef } from "preact/hooks";
import { markMore } from "./useMoreBelow.js";
import { onViewportSettled } from "./settled-viewport.js";

// usePermissionFit — on the phone, a permission never offers Allow without the
// start of its command above it. What is left for the card depends on the
// screen, the safe areas, the keyboard, the draft in the composer and whatever
// else is in the strip, so it is measured, not guessed from a media query: the
// real layout is tried first, and then what matters less gives way, one step
// at a time, until the command can be read. The steps are the stylesheet's
// ([data-fit~="1"]…); each one keeps the previous.
//
// It also marks the command that goes on below what is seen (data-more), and
// stands the screen on a keyboard that covers it, as iOS's does: scrolled by
// the browser instead, the command would leave the screen before its buttons.
const STEPS = ["", "1", "1 2", "1 2 3", "1 2 3 4"];
// With a field of the card in use, the composer can wait under the keyboard.
const TYPING = "1 2 3 5";
// Enough of the command: where it runs and two lines and a half of what, or
// all of it clear of the fade at the edge.
const READABLE = 100;
const FADE = 20;
const KEYBOARD_MIN = 150;
// A press takes the focus from the field before the click, and the button must
// not move under the finger meanwhile.
const PRESS = 180;

export function usePermissionFit(ref, permId, showingRule) {
  const reopen = useRef(null);
  useLayoutEffect(() => {
    const strip = ref.current;
    const screen = strip?.closest(".mconv");
    const card = strip?.querySelector(".zl-ask");
    const command = card?.querySelector(".zl-ask-cmd");
    const text = card?.querySelector(".zl-ask-cmd-text");
    const dock = screen?.querySelector(".mcomposer");
    if (!permId || !command || !text || !dock) return undefined;

    let field = null; // the one being typed in, as the layout knows it
    const typed = () => {
      const active = document.activeElement;
      field = /^(input|textarea)$/i.test(active?.localName) ? active : null;
    };

    let least = 0; // the first step tried

    const more = () => markMore(command);
    const readable = () => {
      const box = command.getBoundingClientRect();
      const end = (command.querySelector(".is-asked") || text).getBoundingClientRect().bottom - box.top + command.scrollTop;
      return box.height >= Math.min(end + FADE, READABLE)
        && card.scrollHeight <= card.clientHeight + 1
        && strip.getBoundingClientRect().bottom <= dock.getBoundingClientRect().top + 1;
    };
    const stand = () => {
      const vv = window.visualViewport;
      if (!vv || vv.scale > 1.01) return;
      const mine = field ? strip.contains(field) || dock.contains(field)
        : screen.hasAttribute("data-over-keyboard");
      const on = mine && window.innerHeight - vv.height > KEYBOARD_MIN;
      screen.toggleAttribute("data-over-keyboard", on);
      if (!on) return;
      screen.style.setProperty("--kb-top", `${vv.offsetTop}px`);
      screen.style.setProperty("--kb-height", `${vv.height}px`);
    };
    const clear = () => {
      screen.removeAttribute("data-over-keyboard");
      screen.removeAttribute("data-fit");
    };
    const fit = () => {
      // The conversation's own question is being answered: the strip waits
      // under the keyboard, and that box is the question's (useAnswerBox).
      if (screen.hasAttribute("data-answering")) {
        clear();
        return;
      }
      stand();
      const { scrollTop } = command;
      const steps = field && card.contains(field) ? [...STEPS.slice(0, 4), TYPING] : STEPS;
      for (const step of steps.slice(least)) {
        if (step) screen.setAttribute("data-fit", step);
        else screen.removeAttribute("data-fit");
        if (readable()) break;
      }
      command.scrollTop = scrollTop;
      more();
    };

    // The card is the same one for the next permission, and for the rule its
    // Always shows: each opens at its start. The rule may need less room, but
    // what had given way does not come back for it under the finger.
    reopen.current = (rule) => {
      least = rule && screen.getAttribute("data-fit")?.includes("2") ? 2 : 0;
      command.scrollTop = 0;
      fit();
    };
    typed();
    reopen.current();
    const stop = window.visualViewport ? onViewportSettled(fit) : null;
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(fit);
    for (const el of [screen, dock, strip, card, command, text]) sizes?.observe(el);
    let left = null;
    const moved = () => {
      clearTimeout(left);
      typed();
      fit();
    };
    const focused = () => {
      if (/^(input|textarea)$/i.test(document.activeElement?.localName)) moved();
    };
    const blurred = () => {
      clearTimeout(left);
      left = setTimeout(moved, PRESS);
    };
    command.addEventListener("scroll", more, { passive: true });
    screen.addEventListener("focusin", focused);
    screen.addEventListener("focusout", blurred);
    return () => {
      stop?.();
      sizes?.disconnect();
      clearTimeout(left);
      command.removeEventListener("scroll", more);
      screen.removeEventListener("focusin", focused);
      screen.removeEventListener("focusout", blurred);
      reopen.current = null;
      clear();
    };
  }, [permId]);
  useLayoutEffect(() => { reopen.current?.(showingRule); }, [showingRule]);
}

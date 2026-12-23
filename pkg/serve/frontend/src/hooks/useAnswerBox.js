import { useEffect } from "preact/hooks";

// useAnswerBox — while the conversation's own question is answered in words,
// the conversation is only what the keyboard leaves visible: `ref` gets
// `data-answering`, `--kb-top` and `--kb-height`, its stylesheet pushes what
// is under the transcript out of it, and the question's foot is brought into
// view with the field right above it.
//
// The keyboard is told by the height lost since the screen was last whole:
// iOS shrinks only the visual viewport, Android the page. The box lasts until
// the keyboard goes or the focus leaves the transcript, not until it leaves the
// field: pressing Submit does that, and it must not move under the finger.
const KEYBOARD_MIN = 150;

export function useAnswerBox(ref) {
  useEffect(() => {
    const vv = globalThis.visualViewport;
    const el = ref.current;
    if (!vv || !el) return undefined;
    let width = 0;
    let whole = 0;
    let height = 0; // the box's, 0 while there is none
    const sync = () => {
      if (vv.scale > 1.01) return;
      if (window.innerWidth !== width) {
        width = window.innerWidth;
        whole = 0;
      }
      whole = Math.max(whole, window.innerHeight);
      const active = document.activeElement;
      const field = answerField(active);
      const on = whole - vv.height > KEYBOARD_MIN && (!!field || (height > 0 && staysInTranscript(active)));
      el.toggleAttribute("data-answering", on);
      const shrank = !height || vv.height < height;
      height = on ? vv.height : 0;
      if (!on) return;
      el.style.setProperty("--kb-top", `${vv.offsetTop}px`);
      el.style.setProperty("--kb-height", `${vv.height}px`);
      if (field && shrank) reveal(field);
    };
    // Typed in after scrolling away from it.
    const typed = ({ target }) => {
      if (height && answerField(target)) reveal(target);
    };
    sync();
    vv.addEventListener("resize", sync);
    vv.addEventListener("scroll", sync);
    document.addEventListener("focusin", sync);
    el.addEventListener("input", typed);
    return () => {
      vv.removeEventListener("resize", sync);
      vv.removeEventListener("scroll", sync);
      document.removeEventListener("focusin", sync);
      el.removeEventListener("input", typed);
    };
  }, []);
}

const answerField = (node) => (node?.closest?.(".ask-free")?.closest(".zl-transcript") ? node : null);

const staysInTranscript = (node) => node === document.body
  || (!!node?.closest?.(".zl-transcript-frame") && !/^(INPUT|TEXTAREA)$/.test(node.tagName));

const reveal = (field) => field.closest(".ask-user-prompt")
  ?.querySelector(".ask-user-prompt-foot")?.scrollIntoView({ block: "nearest" });

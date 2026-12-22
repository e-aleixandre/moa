import { useEffect } from "preact/hooks";

// useKeyboardBox — keeps a full-height surface inside what the keyboard
// leaves visible. iOS shrinks only the visual viewport when the keyboard
// opens, so a surface sized by the layout keeps its foot under the keys;
// while it is open the element gets `--kb-top` and `--kb-height` and the
// attribute `data-keyboard`, and its stylesheet sizes itself with them. The
// field being typed in is then brought into view.
const KEYBOARD_MIN = 150;

export function useKeyboardBox(ref, on = true) {
  useEffect(() => {
    const vv = globalThis.visualViewport;
    if (!on || !vv) return undefined;
    let last = vv.height;
    const sync = () => {
      const el = ref.current;
      if (!el || vv.scale > 1.01) return;
      const open = window.innerHeight - vv.height > KEYBOARD_MIN;
      const shrank = vv.height < last - KEYBOARD_MIN;
      last = vv.height;
      el.toggleAttribute("data-keyboard", open);
      if (open) {
        el.style.setProperty("--kb-top", `${vv.offsetTop}px`);
        el.style.setProperty("--kb-height", `${vv.height}px`);
      }
      // Where the layout shrinks too (Android) only the field needs finding.
      if (shrank && el.contains(document.activeElement)) {
        document.activeElement.scrollIntoView?.({ block: "nearest" });
      }
    };
    sync();
    vv.addEventListener("resize", sync);
    vv.addEventListener("scroll", sync);
    return () => {
      vv.removeEventListener("resize", sync);
      vv.removeEventListener("scroll", sync);
    };
  }, [on]);
}

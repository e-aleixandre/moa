import { useLayoutEffect } from "preact/hooks";

// markMore — a scroller that goes on below what is seen carries `data-more`;
// its stylesheet draws the fade (PermissionCard.css).
export function markMore(el) {
  el.toggleAttribute("data-more", el.scrollHeight - el.clientHeight - el.scrollTop > 1);
}

export function useMoreBelow(ref, on = true) {
  useLayoutEffect(() => {
    const el = ref.current;
    if (!on || !el) return undefined;
    const mark = () => markMore(el);
    mark();
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(mark);
    sizes?.observe(el);
    el.addEventListener("scroll", mark, { passive: true });
    return () => {
      sizes?.disconnect();
      el.removeEventListener("scroll", mark);
    };
  }, [on]);
}

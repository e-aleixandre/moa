import { useRef } from "preact/hooks";

// How long a button has to have been where it is before a tap on it counts.
export const STEADY_MS = 600;

// useSteadyTap — `layout` is whatever decides which button is where. When it
// changes, a button that acts on something can appear under a finger already on
// its way down (a second tap on Revoke, now over the next row): taps are ignored
// until what is on screen has been there long enough to be what was meant.
//
// The first layout counts from the start: opening a page never eats a tap.
export function useSteadyTap(layout) {
  const last = useRef({ layout, at: -Infinity });
  if (last.current.layout !== layout) last.current = { layout, at: Date.now() };
  return (act) => () => {
    if (Date.now() - last.current.at >= STEADY_MS) act();
  };
}

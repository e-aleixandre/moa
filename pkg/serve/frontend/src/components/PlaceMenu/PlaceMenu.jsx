import { Menu } from "lucide-preact";
import { openDrawer } from "../../data/drawer.js";

// PlaceMenu — the ☰ at the left of a place's head on the phone. A place (For
// you, Events, Tasks, Settings) is somewhere you went to from the drawer, so
// its head leads back to the drawer; ‹ is reserved for a page inside a place.
export function PlaceMenu() {
  return (
    <button type="button" class="zi-back zi-menu" onClick={() => openDrawer("list")} aria-label="Open the sidebar">
      <Menu size={20} aria-hidden="true" />
    </button>
  );
}

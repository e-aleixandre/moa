import { useEffect } from "preact/hooks";
import { ConversationScreen, MobileConversationScreen, DesktopShell } from "../layout/index.js";
import { ArtifactsDrawer } from "../components/Artifacts/ArtifactsDrawer.jsx";
import { store } from "../data/store.js";
import { openDrawer } from "../data/drawer.js";
import { openArtifactsList, openArtifactFromList } from "../data/artifacts.js";

/* SurfacesActual — ?view=surfaces-actual. The REAL product screen, bare, so
   the surfaces-polish lab can embed it (iframe) as the "Actual" column instead
   of a hand-drawn copy. Lab only: nothing here ships.
     &device=mobile|desktop  &surface=drawer|artifacts|reader  &af=empty|error */
export function SurfacesActual() {
  const q = new URLSearchParams(location.search);
  const device = q.get("device") === "desktop" ? "desktop" : "mobile";
  const surface = q.get("surface") || "";
  useEffect(() => {
    const t = setTimeout(() => {
      const sid = store.get().activeSession;
      if (surface === "drawer") openDrawer("list");
      if (surface === "artifacts" || surface === "reader") openArtifactsList(sid);
      if (surface === "reader") setTimeout(() => openArtifactFromList("f1"), 500);
    }, 400);
    return () => clearTimeout(t);
  }, []);
  return (
    <>
      {device === "mobile"
        ? <MobileConversationScreen forceMobile />
        : <DesktopShell><ConversationScreen /></DesktopShell>}
      <ArtifactsDrawer />
    </>
  );
}

import { useStore } from '../../hooks/useStore.js';
import { updateSession } from '../../data/store.js';
import { artifactsSlice, closeArtifacts } from '../../data/artifacts.js';
import { artifactsViewIsOpen } from '../../data/artifacts-model.js';
import './Artifacts.css';

// SurfaceTabs — on the desktop the artifacts drawer and the live preview are
// both right-hand surfaces of the same conversation. When both are open they
// used to sit one over the other with no way to tell which was in front. They
// now read as one panel with two tabs: the strip only exists while both are
// open, and choosing a tab closes the other, so the state always collapses to
// one surface. Nothing is shown on a phone, where each is a full-screen page.
export function surfaceTabsVisible({ isMobile, previewOpen, artifactsOpen }) {
  return !isMobile && !!previewOpen && !!artifactsOpen;
}

export function SurfaceTabs({ current, sessionId }) {
  const isMobile = useStore((s) => s.isMobile);
  const previewOpen = useStore((s) => !!s.sessions[sessionId]?.previewOpen);
  const slice = useStore(artifactsSlice);
  const artifactsOpen = artifactsViewIsOpen(slice.view) && slice.ownerSessionId === sessionId;
  if (!surfaceTabsVisible({ isMobile, previewOpen, artifactsOpen })) return null;
  const pick = (key) => {
    if (key === current) return;
    if (key === 'preview') closeArtifacts();
    else updateSession(sessionId, { previewOpen: false });
  };
  return (
    <div class="af-surface-tabs" role="tablist" aria-label="Right panel">
      {[['artifacts', 'Artifacts'], ['preview', 'Live preview']].map(([key, label]) => (
        <button type="button" role="tab" key={key} aria-selected={key === current} class={key === current ? 'is-on' : ''} onClick={() => pick(key)}>
          {label}
        </button>
      ))}
    </div>
  );
}

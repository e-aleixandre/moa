import { useEffect } from 'preact/hooks';
import { useStore } from '../../hooks/useStore.js';
import { setState } from '../../data/store.js';
import { artifactsSlice } from '../../data/artifacts.js';
import { artifactsViewIsOpen } from '../../data/artifacts-model.js';
import './Artifacts.css';

// SurfaceTabs — on the desktop the artifacts drawer and the live preview are
// both right-hand surfaces of the same conversation. When both are open they
// read as one panel with two tabs. Switching is only a change of which one is
// SHOWN: both stay mounted, so the preview keeps its proxy, its Inspect mode
// and its page, and the reader keeps its place. Each surface's own × closes
// that surface (and the other then stands alone, with no tab strip).
export function surfaceTabsVisible({ isMobile, previewOpen, artifactsOpen }) {
  return !isMobile && !!previewOpen && !!artifactsOpen;
}

// Which tab is in front. Pure so the rule is testable: an explicit choice
// wins; with none, the preview (the one opened second, from the head) is shown.
export function activeSurface(choice, visible) {
  if (!visible) return null;
  return choice === 'artifacts' || choice === 'preview' ? choice : 'preview';
}

// The drawer is modal on a phone or expanded, unless another tab is in front.
export const drawerIsModal = ({ isMobile, expanded, surfaceHidden }) => !surfaceHidden && !!(isMobile || expanded);

const setRightSurface = (rightSurface) => setState({ rightSurface });

function useBothOpen(sessionId) {
  const isMobile = useStore((s) => s.isMobile);
  const previewOpen = useStore((s) => !!s.sessions[sessionId]?.previewOpen);
  const slice = useStore(artifactsSlice);
  const artifactsOpen = artifactsViewIsOpen(slice.view) && slice.ownerSessionId === sessionId;
  return { visible: surfaceTabsVisible({ isMobile, previewOpen, artifactsOpen }), previewOpen, artifactsOpen };
}

// useSurfaceHidden — true when `me` is open but the other tab is in front.
// Opening a surface also brings it to the front: asking for it means looking
// at it.
export function useSurfaceHidden(me, sessionId, open) {
  const { visible } = useBothOpen(sessionId);
  const choice = useStore((s) => s.rightSurface);
  useEffect(() => { if (open) setRightSurface(me); }, [open]);
  return visible && activeSurface(choice, visible) !== me;
}

export function SurfaceTabs({ current, sessionId }) {
  const { visible } = useBothOpen(sessionId);
  const choice = useStore((s) => s.rightSurface);
  if (!visible) return null;
  const front = activeSurface(choice, visible);
  return (
    <div class="af-surface-tabs" role="tablist" aria-label="Right panel">
      {[['artifacts', 'Artifacts'], ['preview', 'Live preview']].map(([key, label]) => (
        <button type="button" role="tab" key={key} aria-selected={key === front} class={key === front ? 'is-on' : ''} onClick={() => setRightSurface(key)}>
          {label}
        </button>
      ))}
    </div>
  );
}

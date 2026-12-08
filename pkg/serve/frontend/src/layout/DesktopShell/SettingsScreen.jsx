import { useEffect, useRef } from "preact/hooks";
import { GlobalSettings } from "../../components/GlobalSettings/GlobalSettings.jsx";
import { useStore } from "../../hooks/useStore.js";
import { openSession } from "../../data/tile-actions.js";
import { closeSettingsView } from "../../data/settings-view.js";

// SettingsScreen — the desktop's Settings place: the main area, like For you
// and Tasks (it was a centred modal). Esc steps back a page and then leaves.
export function SettingsScreen({ version, soundEnabled }) {
  const focus = useStore((s) => s.settingsFocus);
  // Leaving by Esc leaves focus on nothing: hand it back to the gear that
  // opened this place (unless a click already put it somewhere real).
  // The cleanup runs while focus can still be inside Settings (the unmounting
  // subtree has not lost it yet), so "inside this main" counts as "nowhere".
  const mainRef = useRef(null);
  useEffect(() => () => {
    const active = document.activeElement;
    if (!active || active === document.body || mainRef.current?.contains(active)) document.querySelector(".zl-gear")?.focus?.();
  }, []);
  return (
    <main class="conversation-main set-main" ref={mainRef} aria-label="Settings">
      <GlobalSettings
        onClose={closeSettingsView}
        initialPage={focus ? "providers-models" : "root"}
        providerFocus={focus}
        onReturnToSession={(id) => openSession(id)}
        soundEnabled={soundEnabled}
        version={version}
      />
    </main>
  );
}

import { useEffect } from "preact/hooks";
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
  useEffect(() => () => {
    const active = document.activeElement;
    if (!active || active === document.body) document.querySelector(".zl-gear")?.focus?.();
  }, []);
  return (
    <main class="conversation-main set-main" aria-label="Settings">
      <GlobalSettings
        onClose={closeSettingsView}
        initialPage={focus ? "providers" : "root"}
        providerFocus={focus}
        onReturnToSession={(id) => openSession(id)}
        soundEnabled={soundEnabled}
        version={version}
      />
    </main>
  );
}

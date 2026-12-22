import { waitsForYou } from "../../data/util/format.js";
import { useStore } from "../../hooks/useStore.js";
import { ownerAvatar } from "./avatar-identity.js";
import { OwnerFace } from "./OwnerFace.jsx";

export * from "./avatar-identity.js";

export function OwnerAvatar({
  shape = "circle",
  color = "peach",
  tone,
  state = "idle",
  size = 32,
  seedKey,
  follow,
  title,
}) {
  return (
    <OwnerFace
      shape={shape}
      color={color}
      tone={tone}
      seedKey={seedKey}
      state={state}
      size={size}
      follow={follow}
      title={title}
    />
  );
}

// OwnerAvatarFor is the one-argument form every surface actually calls. The
// owner's codebase_key seeds its rhythm, so it blinks the same way everywhere.
export function OwnerAvatarFor({ owner, state, size = 32, title }) {
  // Only split the row's shared urgency. Explicit poses such as listening
  // on a call still win, regardless of the underlying conversation.
  const { shape, color, tone } = ownerAvatar(owner);
  const pose = state ?? owner?.session_state;
  // Tasks, For you and settings can pass the raw roster, not ownerRows.
  // A blocking prompt may exist only on the loaded conversation.
  const failed = pose === "error" || (pose === "asks" && owner?.session_state === "error");
  const pending = useStore((s) => failed && waitsForYou(s.sessions?.[owner?.session_id]));
  const waiting = pending || owner?.open_question_ids?.length > 0;
  const expression = failed ? (waiting ? "asks" : "error") : pose;
  return (
    <OwnerAvatar
      shape={shape}
      color={color}
      tone={tone}
      seedKey={owner?.codebase_key || owner?.name}
      state={expression}
      size={size}
      title={title}
    />
  );
}

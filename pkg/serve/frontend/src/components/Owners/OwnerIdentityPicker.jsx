import { useState } from "preact/hooks";
import { AVATAR_COLORS, AVATAR_SHAPES, AVATAR_TONES, OwnerAvatar } from "./OwnerAvatar.jsx";
import { OwnerFace, faceBodyColor } from "./OwnerFace.jsx";

const SHAPE_LABEL = { blob: "speech bubble", bean: "heart", bell: "cat" };

/* OwnerIdentityPicker — the three rows that choose a face, in their own file.

   It lives apart from Owners.jsx because BOTH the New owner form and the Edit
   owner sheet draw it, and the edit sheet is imported by Owners.jsx: leaving
   the picker there made the two files import each other, and a cycle in a
   module graph is not a style question — under the test runner Owners.jsx was
   evaluated half-initialised and three unrelated palette tests failed. One
   definition, one direction. */
/* ── The identity picker ──────────────────────────────────────────────────
   The one new thing in the form: the face, above the rows that change it.
   Preview first and large, because what you are choosing is what you will see
   in the list for months; the rows under it are swatches at the touch floor
   (44px), not a dropdown — eight shapes and eight colours are fewer decisions
   than a menu costs to open. The shapes after the first six are only ever
   chosen, never a default; they sit at the end of the grid without a badge,
   because to the person choosing they are just more shapes. Fourteen shapes
   are a 7 × 2 grid. The tone row shows the chosen colour at its three
   lightnesses, and the colour dots follow the chosen tone.

   The preview is the live face, idle, seeded like the owner it will be (so
   it blinks here the way it will in the list) and watching the pointer. The
   swatches hold still: six faces blinking at once would be the picker
   performing instead of offering. Unchosen shapes are grey so the one in
   colour IS the choice, and the colour dots are the body colour the face
   actually wears, not the palette token behind it. */
export function OwnerIdentityPicker({
  name, shape, color, tone = "deep", seedKey, onShape, onColor, onTone, tabbed = false,
}) {
  const [tab, setTab] = useState("shape");

  if (tabbed) {
    return (
      <div class="ow-card ow-idp-card">
        <div class="ow-card-head">
          <span class="ow-label">Appearance</span>
          <div class="ow-tabs-sm" role="tablist" aria-label="Appearance attribute">
            <button
              type="button"
              role="tab"
              aria-selected={tab === "shape"}
              class={`ow-tab-sm${tab === "shape" ? " is-on" : ""}`}
              onClick={() => setTab("shape")}
            >
              Shape
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={tab === "color"}
              class={`ow-tab-sm${tab === "color" ? " is-on" : ""}`}
              onClick={() => setTab("color")}
            >
              Colour &amp; tone
            </button>
          </div>
        </div>
        {tab === "shape" ? (
          <div class="ow-idp-row is-shapes" role="radiogroup" aria-label="Avatar shape">
            {AVATAR_SHAPES.map((s) => (
              <button
                type="button"
                role="radio"
                aria-checked={s === shape}
                aria-label={SHAPE_LABEL[s] || s}
                class={`ow-swatch${s === shape ? " is-on" : ""}`}
                key={s}
                onClick={() => onShape(s)}
              >
                <OwnerFace
                  shape={s}
                  color={color}
                  tone={tone}
                  seedKey={seedKey}
                  muted={s !== shape}
                  gaze={[0, 0]}
                  size={28}
                />
              </button>
            ))}
          </div>
        ) : (
          <div class="ow-idp-color-stack">
            <div class="ow-idp-row is-colours" role="radiogroup" aria-label="Avatar colour">
              {AVATAR_COLORS.map((c) => (
                <button
                  type="button"
                  role="radio"
                  aria-checked={c.id === color}
                  aria-label={c.id}
                  class={`ow-swatch is-colour${c.id === color ? " is-on" : ""}`}
                  key={c.id}
                  onClick={() => onColor(c.id)}
                >
                  <span class="ow-swatch-c" style={`--ow-sw-c:${faceBodyColor(c.id, tone)}`} aria-hidden="true" />
                </button>
              ))}
            </div>
            <div class="ow-tone-row" role="radiogroup" aria-label="Avatar tone">
              {AVATAR_TONES.map((t) => (
                <button
                  type="button"
                  role="radio"
                  aria-checked={t === tone}
                  aria-label={t}
                  class={`ow-tone-btn${t === tone ? " is-on" : ""}`}
                  key={t}
                  onClick={() => onTone(t)}
                >
                  <span class="ow-swatch-c is-sm" style={`--ow-sw-c:${faceBodyColor(color, t)}`} aria-hidden="true" />
                  <span>{t}</span>
                </button>
              ))}
            </div>
          </div>
        )}
      </div>
    );
  }

  return (
    <div class="ow-idp">
      <div class="ow-idp-preview">
        <OwnerAvatar shape={shape} color={color} tone={tone} seedKey={seedKey} state="idle" size={64} follow />
        <span class="ow-idp-name">{name || "New owner"}</span>
      </div>
      <div class="ow-idp-field">
        <span class="ow-idp-label">Shape</span>
        <div class="ow-idp-row is-shapes" role="radiogroup" aria-label="Avatar shape">
          {AVATAR_SHAPES.map((s) => (
            <button
              type="button"
              role="radio"
              aria-checked={s === shape}
              aria-label={SHAPE_LABEL[s] || s}
              class={`ow-swatch${s === shape ? " is-on" : ""}`}
              key={s}
              onClick={() => onShape(s)}
            >
              <OwnerFace
                shape={s}
                color={color}
                tone={tone}
                seedKey={seedKey}
                muted={s !== shape}
                gaze={[0, 0]}
                size={32}
              />
            </button>
          ))}
        </div>
      </div>
      <div class="ow-idp-field">
        <span class="ow-idp-label">Colour</span>
        <div class="ow-idp-row is-colours" role="radiogroup" aria-label="Avatar colour">
          {AVATAR_COLORS.map((c) => (
            <button
              type="button"
              role="radio"
              aria-checked={c.id === color}
              aria-label={c.id}
              class={`ow-swatch is-colour${c.id === color ? " is-on" : ""}`}
              key={c.id}
              onClick={() => onColor(c.id)}
            >
              <span class="ow-swatch-c" style={`--ow-sw-c:${faceBodyColor(c.id, tone)}`} aria-hidden="true" />
            </button>
          ))}
        </div>
      </div>
      <div class="ow-idp-field">
        <span class="ow-idp-label">Tone</span>
        <div class="ow-idp-row is-tones" role="radiogroup" aria-label="Avatar tone">
          {AVATAR_TONES.map((t) => (
            <button
              type="button"
              role="radio"
              aria-checked={t === tone}
              aria-label={t}
              class={`ow-swatch is-colour${t === tone ? " is-on" : ""}`}
              key={t}
              onClick={() => onTone(t)}
            >
              <span class="ow-swatch-c" style={`--ow-sw-c:${faceBodyColor(color, t)}`} aria-hidden="true" />
            </button>
          ))}
        </div>
      </div>
    </div>
  );
}

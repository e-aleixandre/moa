import { useEffect, useRef, useState } from "preact/hooks";
import { X } from "lucide-preact";
import { Field } from "../../primitives/Field/Field.jsx";

// AttachChip — one attachment in the composer's strip. Images show their
// thumbnail. A file shows its name, which is a button: a tap renames it before
// it is sent (Enter/blur saves, Esc cancels). A pasted document also carries
// "Paste as text", the one-tap way back to inline text.
export function AttachChip({ a, disabled, onRemove, onRename, onPasteAsText }) {
  const [draft, setDraft] = useState(null);
  const cancelled = useRef(false);
  const inputRef = useRef(null);
  const editing = draft !== null;
  useEffect(() => {
    if (!editing) return;
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [editing]);

  const commit = () => {
    if (cancelled.current) { cancelled.current = false; return; }
    if (draft !== null) onRename(draft);
    setDraft(null);
  };
  const onKeyDown = (e) => {
    if (e.key === "Enter") { e.preventDefault(); e.currentTarget.blur(); }
    else if (e.key === "Escape") { e.preventDefault(); cancelled.current = true; setDraft(null); }
  };

  return (
    <div class="attach-chip">
      {a.isImage ? (
        <img src={`data:${a.mime};base64,${a.data}`} alt={a.name} />
      ) : draft !== null ? (
        <Field
          size="sm"
          class="attach-chip-rename"
          aria-label="File name"
          value={draft}
          spellcheck={false}
          autocapitalize="off"
          onInput={(e) => setDraft(e.currentTarget.value)}
          onKeyDown={onKeyDown}
          onBlur={commit}
          inputRef={inputRef}
        />
      ) : (
        <span class="attach-chip-name">
          <button type="button" class="attach-chip-rename-btn" title="Rename" disabled={disabled} onClick={() => setDraft(a.name)}>
            📎 {a.name}
          </button>{" "}
          <span class="attach-chip-size">({Math.max(1, Math.round(a.size / 1024))} kB)</span>
        </span>
      )}
      {a.pastedText != null && draft === null && (
        <button type="button" class="attach-chip-astext" disabled={disabled} onClick={onPasteAsText}>
          Paste as text
        </button>
      )}
      <button type="button" class="attach-chip-remove" onClick={onRemove} title="Remove" disabled={disabled}>
        <X size={12} />
      </button>
    </div>
  );
}

import { cleanSnippet, highlightParts } from "../../data/message-search.js";

// SearchSnippet — a result's excerpt with the searched words marked, matched
// the way the server matched them (case and accents ignored).
export function SearchSnippet({ text, terms }) {
  return (
    <>
      {highlightParts(cleanSnippet(text), terms).map((part, i) => (part.hit
        ? <mark class="msearch-hl" key={i}>{part.text}</mark>
        : part.text))}
    </>
  );
}

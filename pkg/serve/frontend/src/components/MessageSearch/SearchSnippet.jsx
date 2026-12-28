import { cleanSnippet, highlightParts } from "../../data/message-search.js";

// Titles and paths are literal, not markdown. A narrow palette can also cap
// the lead-in so that line clamping never hides a late hit in a long excerpt.
export function SearchSnippet({ text, terms, literal = false, lead }) {
  const value = literal ? text : cleanSnippet(text);
  if (!terms.length) return value;
  const parts = highlightParts(value, terms);
  if (lead && parts.length > 1 && !parts[0].hit && parts[0].text.length > lead) {
    const prefix = parts[0].text.slice(-lead);
    const boundary = prefix.search(/[ /]/);
    parts[0].text = "…" + (boundary < 0 ? prefix : prefix.slice(boundary));
  }
  return (
    <>
      {parts.map((part, i) => (part.hit
        ? <mark class="msearch-hl" key={i}>{part.text}</mark>
        : part.text))}
    </>
  );
}

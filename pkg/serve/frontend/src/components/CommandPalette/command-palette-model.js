// command-palette-model.js — pure helpers for the palette's create/model steps.
//
// Kept out of CommandPalette.jsx for the same reason model-selector-model.js is
// kept out of ModelSelector.jsx: the list building and the step-back rules are
// the parts worth testing, and they don't need the component's hooks.

import {
  groupByProvider,
  pinnedModelSpecs,
  specMatches,
} from "../ModelSelector/model-selector-model.js";
import { sessionDotState, waitsForYou } from "../../data/util/format.js";
import { allTileIds, findTile } from "../../data/tileTree.js";
import { containChatErrors, reportChatError } from "../../data/chat-error.js";
import { projectStream } from "../../data/stream-model.js";
import { plainMessageText } from "../../data/util/mentions.js";
import { clockHHMM } from "../../data/util/clock.js";

// defaultModelSpec — the model a create with no explicit choice uses: the
// server's default when it advertises one, else the first catalogued model so
// the row never renders empty.
export function defaultModelSpec(caps, specs) {
  return caps?.defaultModel || specs?.[0]?.id || "";
}

// modelStepItems builds the flat, palette-shaped item list of the model step:
// group headers plus { kind: "model" } rows, in the same reading order the
// ModelSelector already established (pinned first, then providers), and the
// same filter (codename / display name / alias / provider) when there's a
// query. Rows carry `spec` so activation just reads spec.id — the very string
// createSession already receives.
export function modelStepItems(specs, pinnedIDs, query) {
  const list = specs || [];
  const q = (query || "").trim().toLowerCase();
  const out = [];
  if (q) {
    const hits = list.filter((spec) => specMatches(spec, q));
    if (!hits.length) {
      out.push({ kind: "note", text: `No models match “${query.trim()}”` });
      return out;
    }
    out.push({ kind: "group", label: `Results · ${hits.length}` });
    for (const spec of hits) out.push({ kind: "model", spec });
    return out;
  }
  const pinned = pinnedModelSpecs(list, pinnedIDs);
  if (pinned.length) {
    out.push({ kind: "group", label: "Pinned" });
    for (const spec of pinned) out.push({ kind: "model", spec, pinned: true });
  }
  for (const group of groupByProvider(list)) {
    out.push({ kind: "group", label: group.provider || "models" });
    for (const spec of group.items) out.push({ kind: "model", spec });
  }
  return out;
}

// ownerPaletteFacts reads what the palette needs about an owner from its
// conversation: the roster entry (state.owners.list) carries no `updated`, so
// recency, saved-ness and attention come from the session it points at. A
// closed owner stays listed (opening it is a deliberate resume), ordered by
// when it was last used. An
// owner whose conversation is not loaded is "saved" (closed).
export function ownerPaletteFacts(own, sessions) {
  const sess = sessions?.[own?.session_id];
  return {
    updated: sess?.updated || own?.updated || 0,
    saved: sess ? sess.state === "saved" : own?.session_state === "saved",
    sess,
  };
}

// recentRank orders the empty-query list: what waits for the user first, what
// is running next, then plain recency (the caller's tie-break).
export function recentRank(sess) {
  if (!sess) return 0;
  if (waitsForYou(sess)) return 2;
  return sessionDotState(sess) === "running" ? 1 : 0;
}

// stepBack answers "where does a back gesture land from here?" for both the
// ⌫-on-empty-query and Escape keys. The model step is a sub-step of create, so
// it always steps back into it; create only returns to search when search is
// where the palette came from (opened straight into create, there's no previous
// screen to fall into).
export function stepBack(step, initialStep) {
  if (step === "model") return "create";
  if (step === "milestones" || step === "sessionModel") return "search";
  if (step === "create" && initialStep !== "create") return "search";
  return "close";
}

// activePaletteSession resolves the currently visible conversation so
// contextual verbs target what the user is actually looking at.
export function activePaletteSession(state, context = "conversation", focusedPane = null) {
  if (!state?.sessions) return null;
  if (context === "mobile" || state.isMobile) {
    return state.activeSession ? state.sessions[state.activeSession] || null : null;
  }
  if (state.tileTree) {
    const ids = allTileIds(state.tileTree);
    const tileId = (focusedPane != null && ids[focusedPane - 1]) || state.focusedTile;
    const tile = tileId != null ? findTile(state.tileTree, tileId) : null;
    if (tile?.sessionId && state.sessions[tile.sessionId]) {
      return state.sessions[tile.sessionId];
    }
  }
  return state.activeSession ? state.sessions[state.activeSession] || null : null;
}

function clipText(raw, max = 96) {
  const s = String(raw || "").replace(/\s+/g, " ").trim();
  if (!s) return "";
  return s.length > max ? `${s.slice(0, max - 1)}…` : s;
}

// extractSessionMilestones derives the real Jump-to index from the session's
// projected stream blocks (so every milestone id matches a real
// `data-stream-anchor` element in ConversationStream).
export function extractSessionMilestones(session) {
  // This index is optional. A broken transcript must not disable navigation.
  try { return milestonesOf(session); }
  catch (error) {
    if (!containChatErrors()) throw error;
    reportChatError(error, session?.id, "conversation");
    return [];
  }
}

function milestonesOf(session) {
  if (!session || !Array.isArray(session.messages) || session.messages.length === 0) return [];
  const blocks = projectStream(session);
  const out = [];
  for (const block of blocks) {
    if (!block?.id) continue;
    const when = clockHHMM(block.time ?? block.timestamp) || "";
    if (block.kind === "waypoint") {
      const text = clipText(plainMessageText(block.text) || block.text);
      if (!text) continue;
      out.push({
        id: block.id,
        kind: "user",
        label: block.fromSystem ? "System" : block.fromOwner ? block.fromOwner.name : block.fromRemoteMCP ? `Via ${block.fromRemoteMCP.name}` : "You",
        text,
        when,
      });
      continue;
    }
    if (block.kind === "compaction") {
      out.push({
        id: block.id,
        kind: "compact",
        label: "Compact",
        text: clipText(block.summary || block.label || "Context compacted"),
        when,
      });
      continue;
    }
    if (block.kind === "event") {
      const text = clipText(block.title || block.text || block.detail || "");
      const isErr = block.tone === "error" || block.level === "error" || /\b(error|failed|aborted)\b/i.test(text);
      if (isErr && text) {
        out.push({ id: block.id, kind: "error", label: "Error", text, when });
      }
      continue;
    }
    if ((block.kind === "document" || block.kind === "streaming") && Array.isArray(block.blocks)) {
      let addedVerify = false;
      let addedError = false;
      for (const child of block.blocks) {
        if (child?.type !== "ledger" || !Array.isArray(child.rows)) continue;
        for (const row of child.rows) {
          const toolName = String(row?.tool || row?.name || "").toLowerCase();
          const isErr = row?.status === "err" || row?.status === "error" || !!row?.isError;
          const argText = typeof row?.arg === "string" ? row.arg : (row?.arg?.text || "");
          const rowText = clipText(row?.echo || argText || row?.out || row?.summary || row?.detail || row?.label || "");
          if (!addedVerify && (toolName === "verify" || toolName.endsWith("_verify"))) {
            addedVerify = true;
            out.push({
              id: block.id,
              kind: isErr ? "error" : "verify",
              label: "Verify",
              text: rowText || "Verification check",
              when,
            });
          } else if (!addedError && isErr) {
            addedError = true;
            out.push({
              id: block.id,
              kind: "error",
              label: "Error",
              text: rowText || `${row?.tool || "Tool"} failed`,
              when,
            });
          }
        }
      }
    }
  }
  return out;
}

export function filterMilestones(milestones = [], query = "") {
  const q = String(query || "").trim().toLowerCase();
  if (!q) return milestones;
  return milestones.filter((m) =>
    String(m.text || "").toLowerCase().includes(q)
    || String(m.label || "").toLowerCase().includes(q)
    || String(m.kind || "").toLowerCase().includes(q),
  );
}

// scrollToMilestone scrolls the rendered ConversationStream block whose
// `data-stream-anchor` matches `anchorId` smoothly into view. Retries across
// animation frames when transitioning from another view (grid/tasks/for-you).
export function scrollToMilestone(anchorId, { attempts = 12 } = {}) {
  if (!anchorId || typeof document === "undefined" || !document.querySelectorAll) return false;
  const tryFind = () => {
    const nodes = document.querySelectorAll("[data-stream-anchor]");
    for (const node of nodes) {
      if (node?.dataset?.streamAnchor === anchorId) {
        node.scrollIntoView?.({ behavior: "smooth", block: "start" });
        node.classList?.add("zl-milestone-flash");
        setTimeout(() => node.classList?.remove("zl-milestone-flash"), 1400);
        return true;
      }
    }
    return false;
  };
  if (tryFind()) return true;
  if (attempts > 1 && typeof requestAnimationFrame === "function") {
    requestAnimationFrame(() => scrollToMilestone(anchorId, { attempts: attempts - 1 }));
  }
  return false;
}

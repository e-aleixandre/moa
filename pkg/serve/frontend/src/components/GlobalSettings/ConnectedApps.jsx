// Connected apps and Alerts to apps — the two halves of remote control, a page
// each: the apps that use moa as you, and the webhooks moa sends their alerts
// to. Both read GET /api/remote-mcp; the hook lives above them so the rows that
// open the pages say the same thing the pages do.
import { useEffect, useState } from "preact/hooks";
import { Copy, Plug, Plus, Send } from "lucide-preact";
import { api } from "../../data/api.js";
import { copyToClipboard } from "../../data/util/format.js";
import { addToast } from "../../data/notifications.js";
import { Field } from "../../primitives/Field/Field.jsx";
import { Row, Switch } from "./GlobalSettings.jsx";
import { StateDot } from "./ProvidersPage.jsx";
import {
  CONFIG_HINT, POLL_MS, activityLine, activitySummary, activityWhen, deleteWebhookPrompt, headerIncomplete, kindLabel,
  lastUsedLine, normalize, sortClients, tokenName, watchLine, watchTitle, webhookHeaders, webhookLine, withEnabled,
} from "./remote-mcp-model.js";

const report = (title) => (error) => {
  addToast({ title, detail: String(error?.message || error), type: "error" });
};

// A cut whose save failed still took effect: the server answers with what
// holds and a warning, shown as is.
const warn = (title, payload) => {
  if (payload?.warning) addToast({ title, detail: payload.warning, type: "error", sticky: true });
};

// useRemoteMcp reads when its rows or pages come on screen and then every
// POLL_MS while they stay, so what a remote app does shows up on its own.
export function useRemoteMcp(active) {
  const [state, setState] = useState(null);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState([]);

  const refetch = () => api("GET", "/api/remote-mcp", undefined, { cache: "no-store" })
    .then((payload) => { setState(normalize(payload)); setFailed(false); })
    .catch(() => setFailed(true));

  useEffect(() => {
    if (!active) return undefined;
    let live = true;
    const read = () => {
      if (typeof document !== "undefined" && document.hidden) return;
      api("GET", "/api/remote-mcp", undefined, { cache: "no-store" })
        .then((payload) => { if (live) { setState(normalize(payload)); setFailed(false); } })
        .catch(() => { if (live) setFailed(true); });
    };
    read();
    const timer = setInterval(read, POLL_MS);
    return () => { live = false; clearInterval(timer); };
  }, [active]);

  const guard = (id, run) => {
    setBusy((ids) => [...ids, id]);
    return run().finally(() => setBusy((ids) => ids.filter((x) => x !== id)));
  };
  const remove = (id, path, title) => guard(id, () => api("DELETE", path)
    .then(() => refetch())
    .catch((error) => { report(title)(error); return refetch(); }));

  return { state, setState, failed, busy, refetch, guard, remove };
}

function CopyButton({ text, label }) {
  const [done, setDone] = useState(false);
  useEffect(() => {
    if (!done) return undefined;
    const timer = setTimeout(() => setDone(false), 1500);
    return () => clearTimeout(timer);
  }, [done]);
  return (
    <button
      type="button"
      class="zl-set-dev-act"
      aria-label={label}
      onClick={() => copyToClipboard(text).then((ok) => {
        if (ok) setDone(true);
        else addToast({ title: "Could not copy", type: "error" });
      })}
    >
      <Copy size={14} strokeWidth={1.8} aria-hidden="true" />
      {done ? "Copied" : "Copy"}
    </button>
  );
}

// LabeledField — a field with its name over it and, when the name is not
// enough, one line under it that says what to write.
function LabeledField({ label, optional = false, hint, ...field }) {
  return (
    <label class="zl-set-lf">
      <span class="zl-set-lf-l">{label}{optional && <em> · optional</em>}</span>
      <Field size="lg" autoComplete="off" {...field} />
      {hint && <span class="zl-set-lf-h">{hint}</span>}
    </label>
  );
}

function ListHead({ label, action, onAction }) {
  return (
    <div class="zl-set-rm-head">
      <span class="zl-set-k">{label}</span>
      {onAction && (
        <button type="button" class="zl-set-rm-add" onClick={onAction}>
          <Plus size={14} strokeWidth={1.9} aria-hidden="true" />{action}
        </button>
      )}
    </div>
  );
}

// What both pages show when there is nothing to manage: still reading, not
// readable, or not set up on this server.
function Unready({ state, failed }) {
  if (!state && !failed) return <p class="zl-set-sum" aria-busy="true">…</p>;
  return (
    <div class="zl-set-dev-note" role="status">
      <span class="zl-set-dev-note-mark" aria-hidden="true"><Plug size={20} strokeWidth={1.6} /></span>
      <p class="zl-set-dev-note-t">{state ? "Not set up on this server" : "Could not read the connected apps"}</p>
      <p class="zl-set-dev-note-d">{state ? CONFIG_HINT : "Check the connection and try again."}</p>
    </div>
  );
}

// ConnectApp — the code an app's sign-in page shows, then who asks and where it
// returns, shown for confirmation before anything is approved.
function ConnectApp({ refetch }) {
  const [code, setCode] = useState("");
  const [approving, setApproving] = useState(false);
  const [found, setFound] = useState(null);

  const lookupCode = (event) => {
    event?.preventDefault?.();
    if (approving || !code.trim()) return;
    setApproving(true);
    api("POST", "/api/remote-mcp/authorizations/approve", { code: code.trim() })
      .then((payload) => setFound(payload))
      .catch(report("Could not find that code"))
      .finally(() => setApproving(false));
  };
  const cancelFound = () => { setFound(null); setCode(""); };
  const confirmFound = () => {
    if (approving) return;
    setApproving(true);
    api("POST", "/api/remote-mcp/authorizations/approve", { code: code.trim(), confirm: true })
      .then((payload) => {
        setFound(null);
        setCode("");
        addToast({ title: `${payload?.client_name || "The app"} can connect now`, detail: "Finish in the app's window." });
        return refetch();
      })
      .catch(report("Could not approve"))
      .finally(() => setApproving(false));
  };

  if (found) {
    return (
      <div class="zl-set-rm-ask" role="group" aria-label="Confirm the connection">
        <p class="zl-set-rm-ask-t">Connect {found.client_name}?</p>
        <p class="zl-set-rm-ask-d">It will act as you. It returns to <strong>{found.redirect_host || "an unknown site"}</strong>: continue only if you started this there.</p>
        <span class="zl-set-dev-ask is-block">
          <button type="button" class="zl-set-dev-cancel" onClick={cancelFound}>Cancel</button>
          <button type="button" class="zl-set-rm-approve is-primary" disabled={approving} onClick={confirmFound}>Connect</button>
        </span>
      </div>
    );
  }
  return (
    <form class="zl-set-rm-ask is-code" onSubmit={lookupCode} aria-label="Approve a connection">
      <LabeledField
        label="Connection code"
        class="zl-set-rm-codein"
        value={code}
        placeholder="ABCD-1234"
        hint="Add the address above in the app. Its sign-in page shows the code."
        maxLength={20}
        autoCapitalize="characters"
        spellcheck={false}
        onInput={(event) => setCode(event.currentTarget.value)}
      />
      <button type="submit" class="zl-set-rm-approve is-primary" disabled={approving || !code.trim()}>Continue</button>
    </form>
  );
}

export function ConnectedAppsPage({ remote }) {
  const { state, setState, failed, busy, refetch, guard } = remote;
  const [naming, setNaming] = useState(false);
  const [name, setName] = useState("");
  const [creating, setCreating] = useState(false);
  const [issued, setIssued] = useState(null);

  if (!state?.configured) return <Unready state={state} failed={failed} />;

  const setEnabled = (enabled) => {
    setState((s) => withEnabled(s, enabled));
    return api("PATCH", "/api/remote-mcp", { enabled })
      .then((payload) => {
        setState(normalize(payload));
        warn("Remote control is off, but not saved as asked", payload);
      })
      .catch((error) => {
        // Show what the server holds, never the state from before the tap.
        report("Could not change Remote control")(error);
        return refetch();
      });
  };
  const revoke = (client) => guard(client.id, () => api("POST", `/api/remote-mcp/clients/${encodeURIComponent(client.id)}/revoke`, {})
    .then((payload) => { warn(`${client.name} is revoked, but not saved as asked`, payload); return refetch(); })
    .catch((error) => { report(`Could not revoke ${client.name}`)(error); return refetch(); }));
  const createToken = (event) => {
    event?.preventDefault?.();
    if (creating) return;
    setCreating(true);
    api("POST", "/api/remote-mcp/tokens", { name: tokenName(name) })
      .then((payload) => {
        setIssued({ name: payload?.client?.name || tokenName(name), token: payload?.token || "" });
        setNaming(false);
        setName("");
        return refetch();
      })
      .catch(report("Could not create the token"))
      .finally(() => setCreating(false));
  };

  const clients = sortClients(state.clients);
  return (
    <>
      <div class="zl-set-card is-page">
        <Row label="Remote control" hint="Connected apps act as you. Off cuts them all at once.">
          <Switch on={state.enabled} onChange={setEnabled} label="Remote control" />
        </Row>
        {state.url && (
          <Row label="Address for the app" hint={<span class="zl-set-rm-url zl-data" title={state.url}>{state.url}</span>}>
            <CopyButton text={state.url} label="Copy the address for the app" />
          </Row>
        )}
      </div>

      <ListHead label="Connect an app" />
      <ConnectApp refetch={refetch} />

      <ListHead label="Apps" action="New token" onAction={naming || issued ? undefined : () => setNaming(true)} />
      {naming && (
        <form class="zl-set-rm-ask" onSubmit={createToken} aria-label="New token">
          <LabeledField
            label="Name"
            value={name}
            placeholder="Script"
            hint="For an app that asks for a token instead of a code. Name it so you know which one it is."
            maxLength={60}
            autoFocus
            onInput={(event) => setName(event.currentTarget.value)}
          />
          <span class="zl-set-dev-ask is-block">
            <button type="button" class="zl-set-dev-cancel" onClick={() => { setNaming(false); setName(""); }}>Cancel</button>
            <button type="submit" class="zl-set-rm-approve is-primary" disabled={creating}>Create token</button>
          </span>
        </form>
      )}
      {issued && (
        <div class="zl-set-rm-issued" role="status">
          <p class="zl-set-rm-ask-t">Token for {issued.name}</p>
          <p class="zl-set-rm-token zl-data">{issued.token}</p>
          <p class="zl-set-rm-ask-d">Copy it now: you won't see it again.</p>
          <span class="zl-set-dev-ask is-block">
            <CopyButton text={issued.token} label="Copy token" />
            <button type="button" class="zl-set-dev-cancel" onClick={() => setIssued(null)}>Done</button>
          </span>
        </div>
      )}
      {clients.length === 0 ? (
        <p class="zl-set-sum">No app is connected.</p>
      ) : (
        <div role="group" aria-label="Connected apps" class="zl-set-card is-list">
          {clients.map((client) => (
            <div class="zl-set-dev" key={client.id}>
              <span class="zl-set-dev-txt">
                <span class="zl-set-dev-n">
                  {client.name} <span class="zl-set-rm-kind">{kindLabel(client.kind)}</span>
                </span>
                <span class="zl-set-dev-d">
                  {lastUsedLine(client)}{client.last_action ? ` · ${client.last_action}` : ""}
                </span>
              </span>
              <button
                type="button"
                class="zl-set-dev-act is-danger"
                disabled={busy.includes(client.id)}
                aria-label={`Revoke ${client.name}`}
                onClick={() => revoke(client)}
              >
                Revoke
              </button>
            </div>
          ))}
        </div>
      )}

      {state.activity.length > 0 && (
        <details class="zl-set-rm-log zl-set-card">
          <summary>{activitySummary(state.activity)}</summary>
          <ul>
            {state.activity.map((entry, index) => (
              <li key={`${entry.at}-${index}`} class={entry.ok ? "" : "is-failed"}>
                <span class="zl-set-rm-when">{activityWhen(entry)}</span>
                <span class="zl-set-rm-what">{activityLine(entry)}{entry.ok ? "" : " · failed"}</span>
              </li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

// ── Alerts to apps ─────────────────────────────────────────────────────────

const EMPTY_HOOK = { name: "", url: "", secret: "", headerName: "", headerValue: "" };

function WebhookForm({ onClose, refetch }) {
  const [form, setForm] = useState(EMPTY_HOOK);
  const [saving, setSaving] = useState(false);
  const set = (key) => (event) => {
    const value = event.currentTarget.value;
    setForm((f) => ({ ...f, [key]: value }));
  };
  const half = headerIncomplete(form.headerName, form.headerValue);
  const ready = form.name.trim() && form.url.trim() && !half;
  const submit = (event) => {
    event?.preventDefault?.();
    if (saving || !ready) return;
    setSaving(true);
    api("POST", "/api/remote-mcp/webhooks", {
      name: form.name.trim(),
      url: form.url.trim(),
      secret: form.secret,
      headers: webhookHeaders(form.headerName, form.headerValue) || {},
      default: false,
    })
      .then(() => { onClose(); return refetch(); })
      .catch(report("Could not add the webhook"))
      .finally(() => setSaving(false));
  };
  return (
    <form class="zl-set-rm-ask zl-set-rm-form" onSubmit={submit} aria-label="Add a webhook">
      <LabeledField label="Name" value={form.name} placeholder="Grok routine" maxLength={60} autoFocus onInput={set("name")} />
      <LabeledField label="Webhook URL" value={form.url} placeholder="https://…" hint="The app gives you this address." inputMode="url" autoCapitalize="none" spellcheck={false} onInput={set("url")} />
      <LabeledField label="Secret" optional type="password" value={form.secret} hint="Only if the app checks signatures: moa signs each alert with it." autoComplete="new-password" onInput={set("secret")} />
      <div class="zl-set-rm-pair">
        <LabeledField label="Header name" optional value={form.headerName} placeholder="Authorization" autoCapitalize="none" spellcheck={false} onInput={set("headerName")} />
        <LabeledField label="Header value" optional type="password" value={form.headerValue} placeholder="Bearer …" autoComplete="new-password" onInput={set("headerValue")} />
        <span class={`zl-set-lf-h${half ? " is-warn" : ""}`}>{half ? "Fill in both, or leave both empty." : "Only if the app asks for a header."}</span>
      </div>
      <span class="zl-set-dev-ask is-block">
        <button type="button" class="zl-set-dev-cancel" onClick={onClose}>Cancel</button>
        <button type="submit" class="zl-set-rm-approve is-primary" disabled={saving || !ready}>Add webhook</button>
      </span>
    </form>
  );
}

// The dot beside a watch's last delivery: sent is fine, a failure is red, a
// pause waits on the owner; anything else (waiting, expired) is quiet.
function watchTone(watch, line) {
  if (line.failed) return "bad";
  if (watch?.state === "paused") return "warn";
  if (watch?.last_status === "delivered" || watch?.state === "fired") return "ok";
  return "muted";
}

export function AlertsPage({ remote }) {
  const { state, failed, busy, refetch, guard, remove } = remote;
  const [adding, setAdding] = useState(false);
  const [deletingHook, setDeletingHook] = useState(null);

  if (!state?.configured) return <Unready state={state} failed={failed} />;

  const testWebhook = (hook) => guard(hook.id, () => api("POST", `/api/remote-mcp/webhooks/${encodeURIComponent(hook.id)}/test`, {})
    .then((result) => {
      if (result?.ok) addToast({ title: `Test sent${result.status ? ` · ${result.status}` : ""}` });
      else addToast({ title: `Test to ${hook.name} failed`, detail: result?.error || "No answer", type: "error" });
      return refetch();
    })
    .catch((error) => { report(`Could not test ${hook.name}`)(error); return refetch(); }));
  const deleteWebhook = (hook) => {
    setDeletingHook(null);
    return remove(hook.id, `/api/remote-mcp/webhooks/${encodeURIComponent(hook.id)}`, `Could not delete ${hook.name}`);
  };
  const deleteWatch = (watch) => remove(watch.id, `/api/remote-mcp/watches/${encodeURIComponent(watch.id)}`, "Could not delete the watch");

  return (
    <>
      <ListHead label="Where they go" action="Add webhook" onAction={adding ? undefined : () => setAdding(true)} />
      {adding && <WebhookForm onClose={() => setAdding(false)} refetch={refetch} />}
      {state.webhooks.length === 0 ? (
        !adding && <p class="zl-set-sum">No webhooks yet. Add one so connected apps can alert you.</p>
      ) : (
        <div role="group" aria-label="Webhooks" class="zl-set-card is-list">
          {state.webhooks.map((hook) => {
            const line = webhookLine(hook);
            return (
              <div class="zl-set-dev is-stacked" key={hook.id}>
                <span class="zl-set-dev-txt">
                  <span class="zl-set-dev-n">
                    {hook.name}{hook.default && <span class="zl-set-rm-kind">Default</span>}
                  </span>
                  {line.meta && <span class="zl-set-dev-d zl-set-rm-wrap">{line.meta}</span>}
                  {line.status && (
                    <span class="zl-set-dev-d zl-set-rm-wrap">
                      <StateDot tone={line.failed ? "bad" : hook.last_at ? "ok" : "muted"}>{line.status}</StateDot>
                    </span>
                  )}
                  {deletingHook === hook.id && (
                    <span class="zl-set-rm-ask-d">{deleteWebhookPrompt(hook)}</span>
                  )}
                </span>
                {deletingHook === hook.id ? (
                  <span class="zl-set-dev-ask">
                    <button type="button" class="zl-set-dev-cancel" onClick={() => setDeletingHook(null)}>Cancel</button>
                    <button type="button" class="zl-set-dev-go" disabled={busy.includes(hook.id)} onClick={() => deleteWebhook(hook)}>Delete</button>
                  </span>
                ) : (
                  <span class="zl-set-dev-acts">
                    <button type="button" class="zl-set-dev-act" disabled={busy.includes(hook.id)} aria-label={`Test ${hook.name}`} onClick={() => testWebhook(hook)}>
                      <Send size={13} strokeWidth={1.8} aria-hidden="true" />Test
                    </button>
                    <button
                      type="button"
                      class="zl-set-dev-act is-danger"
                      disabled={busy.includes(hook.id)}
                      aria-label={`Delete ${hook.name}`}
                      onClick={() => (hook.watches > 0 ? setDeletingHook(hook.id) : deleteWebhook(hook))}
                    >
                      Delete
                    </button>
                  </span>
                )}
              </div>
            );
          })}
        </div>
      )}

      <ListHead label="What they ask to know" />
      {state.watches.length === 0 ? (
        <p class="zl-set-sum">Nothing yet. A connected app adds one when you ask it to tell you about something.</p>
      ) : (
        <div role="group" aria-label="Watches" class="zl-set-card is-list">
          {state.watches.map((watch) => {
            const line = watchLine(watch);
            return (
              <div class="zl-set-dev" key={watch.id}>
                <span class="zl-set-dev-txt">
                  <span class="zl-set-dev-n">{watchTitle(watch)}</span>
                  {line.meta && <span class="zl-set-dev-d zl-set-rm-wrap">{line.meta}</span>}
                  {line.status && (
                    <span class="zl-set-dev-d zl-set-rm-wrap">
                      <StateDot tone={watchTone(watch, line)}>{line.status}</StateDot>
                    </span>
                  )}
                </span>
                <button type="button" class="zl-set-dev-act is-danger" disabled={busy.includes(watch.id)} aria-label={`Delete watch ${watchTitle(watch)}`} onClick={() => deleteWatch(watch)}>Delete</button>
              </div>
            );
          })}
        </div>
      )}
    </>
  );
}

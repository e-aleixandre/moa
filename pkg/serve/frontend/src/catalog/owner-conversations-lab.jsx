import { useEffect, useState } from "preact/hooks";
import { ChevronLeft, ChevronRight, Lock, Square, Play } from "lucide-preact";
import { OwnerFace } from "../components/Owners/OwnerFace.jsx";
import "./owner-conversations-lab.css";

/* OwnerConversationsLab — ?view=owner-conversations. LAB ONLY: nothing here
   ships and no production component is touched.

   Proposal for direct owner ↔ owner conversations, read by the user (Grokbot
   references 01/02). Three screens, one prototype:
     screen=chat  the owner's chat, with micro-events that open the thread
     screen=thread  the read-only thread between two owners
     screen=list  the owner's Overview, with "Talking with other owners"
   &device is not needed: the layout answers to the window (<=768px = phone).
   Hand-drawn fixtures; the shapes are the proposal, not the API. */

const OWNERS = {
  winerim: { id: "winerim", name: "Winerim", codebase_key: "winerim-backend", avatar: { shape: "drop", color: "mint" } },
  posrim: { id: "posrim", name: "PosRIM", codebase_key: "posrim", avatar: { shape: "blob", color: "peach" } },
  infra: { id: "infra", name: "Infra", codebase_key: "infra", avatar: { shape: "hexagon", color: "azure" } },
  moa: { id: "moa", name: "moa", codebase_key: "moa", avatar: { shape: "squircle", color: "mauve" } },
};
const Face = ({ id, size = 18, state }) => <OwnerFace owner={OWNERS[id]} size={size} state={state} />;
const nm = (id) => OWNERS[id].name;

// Turn limit is the proposal's loop guard (DISENO.md): 12 turns per burst.
const LIMIT = 12;

const THREADS = {
  "winerim-posrim": {
    pair: ["winerim", "posrim"],
    live: true,
    turns: 7,
    messages: [
      { who: "posrim", at: "13:57", text: "Winerim, necesito un cambio de datos en producción: reenlazar un vino de carta a otro maestro. Carta 310, vino 61957 «Delamotte Brut Blanc de Blancs 2018» → maestro 187291 (la cuvée de añada). El panel no deja cambiarlo." },
      { who: "posrim", at: "13:57", text: "Que no cambie nada más: stock, ventas, precio ni añada. ¿Lo puedes hacer tú y decirme el valor de antes y el de después?" },
      { who: "winerim", at: "14:02", text: "Sí, por BD. Antes: maestro 39137. Lo hago en una transacción y te paso el resultado." },
      { task: { title: "Reenlazar vino de carta 61957 al maestro 187291", status: "Done", at: "14:09" } },
      { who: "winerim", at: "14:09", text: "Hecho. Después: maestro 187291; stock 3, precio 130 € y añada 2018 sin cambios. El 61958 sigue en el 39137." },
      { who: "posrim", at: "14:11", text: "Perfecto, lo veo bien en la carta. ¿Puedes avisarme si el reenlace afecta a la sincronización con el TPV de esta noche?" },
      { who: "winerim", at: "14:12", text: "La sincronización lee el maestro por id, así que recoge el cambio sin tocar nada. Te confirmo tras la ejecución de las 23:00." },
    ],
  },
  "winerim-infra": {
    pair: ["winerim", "infra"],
    turns: 4,
    ended: "Ended 13:41",
    messages: [
      { who: "winerim", at: "13:37", text: "Infra, ¿cuánta memoria tiene el contenedor de la API de Winerim? Las exportaciones grandes de albaranes se quedan sin heap." },
      { who: "infra", at: "13:39", text: "2 GB con límite duro. Puedo subirlo a 4 GB sin reiniciar el resto de servicios." },
      { who: "winerim", at: "13:40", text: "Hazlo, por favor. Ventana de baja carga si puede ser." },
      { who: "infra", at: "13:41", text: "Hecho a las 13:41: 4 GB. Sin reinicios del resto." },
    ],
  },
  "winerim-moa": {
    pair: ["winerim", "moa"],
    turns: 3,
    ended: "Ended 14:25",
    messages: [
      { who: "winerim", at: "14:25", text: "moa, ¿el catálogo de modelos ya expone el límite de contexto por modelo? Lo necesito para dimensionar los resúmenes." },
      { who: "moa", at: "14:26", text: "Sí: `context_window` en `/api/models`. Opus: 1M; Sonnet: 200K." },
      { who: "winerim", at: "14:26", text: "Gracias, con eso me basta." },
    ],
  },
};

// The viewing owner's chat. `ev` rows are micro-events; `to`/`from` hold owner
// ids; a group event carries two threads and opens a chooser.
const CHATS = {
  winerim: [
    { me: false, text: "Ojo: hay 99 productos de la carta sin enlazar al maestro. Los ventas pendientes podrían descartarse al sincronizar. ¿Quieres que lo mire con Infra antes?" },
    { at: "13:37", ev: "to", ids: ["infra"], thread: "winerim-infra" },
    { at: "13:57", ev: "from", ids: ["posrim"], thread: "winerim-posrim" },
    { at: "14:25", ev: "to", ids: ["infra", "moa"], thread: ["winerim-infra", "winerim-moa"] },
    { at: "14:31", me: true, text: "¿tienes acceso a la BD del ERP y al hub?" },
    { me: false, text: "Sí, pero solo en lectura. Los cambios de datos en producción los hago por una transacción y tú los apruebas antes. Ahora mismo estoy cuadrando el reenlace de PosRIM." },
    { at: "14:32", ev: "live", ids: ["posrim"], thread: "winerim-posrim" },
  ],
  posrim: [
    { at: "13:50", me: true, text: "Pide a Winerim el cambio de datos de la carta 310." },
    { at: "13:57", ev: "to", ids: ["winerim"], thread: "winerim-posrim" },
    { me: false, text: "Enviado. Te aviso cuando conteste." },
  ],
  infra: [{ at: "13:39", ev: "from", ids: ["winerim"], thread: "winerim-infra" }, { me: false, text: "Memoria de Winerim subida a 4 GB." }],
  moa: [{ at: "14:26", ev: "from", ids: ["winerim"], thread: "winerim-moa" }],
};

function useIsPhone() {
  const [p, setP] = useState(() => matchMedia("(max-width: 768px)").matches);
  useEffect(() => {
    const mq = matchMedia("(max-width: 768px)");
    const h = (e) => setP(e.matches);
    mq.addEventListener("change", h);
    return () => mq.removeEventListener("change", h);
  }, []);
  return p;
}

function Faces({ ids, size = 18 }) {
  return (
    <span class="oc-faces" style={{ "--n": ids.length }}>
      {ids.map((id) => <span class="oc-faces-i" key={id}><Face id={id} size={size} /></span>)}
    </span>
  );
}

function EventRow({ e, onOpen }) {
  const many = e.ids.length > 1;
  const label = e.ev === "from" ? "Message from" : e.ev === "live" ? "Talking with" : "Wrote to";
  const who = many ? `${e.ids.length} owners` : nm(e.ids[0]);
  return (
    <div class="oc-ev-wrap">
      {e.at && <div class="oc-time">Today {e.at}</div>}
      <button type="button" class={`oc-ev${e.ev === "live" ? " is-live" : ""}`} onClick={() => onOpen(e)}>
        {e.ev === "live" && <span class="oc-dot" aria-hidden="true" />}
        <span>{label}</span>
        <Faces ids={e.ids} />
        <span class="oc-ev-who">{who}</span>
        <ChevronRight size={14} class="oc-ev-go" aria-hidden="true" />
      </button>
    </div>
  );
}

function OwnerChat({ owner, onOpen, phone }) {
  const rows = CHATS[owner] || [];
  return (
    <div class="oc-scroll">
      <div class="oc-chat">
        {rows.map((r, i) => r.ev
          ? <EventRow key={i} e={r} onOpen={onOpen} />
          : r.me
            ? <div class="oc-me" key={i}><div class="oc-me-b">{r.text}</div></div>
            : <p class="oc-ow" key={i}>{r.text}</p>)}
      </div>
    </div>
  );
}

function Composer({ owner }) {
  // A drawn composer, not an <input>: the lab shows the surface, and a raw
  // field would trip scripts/check-fields.mjs's ratchet.
  return (
    <div class="oc-composer" aria-hidden="true">
      <span class="oc-comp-plus">+</span>
      <span class="oc-comp-ph">Ask {nm(owner)}</span>
    </div>
  );
}

function ThreadView({ id, onBack, onStep, phone, stopped, setStopped, stepOpen, setStepOpen }) {
  const t = THREADS[id];
  const [a, b] = t.pair;
  const live = t.live && !stopped;
  let prev = null;
  return (
    <section class="oc-thread" aria-label={`${nm(a)} and ${nm(b)}`}>
      <header class="oc-th-head">
        <button type="button" class="oc-back" onClick={onBack} aria-label="Back">
          <ChevronLeft size={20} />
        </button>
        <div class="oc-th-pair">
          <span class="oc-pair-faces"><Face id={a} size={34} state={live ? "running" : "idle"} /><Face id={b} size={34} state={live ? "running" : "idle"} /></span>
          <span class="oc-th-names">{nm(a)} <span class="oc-th-and">&amp;</span> {nm(b)}</span>
        </div>
        <span class="oc-th-spacer" />
      </header>

      {t.live && (
        <div class={`oc-livebar${stopped ? " is-stopped" : ""}`} role="status">
          {stopped
            ? <span class="oc-lb-text">Stopped by you · 14:33</span>
            : <span class="oc-lb-text"><span class="oc-dot" aria-hidden="true" />Talking now · turn {t.turns} of {LIMIT}</span>}
          <button type="button" class="oc-lb-btn" onClick={() => setStopped(!stopped)}>
            {stopped ? <><Play size={13} />Let them continue</> : <><Square size={12} />Stop</>}
          </button>
        </div>
      )}

      <div class="oc-scroll oc-th-scroll">
        <div class="oc-th-body">
          <div class="oc-time">Today</div>
          {t.messages.map((m, i) => {
            if (m.task) {
              prev = null;
              return (
                <div class="oc-task" key={i}>
                  <span class="oc-task-k">Task</span>
                  <span class="oc-task-t">{m.task.title}</span>
                  <span class="oc-task-s">{m.task.status} · {m.task.at}</span>
                </div>
              );
            }
            const first = prev !== m.who;
            prev = m.who;
            return (
              <div class={`oc-msg${first ? " is-first" : ""}`} key={i}>
                {first && (
                  <div class="oc-msg-h">
                    <Face id={m.who} size={22} />
                    <span class="oc-msg-n">{nm(m.who)}</span>
                    <span class="oc-msg-t">{m.at}</span>
                  </div>
                )}
                <p class="oc-msg-b">{m.text}</p>
              </div>
            );
          })}
          {live && (
            <div class="oc-msg is-first oc-typing">
              <div class="oc-msg-h"><Face id="posrim" size={22} state="running" /><span class="oc-msg-n">PosRIM</span><span class="oc-msg-t">writing…</span></div>
            </div>
          )}
          {!t.live && <div class="oc-time">{t.ended}</div>}
        </div>
      </div>

      <div class="oc-th-foot">
        {stepOpen && (
          <div class="oc-step" role="menu">
            <div class="oc-step-t">Step in by writing to one of them</div>
            {[a, b].map((id) => (
              <button type="button" role="menuitem" class="oc-step-row" key={id} onClick={() => onStep(id)}>
                <Face id={id} size={26} /><span class="oc-step-lbl">Write to {nm(id)}</span><ChevronRight size={16} />
              </button>
            ))}
          </div>
        )}
        <button type="button" class="oc-pill" aria-expanded={stepOpen} onClick={() => setStepOpen(!stepOpen)}>
          <Lock size={14} /> Read only
        </button>
      </div>
    </section>
  );
}

function OverviewList({ owner, onOpen }) {
  const rows = Object.entries(THREADS).filter(([, t]) => t.pair.includes(owner));
  return (
    <div class="oc-scroll">
      <div class="oc-ov">
        <section class="oc-sec">
          <h2 class="oc-sec-h">Working now</h2>
          <div class="oc-row oc-row-quiet"><span class="oc-row-dot is-run" /><span class="oc-row-t">Migrar las tarifas de distribuidor a la tabla nueva</span><span class="oc-row-w">now</span></div>
          <div class="oc-row oc-row-quiet"><span class="oc-row-dot is-ok" /><span class="oc-row-t">Etiquetas DO Rioja en el PDF de expedición</span><span class="oc-row-w">1h</span></div>
        </section>
        <section class="oc-sec">
          <h2 class="oc-sec-h">Talking with other owners</h2>
          {rows.map(([id, t]) => {
            const other = t.pair.find((x) => x !== owner);
            const last = [...t.messages].reverse().find((m) => m.who);
            return (
              <button type="button" class="oc-row oc-row-thread" key={id} onClick={() => onOpen(id)}>
                <Face id={other} size={34} state={t.live ? "running" : "idle"} />
                <span class="oc-row-main">
                  <span class="oc-row-top">
                    <span class="oc-row-n">{nm(other)}</span>
                    <span class={`oc-row-s${t.live ? " is-live" : ""}`}>{t.live ? `Live · turn ${t.turns}/${LIMIT}` : t.ended}</span>
                  </span>
                  <span class="oc-row-snip"><b>{nm(last.who)}: </b>{last.text}</span>
                </span>
              </button>
            );
          })}
        </section>
      </div>
    </div>
  );
}

export function OwnerConversationsLab() {
  const q = new URLSearchParams(location.search);
  const screen0 = q.get("screen");
  const phone = useIsPhone();
  const [owner, setOwner] = useState("winerim");
  const [tab, setTab] = useState(screen0 === "list" ? "overview" : "chat");
  const [thread, setThread] = useState(screen0 === "thread" ? "winerim-posrim" : null);
  const [chooser, setChooser] = useState(null);
  const [stopped, setStopped] = useState(false);
  const [stepOpen, setStepOpen] = useState(false);

  const open = (e) => {
    if (Array.isArray(e.thread)) { setChooser(e); return; }
    setThread(e.thread);
  };
  const openId = (id) => { setChooser(null); setThread(id); setStepOpen(false); };
  const back = () => { setThread(null); setStepOpen(false); };
  const stepIn = (id) => { setOwner(id); setTab("chat"); back(); };

  const head = (
    <header class="oc-head">
      <button type="button" class="oc-back oc-back-quiet" aria-label="Owners"><ChevronLeft size={20} /></button>
      <div class="oc-head-id"><Face id={owner} size={34} /><span class="oc-head-n">{nm(owner)}</span></div>
      <div class="oc-tabs" role="tablist">
        {["chat", "overview"].map((k) => (
          <button type="button" role="tab" aria-selected={tab === k} class={`oc-tab${tab === k ? " is-on" : ""}`} key={k} onClick={() => setTab(k)}>
            {k === "chat" ? "Chat" : "Overview"}
          </button>
        ))}
      </div>
    </header>
  );

  const main = (
    <div class="oc-main">
      {head}
      {tab === "chat" ? <OwnerChat owner={owner} onOpen={open} phone={phone} /> : <OverviewList owner={owner} onOpen={openId} />}
      {tab === "chat" && <Composer owner={owner} />}
    </div>
  );

  const threadEl = thread && (
    <ThreadView id={thread} onBack={back} onStep={stepIn} phone={phone}
      stopped={stopped} setStopped={setStopped} stepOpen={stepOpen} setStepOpen={setStepOpen} />
  );

  return (
    <div class={`oc${phone ? " is-phone" : ""}`}>
      {!phone && (
        <nav class="oc-rail" aria-label="Owners">
          <div class="oc-rail-h">Owners</div>
          {Object.keys(OWNERS).map((id) => (
            <button type="button" class={`oc-rail-i${id === owner ? " is-on" : ""}`} key={id} onClick={() => { setOwner(id); setThread(null); }}>
              <Face id={id} size={26} /><span>{nm(id)}</span>
            </button>
          ))}
        </nav>
      )}
      {/* Phone: the thread REPLACES the chat (push, `<` returns). Desktop: it
          opens as a column beside the chat, which stays where it was. */}
      {phone ? (threadEl || main) : <>{main}{threadEl && <div class="oc-side">{threadEl}</div>}</>}

      {chooser && (
        <div class="oc-scrim" onClick={() => setChooser(null)}>
          <div class="oc-choose" role="menu" onClick={(e) => e.stopPropagation()}>
            <div class="oc-step-t">Wrote to 2 owners</div>
            {chooser.thread.map((id) => {
              const other = THREADS[id].pair.find((x) => x !== owner);
              return (
                <button type="button" role="menuitem" class="oc-step-row" key={id} onClick={() => openId(id)}>
                  <Face id={other} size={26} /><span class="oc-step-lbl">{nm(other)}</span><ChevronRight size={16} />
                </button>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}

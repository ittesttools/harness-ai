"use strict";
{
const $ = (s, r = document) => r.querySelector(s);
// Costruisce nodi senza mai interpretare HTML: tutto ciò che arriva dai motori resta testo.
const h = (tag, attrs, ...kids) => {
  const [name, ...cls] = tag.split("."), el = document.createElement(name || "div");
  if (cls.length) el.className = cls.join(" ");
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k in el && k !== "list" && k !== "form") el[k] = v;
    else if (v !== false && v != null) el.setAttribute(k, v);
  }
  el.append(...kids.flat().filter(x => x != null && x !== false).map(x => x instanceof Node ? x : String(x)));
  return el;
};
const main = $("#main"), detail = $("#detail"), dlg = $("#dlg");
const num = n => (n ?? 0).toLocaleString("it-IT");
const byte = n => n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(0)} KB` : n < 1073741824 ? `${(n / 1048576).toFixed(1)} MB` : `${(n / 1073741824).toFixed(1)} GB`;
const quando = t => t ? new Date(t).toLocaleString("it-IT", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }) : "–";
const SCOPI = { create: "Crea", edit: "Modifica", transform: "Trasforma", analyze: "Analizza", search: "Cerca", translate: "Traduci" };
const TIPI = { text: "testo", code: "codice", data: "dati strutturati", image: "un'immagine", audio: "audio", video: "video" };
const LIVELLI = { step: "Step", operation: "Operazione", project: "Progetto", longterm: "Lungo termine" };
const TIPI_REV = { commit: "Nuovi dati", restore: "Ripristino", discard: "Scarto", purge: "Eliminazione", promote: "Promozione", init: "Inizio" };
const STATI = { ok: "Riuscito", error: "Fallito", cancelled: "Annullato", queued: "In coda", running: "In corso", done: "Finito", failed: "Fallito", committed: "Confermata", rolled_back: "Annullata", open: "Aperta" };
const ORIGINI = { provider: "Torna", estimate: "Ora non comunicata, si riprova", local_limit: "Tetto impostato da te, riparte" };
const CLOUD = { allow: "Cloud consentito", ask: "Chiedi prima", deny: "Solo locale" };

let toastT;
const toast = m => { const t = $("#toast"); t.textContent = m; t.classList.add("on"); clearTimeout(toastT); toastT = setTimeout(() => t.classList.remove("on"), 5000); };
// La sessione resta in questa origine, porta compresa: un cookie arriverebbe anche ad altri servizi del Mac.
const SESSIONE = "harness_session", TITOLARE = "harness_holder";
let sessione = new AbortController(), credenziale = localStorage.getItem(SESSIONE), titolare = localStorage.getItem(TITOLARE);
// La bozza resta, non mostrata, finché non rientra qualcun altro.
function azzera(tieni) {
  sessione.abort(); sessione = new AbortController();
  removeEventListener("hashchange", naviga); clearTimeout(polling); clearTimeout(toastT);
  annullaFinestra?.(); chiudi(); detail.replaceChildren(); main.replaceChildren(); uscita.replaceChildren();
  $("#stato").textContent = $("#toast").textContent = ""; $("#toast").classList.remove("on");
  corsa = null; S = datiVuoti(); if (!tieni) bozza = nuovaBozza(); Object.assign(FF, filtriFile());
  Object.assign(F, { q: "", project: "", level: "", category: "" });
  $("#memory-map").hidden = true; $("#memory-map-body").replaceChildren(); mappa = statoMappa();
  ultimoTurno = ""; fuocoChat = false;
  credenziale = localStorage.getItem(SESSIONE); if (credenziale) titolare = localStorage.getItem(TITOLARE);
}
const stessoTitolare = () => !!titolare && titolare === localStorage.getItem(TITOLARE);
// Una scheda non deve spedire una bozza con le credenziali di un'altra.
function aggiornaSessione() {
  const nuova = localStorage.getItem(SESSIONE);
  if (credenziale === nuova) return;
  if (credenziale && nuova && stessoTitolare()) { credenziale = nuova; return; }
  azzera(!nuova || stessoTitolare()); if (credenziale) avvia(); else accesso();
}
const chiama = async (path, opt = {}) => {
  const { signal } = sessione;
  aggiornaSessione(); signal.throwIfAborted();
  const usata = credenziale, r = await fetch("/api/v1" + path, { ...opt, signal, credentials: "omit", headers: { ...opt.headers, Authorization: "Bearer " + (credenziale || "") } });
  aggiornaSessione(); signal.throwIfAborted();
  // Lo stesso titolare è rientrato da un'altra scheda: il 401 riguarda la sessione vecchia.
  if (r.status === 401 && credenziale !== usata) return chiama(path, opt);
  if (r.status === 401) { localStorage.removeItem(SESSIONE); azzera(true); accesso(); throw new Error("Accesso richiesto"); }
  return r;
};
const testo = async f => {
  const { signal } = sessione, r = await chiama(`/files/${f.file_id}/content?version=${f.version}`);
  const t = r.ok ? await r.text() : "Testo non disponibile.";
  signal.throwIfAborted(); return t;
};
const scarica = async (id, nome, versione = 0) => {
  const { signal } = sessione, r = await chiama(`/files/${id}/content` + (versione ? `?version=${versione}` : "")); if (!r.ok) throw new Error("File non disponibile");
  const blob = await r.blob(); signal.throwIfAborted();
  const u = URL.createObjectURL(blob); h("a", { href: u, download: nome }).click(); setTimeout(() => URL.revokeObjectURL(u), 60000);
};
const api = async (path, opt = {}) => {
  if (opt.json !== undefined) opt = { ...opt, method: opt.method || "POST", body: JSON.stringify(opt.json), headers: { "Content-Type": "application/json" } };
  const { signal } = sessione, r = await chiama(path, opt);
  const body = r.status === 204 ? null : await r.json().catch(() => null);
  signal.throwIfAborted();
  if (!r.ok) throw Object.assign(new Error(body?.error?.message || `Errore ${r.status}`), { stato: r.status, code: body?.error?.code, motore: body?.error?.engine });
  return body;
};
// Una risposta facoltativa può mancare, ma non sopravvivere alla sessione.
const facoltativa = async path => {
  const { signal } = sessione;
  try { return await api(path); } catch { signal.throwIfAborted(); return null; }
};
const prova = fn => async (...a) => { const { signal } = sessione; try { await fn(...a); } catch (e) { if (!signal.aborted) toast(e.message); } };
const opzioni = (map, v) => Object.entries(map).map(([k, t]) => h("option", { value: k, selected: k === v }, t));
const tag = (t, c = "") => h("span.tag" + (c && "." + c), null, t);
const stato = s => tag(STATI[s] || s, ["ok", "done", "committed"].includes(s) ? "g" : ["error", "failed"].includes(s) ? "ko" : "");
const vuoto = t => h("p.vuoto", null, t);
const tabella = (cols, rows) => h("div.wrap", null, h("table", null, h("thead", null, h("tr", null, cols.map(c => h(c[1] ? "th.n" : "th", null, c[0])))), h("tbody", null, rows)));
const testata = (t, s, ...azioni) => h("header.testa", null, h("div", null, h("h1", null, t), h("p.soft", null, s)), azioni.some(Boolean) ? h("div.barra", { style: "margin:0;flex:none" }, azioni) : null);

function chiudi() { detail.hidden = true; document.body.classList.remove("with-detail"); }
function apri(...n) { detail.replaceChildren(h("div.testa", null, h("span"), h("button", { onclick: chiudi }, "Chiudi")), ...n); detail.hidden = false; document.body.classList.add("with-detail"); }
let annullaFinestra;
function finestra(titolo, corpo, ok, fn, cls = "main") {
  return new Promise(res => {
    annullaFinestra?.();
    const attiva = () => dlg.open && dlg.firstChild === f;
    const fine = ok => {
      if (dlg.firstChild !== f) return;
      annullaFinestra = dlg.onclose = null;
      if (dlg.open) dlg.close();
      dlg.replaceChildren(); res(ok);
    };
    let invio = false;
    const f = h("form", { onsubmit: async e => {
      e.preventDefault(); if (!attiva() || invio) return;
      invio = true;
      try { await fn?.(f); if (attiva()) fine(true); }
      catch (x) { invio = false; if (attiva()) toast(x.message); }
    } },
      h("h1", { style: "font-size:20px;margin-bottom:12px" }, titolo), corpo,
      h("div.barra", null, h("div.fine", null, h("button", { type: "button", onclick: () => fine(false) }, "Annulla"), h("button." + cls, { type: "submit" }, ok))));
    dlg.replaceChildren(f); annullaFinestra = () => fine(false);
    dlg.onclose = () => { if (!dlg.open) fine(false); };
    dlg.showModal();
  });
}
function accesso() {
  main.replaceChildren(h("h1", null, "Collega il browser"), h("p", null, "Nel terminale esegui ", h("code", null, "harness open"), ". Il browser si apre già collegato."),
    h("form.barra", { onsubmit: prova(async e => { e.preventDefault(); await entra($("#tok").value.trim()); }) }, h("input", { id: "tok", type: "password", placeholder: "Oppure incolla il token", "aria-label": "Token", autocomplete: "off" }), h("button.main", null, "Collega")));
}
async function entra(token) {
  const { signal } = sessione, r = await fetch("/api/v1/session", { signal, method: "POST", credentials: "omit", headers: { Authorization: "Bearer " + token } });
  if (!r.ok) throw new Error("Token non valido");
  const { session, holder } = await r.json(); signal.throwIfAborted();
  // Prima il titolare: le altre schede reagiscono al cambio di sessione.
  localStorage.setItem(TITOLARE, holder); localStorage.setItem(SESSIONE, session); azzera(stessoTitolare()); avvia();
}

const datiVuoti = () => ({ engines: [], projects: [], skills: [], catene: [] });
let S = datiVuoti();
async function base(aggiornaMemoria = false) {
  const { signal } = sessione;
  const [st, en, pr, sk, ca] = await Promise.all([api("/status"), api("/engines"), api("/projects"), api("/skills").then(r => r.items), api("/chains").then(r => r.items)]);
  signal.throwIfAborted();
  const grafoCambiato = S.st?.revision !== st.revision || JSON.stringify(S.projects) !== JSON.stringify(pr);
  S = { st, engines: en, projects: pr, skills: sk.filter(x => !x.error), catene: ca };
  $("#stato").textContent = `Revisione ${st.revision}\n${byte(st.disk_bytes)} su disco`;
  if (grafoCambiato || aggiornaMemoria) aggiornaGrafo();
}
const nomeMotore = id => S.engines.find(e => e.id === id)?.name || id;
const progetti = () => Object.fromEntries(S.projects.filter(p => !p.archived).map(p => [p.id, p.name]));

/* ---------- Grafo delle memorie ---------- */
const statoMappa = () => ({ livello: "project", progetto: "", pagine: [0], giro: 0 });
let mappa = statoMappa();
const chiaveNodo = (id, v) => id + ":" + v;
const nomeNodo = n => n.name?.replace(/\s+/g, " ").trim() || (n.kind === "exchange" ? "Scambio" : "File");
const REL_GRAFO = { used: "usa", generated: "prodotto da", derived_from: "deriva da", observed: "osservato dopo" };

// Raggruppa le componenti connesse e allinea scambi e file in due colonne.
function disponiGrafo({ nodes, edges }) {
  const nodi = new Map(nodes.map(n => [chiaveNodo(n.id, n.version), n]));
  const vicino = new Map([...nodi.keys()].map(k => [k, []]));
  const archi = edges.map(e => ({ da: chiaveNodo(e.from, e.from_version), a: chiaveNodo(e.to, e.to_version), tipo: e.kind }))
    .filter(e => vicino.has(e.da) && vicino.has(e.a));
  for (const e of archi) {
    vicino.get(e.da).push(e.a);
    vicino.get(e.a).push(e.da);
  }
  const pos = new Map();
  let riga = 0;
  for (const chiave of nodi.keys()) {
    if (pos.has(chiave)) continue;
    const coda = [chiave], righe = [riga, riga], visti = new Set(coda);
    for (const k of coda) {
      const col = Number(nodi.get(k).kind === "file");
      pos.set(k, { x: col ? 150 : 50, y: 21 + 36 * righe[col]++, col });
      for (const adiacente of vicino.get(k)) {
        if (visti.has(adiacente)) continue;
        visti.add(adiacente); coda.push(adiacente);
      }
    }
    riga = Math.max(...righe);
  }
  return { nodi, archi, pos, altezza: riga * 36 + 6 };
}
function disegnaGrafo(dati) {
  const { nodi, archi, pos, altezza } = disponiGrafo(dati);
  const quadro = h("div.memory-map-plot");
  quadro.style.height = altezza + "px";
  const tela = h("canvas", { width: 400, height: altezza * 2, "aria-hidden": "true" });
  const penna = tela.getContext("2d");
  if (penna) {
    penna.scale(2, 2);
    penna.lineWidth = 1.15;
    penna.strokeStyle = "#8072ab";
    for (const e of archi) {
      const a = pos.get(e.da), b = pos.get(e.a), stessa = a.col === b.col;
      const direzione = stessa ? (a.col ? 1 : -1) : Math.sign(b.x - a.x);
      const x1 = a.x + direzione * 38, x2 = b.x + direzione * (stessa ? 38 : -38);
      const curva = stessa ? x1 + direzione * 10 : (x1 + x2) / 2;
      penna.setLineDash(e.tipo === "derived_from" || e.tipo === "observed" ? [3, 3] : []);
      penna.beginPath(); penna.moveTo(x1, a.y); penna.bezierCurveTo(curva, a.y, curva, b.y, x2, b.y); penna.stroke();
      const punta = stessa ? -direzione : direzione;
      penna.setLineDash([]); penna.beginPath();
      penna.moveTo(x2 - punta * 4, b.y - 3); penna.lineTo(x2, b.y); penna.lineTo(x2 - punta * 4, b.y + 3); penna.stroke();
    }
  }
  quadro.append(tela);
  for (const [k, p] of pos) {
    const n = nodi.get(k), nome = nomeNodo(n), tipo = n.kind === "exchange" ? "Memoria A" : `Archivio B, versione ${n.version}`;
    const progetto = S.projects.find(x => x.id === n.project)?.name || "";
    const legami = archi.filter(e => e.da === k || e.a === k).map(e => e.da === k
      ? `${REL_GRAFO[e.tipo] || e.tipo} ${nomeNodo(nodi.get(e.a))}`
      : `${nomeNodo(nodi.get(e.da))} ${REL_GRAFO[e.tipo] || e.tipo} questo nodo`);
    const etichetta = [nome, tipo, progetto, n.selected ? "" : "Collegamento di provenienza", ...legami.slice(0, 4)].filter(Boolean).join(" · ");
    const b = h("button.memory-map-node." + n.kind + (n.selected ? "" : ".linked"), {
      title: etichetta, "aria-label": etichetta,
      onclick: () => n.kind === "exchange" ? scambio(n.id) : fileDettaglio(n.id, n.version),
    }, nome);
    b.style.left = p.x / 2 + "%";
    b.style.top = p.y + "px";
    quadro.append(b);
  }
  return h("div.memory-map-scroll", null, quadro);
}
async function aggiornaGrafo(riparti = false, focus = "") {
  const pannello = $("#memory-map"), corpo = $("#memory-map-body"), { signal } = sessione;
  if (riparti) mappa.pagine = [0];
  if (pannello.hidden && typeof matchMedia === "function" && matchMedia("(max-width: 720px)").matches) pannello.open = false;
  pannello.hidden = false;
  const nomi = Object.fromEntries(S.projects.map(p => [p.id, p.name + (p.archived ? " (archiviato)" : "")]));
  if (!nomi[mappa.progetto]) { mappa.progetto = Object.keys(nomi)[0] || ""; mappa.pagine = [0]; }
  const cambia = k => e => { mappa[k] = e.target.value; aggiornaGrafo(true, e.target.id); };
  const livello = mappa.livello, progetto = mappa.progetto, offset = mappa.pagine.at(-1), giro = ++mappa.giro;
  const lista = h("div", { "aria-live": "polite" }, h("p.small.soft", null, "Caricamento…"));
  corpo.replaceChildren(h("div.memory-map-controls", null,
    h("label", null, "Ambito", h("select", { id: "graph-scope", onchange: cambia("livello") }, opzioni({ project: "Progetto", longterm: "Globale · lungo termine" }, livello))),
    livello === "project" && progetto ? h("label", null, "Progetto", h("select", { id: "graph-project", onchange: cambia("progetto") }, opzioni(nomi, progetto))) : null), lista);
  if (focus) document.getElementById(focus)?.focus();
  if (livello === "project" && !progetto) { lista.textContent = "Nessun progetto disponibile."; return; }
  const q = new URLSearchParams({ level: livello, offset });
  if (livello === "project") q.set("project", progetto);
  try {
    const g = await api("/memory/graph?" + q);
    if (signal.aborted || giro !== mappa.giro) return;
    const avanti = next => { mappa.pagine.push(next); aggiornaGrafo(); };
    const indietro = () => { mappa.pagine.pop(); aggiornaGrafo(); };
    lista.replaceChildren(
      ...(g.nodes.length ? [h("div.memory-map-legend", null, tag("A · Memoria", "v"), tag("B · File", "b"), g.nodes.some(n => !n.selected) ? "Bordo tratteggiato: provenienza" : null), disegnaGrafo(g)]
        : [h("p.small.soft", null, offset ? "Nessun altro elemento." : livello === "longterm" ? "Nessuna memoria o file a lungo termine." : "Nessuna memoria o file di progetto.")]),
      h("div.memory-map-pages", null,
        offset || g.next_offset ? h("button", { onclick: indietro, disabled: !offset }, "Più recenti") : null,
        g.next_offset ? h("button", { onclick: () => avanti(g.next_offset) }, "Più vecchi") : null,
        h("button", { onclick: () => aggiornaGrafo(true) }, "Aggiorna")));
  } catch (e) {
    if (!signal.aborted && giro === mappa.giro) lista.replaceChildren(h("p.small.soft", null, e.message), h("button", { onclick: () => aggiornaGrafo() }, "Riprova"));
  }
}

/* ---------- Componi ---------- */
const nuovaBozza = () => ({ purpose: "create", output_type: "text", engine: "", project: "", prompt: "", inviato: "", files: [], use_context: false, level: "project", skill: "", altreSkill: [], passi: [], catena: "", chat: null });
let bozza = nuovaBozza();
const MAX_PASSI = 6;
let corsa, ultimoTurno = "", fuocoChat = false;
// Resta la stessa anche cambiando vista: una corsa continua e si ritrova qui.
const uscita = h("section", { id: "uscita", "aria-live": "polite" });
const chatDi = e => ({ id: e.identity.exchange_id, engine: e.execution.engine, project: e.context.project });
const mostraChat = () => {
  chiudi(); fuocoChat = true;
  if ((location.hash || "#/componi") === "#/componi") componi();
  else location.hash = "#/componi";
};
const cambiaChat = prova(async chat => {
  if (corsa) return toast("Attendi la risposta prima di cambiare chat.");
  if (chat?.id && bozza.chat?.id === chat.id) { mostraChat(); return; }
  const { signal } = sessione;
  const scritto = bozza.prompt.trim() && bozza.prompt !== bozza.inviato || bozza.passi.some(p => p.prompt.trim()) || bozza.files.length;
  if (scritto && !await finestra("Cambiare chat?", h("p", null, "La bozza aperta verrà chiusa."), "Cambia chat")) return;
  if (signal.aborted || corsa) return;
  const project = chat?.project || bozza.project;
  if (!chat || chat.id !== ultimoTurno) { uscita.replaceChildren(); ultimoTurno = ""; }
  bozza = { ...nuovaBozza(), project, chat };
  mostraChat();
});
function componi() {
  if (bozza.chat) {
    const origine = bozza.chat;
    const ta = h("textarea", { id: "prompt", value: bozza.prompt, placeholder: "Scrivi il prossimo messaggio", "aria-label": "Messaggio", oninput: e => bozza.prompt = e.target.value,
      onkeydown: e => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); esegui(false); } } });
    main.replaceChildren(
      h("div.chat-bar", null, h("h1", null, "Continua la chat"), h("button", { onclick: () => cambiaChat(null) }, "Nuova chat")),
      h("div.chat-origin", null, h("b", null, nomeMotore(origine.engine)), " · ", S.projects.find(p => p.id === origine.project)?.name || origine.project,
        h("div.barra", null, h("button.small", { onclick: () => scambio(origine.id) }, "Turno precedente"))),
      ta, bozza.files.length ? h("div.riga", null, bozza.files.map(f => h("button.small", { title: "Togli", onclick: () => { bozza.files = bozza.files.filter(x => x !== f); componi(); } }, f.name + "  ×"))) : null,
      h("div.barra", null, h("button", { onclick: allega }, "Allega file"), h("div.fine", null, h("button.main", { id: "via", onclick: () => esegui(false), disabled: !!corsa }, "Invia messaggio"))),
      uscita);
    if (fuocoChat) { fuocoChat = false; ta.focus(); }
    return;
  }
  const P = progetti(); if (!P[bozza.project]) bozza.project = Object.keys(P)[0] || "";
  const usabili = S.engines.filter(e => (e.capabilities || []).includes(bozza.output_type));
  const tipi = Object.fromEntries(Object.entries(TIPI).filter(([k]) => S.engines.some(e => (e.capabilities || []).includes(k)) || k === "text"));
  if (bozza.engine && !usabili.some(e => e.id === bozza.engine)) bozza.engine = "";
  const sel = (k, cls, label, opts) => h("select." + cls, { "aria-label": label, onchange: e => { bozza[k] = e.target.value; componi(); } }, opts);
  // Dal secondo passo in poi: stesse scelte, applicate alla risposta precedente.
  const passo = (x, i) => {
    const cambia = (k, cls, label, opts) => h("select." + cls, { "aria-label": `${label}, passo ${i + 2}`, onchange: e => x[k] = e.target.value }, opts);
    return h("section.passo", null,
      h("div.frase", null, h("b", null, "Poi"), cambia("purpose", "s-scopo", "Scopo", opzioni(SCOPI, x.purpose)), "con",
        cambia("engine", "s-motore", "Motore", [h("option", { value: "" }, "scelta automatica"), ...S.engines.map(e => h("option", { value: e.id, selected: e.id === x.engine }, e.name))]),
        h("button.small", { "aria-label": `Togli il passo ${i + 2}`, onclick: () => { bozza.passi.splice(i, 1); componi(); } }, "Togli"), (t => t && h("span.small.soft", null, t))([x.output_type && x.output_type !== "text" && "Tipo: " + TIPI[x.output_type], x.skills?.length && "Skill: " + x.skills.join(", "), x.use_context && "Usa la memoria del progetto"].filter(Boolean).join(". "))),
      h("textarea.corta", { value: x.prompt, "aria-label": `Richiesta del passo ${i + 2}`, placeholder: "Che cosa fare con la risposta precedente, per esempio: trova gli errori", oninput: e => x.prompt = e.target.value }));
  };
  const catena = bozza.passi.length > 0, fuori = catena || bozza.level === "operation";
  const prog = S.projects.find(p => p.id === bozza.project), mot = S.engines.find(e => e.id === bozza.engine);
  const ta = h("textarea", { id: "prompt", value: bozza.prompt, placeholder: "Descrivi cosa ti serve", "aria-label": "Richiesta", oninput: e => bozza.prompt = e.target.value, onkeydown: e => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); esegui(false); } } });
  const avviso = prog?.cloud === "deny" ? "Questo progetto usa solo motori locali." : mot && !mot.local ? `${mot.name} è un servizio cloud: la richiesta esce dal Mac.` : "";
  const azioni = h("div.fine", null, h("button", { onclick: () => esegui(true), disabled: fuori, title: catena ? "Una catena si esegue subito, non in coda" : fuori ? "Un lavoro in coda deve conservare la risposta" : "" }, "Metti in coda"), h("button.main", { id: "via", onclick: () => esegui(false), disabled: !!corsa }, "Esegui"));
  main.replaceChildren(...[h("div.chat-bar", null, h("h1", null, "Componi"), h("button", { onclick: () => cambiaChat(null) }, "Nuova chat")),
    h("div.frase", null, sel("purpose", "s-scopo", "Scopo", opzioni(SCOPI, bozza.purpose)), sel("output_type", "s-tipo", "Tipo di dati", opzioni(tipi, bozza.output_type)), "con",
      sel("engine", "s-motore", "Motore", [h("option", { value: "" }, "scelta automatica"), ...usabili.map(e => h("option", { value: e.id, selected: e.id === bozza.engine }, e.name))]), "nel progetto", sel("project", "s-prog", "Progetto", opzioni(P, bozza.project))),
    ta, bozza.files.length ? h("div.riga", null, bozza.files.map(f => h("button.small", { title: "Togli", onclick: () => { bozza.files = bozza.files.filter(x => x !== f); componi(); } }, f.name + "  ×"))) : null,
    h("div.barra", null,
      h("label.ck", null, h("input", { type: "checkbox", checked: bozza.use_context, onchange: e => bozza.use_context = e.target.checked }), "Usa la memoria del progetto"),
      S.skills.length ? h("select", { "aria-label": "Skill", onchange: e => bozza.skill = e.target.value }, h("option", { value: "" }, "Nessuna skill"), S.skills.map(k => h("option", { value: k.name, title: k.description, selected: k.name === bozza.skill }, "Skill: " + k.name))) : null,
      bozza.altreSkill.map(k => h("button.small", { title: "Togli", onclick: () => { bozza.altreSkill = bozza.altreSkill.filter(x => x !== k); componi(); } }, `Skill: ${k}  ×`)),
      h("button", { onclick: allega }, "Allega file"),
      h("select", { "aria-label": "Livello di memoria", onchange: e => { bozza.level = e.target.value; componi(); } }, Object.entries(LIVELLI).filter(([k]) => k !== "step").map(([k, t]) => h("option", { value: k, selected: k === bozza.level }, "Conserva: " + t.toLowerCase())))),
    ...bozza.passi.map(passo),
    h("div.barra", null, bozza.passi.length < MAX_PASSI - 1 ? h("button.aggiungi", { onclick: () => { bozza.passi.push({ purpose: "edit", engine: "", prompt: "" }); componi(); main.querySelectorAll("textarea.corta")[bozza.passi.length - 1].focus(); } }, catena ? "Aggiungi un altro passo" : "Fai continuare un altro motore") : null,
      S.catene.length ? h("select", { "aria-label": "Catena salvata", onchange: e => apriCatena(e.target.value) }, h("option", { value: "" }, "Catene salvate"), S.catene.map(c => h("option", { value: c.name }, c.name))) : null,
      catena ? h("button", { onclick: salvaCatena }, "Salva catena") : null, S.catene.some(c => c.name === bozza.catena) ? h("button", { onclick: togliCatena }, `Elimina “${bozza.catena}”`) : null, azioni),
    catena ? h("p.small.soft", null, "Allegati, skill e memoria del progetto scelti qui valgono per il primo passo. Se un passo fallisce non si salva nulla.") : null,
    avviso ? h("p.small.soft", { style: "margin-top:10px" }, avviso) : null, uscita].filter(Boolean));
  if (fuocoChat) { fuocoChat = false; ta.focus(); }
}
const skillScelte = () => [...new Set([bozza.skill, ...bozza.altreSkill].filter(Boolean))];
const passiCatena = () => [{ prompt: bozza.prompt, purpose: bozza.purpose, output_type: bozza.output_type, engine: bozza.engine, use_context: bozza.use_context, skills: skillScelte() }, ...bozza.passi.map(x => ({ prompt: x.prompt, purpose: x.purpose, output_type: x.output_type || "text", engine: x.engine, skills: x.skills || [], use_context: !!x.use_context }))];
const apriCatena = prova(async nome => {
  const c = S.catene.find(x => x.name === nome); if (!c) return;
  const scritto = [bozza, ...bozza.passi].some(x => x.prompt.trim()), uguale = S.catene.some(x => x.name === bozza.catena && JSON.stringify(x.steps.map(p => p.prompt)) === JSON.stringify([bozza, ...bozza.passi].map(p => p.prompt)));
  const { signal } = sessione;
  if (scritto && !uguale && !await finestra("Aprire la catena?", h("p", null, `“${nome}” prende il posto del testo già scritto.`), "Apri")) { if (!signal.aborted) componi(); return; }
  // Ciò che non esiste più si toglie subito, altrimenti partirebbe senza vedersi.
  const persi = new Set(), c_e = (lista, id) => { if (!id || lista.some(x => (x.id || x.name) === id)) return true; persi.add(id); return false; };
  const [p, ...altri] = c.steps.map(x => ({ prompt: x.prompt, purpose: x.purpose, output_type: x.output_type || "text", engine: c_e(S.engines, x.engine) ? x.engine || "" : "", use_context: !!x.use_context, skills: (x.skills || []).filter(k => c_e(S.skills, k)) }));
  Object.assign(bozza, { catena: c.name, prompt: p.prompt, purpose: p.purpose || "create", output_type: p.output_type, engine: p.engine, use_context: p.use_context, skill: p.skills[0] || "", altreSkill: p.skills.slice(1), passi: altri.map(x => ({ ...x, purpose: x.purpose || "create" })) });
  componi();
  if (persi.size) toast("Non ci sono più e li ho tolti: " + [...persi].join(", "));
});
const salvaCatena = prova(async () => {
  if (bozza.passi.some(x => !x.prompt.trim())) return toast("Scrivi la richiesta di ogni passo");
  const campo = h("input", { value: bozza.catena, required: true, maxLength: 60, "aria-label": "Nome della catena", placeholder: "Per esempio: scrivi e rivedi" });
  let salvata;
  if (!await finestra("Salva catena", h("div", null, campo, h("p.small.soft", { style: "margin-top:10px" }, "Si salvano i passi, non gli allegati. Un nome già usato viene sostituito.")), "Salva", async () => { salvata = await api("/chains/" + encodeURIComponent(campo.value.trim()), { method: "PUT", json: { steps: passiCatena() } }); })) return;
  bozza.catena = salvata.name;
  await base(); componi(); toast("Catena salvata");
});
const togliCatena = prova(async () => {
  if (!await finestra("Elimina catena", h("p", null, `“${bozza.catena}” non sarà più tra le catene salvate. Le risposte già ottenute restano.`), "Elimina", () => api("/chains/" + encodeURIComponent(bozza.catena), { method: "DELETE" }).catch(e => { if (e.stato !== 404) throw e; }), "danger")) return;
  bozza.catena = ""; await base(); componi(); toast("Eliminata");
});
const allega = () => {
  const { signal } = sessione, destinataria = bozza;
  h("input", { type: "file", multiple: true, onchange: prova(async e => {
    const project = destinataria.project;
    for (const f of e.target.files) {
      if (signal.aborted || bozza !== destinataria || bozza.project !== project) return;
      const d = new FormData(); d.append("project", project); d.append("file", f);
      const caricato = await api("/files", { method: "POST", body: d });
      if (bozza !== destinataria || bozza.project !== project) return;
      destinataria.files.push(caricato);
    }
    if (bozza === destinataria && (location.hash || "#/componi") === "#/componi") componi();
  }) }).click();
};
async function inviaCorsa(path, corpo) {
  if (path.startsWith("/jobs/")) return api(path, { json: corpo });
  const { signal } = sessione, headers = { "Idempotency-Key": crypto.randomUUID(), "Content-Type": "application/json" };
  const body = JSON.stringify(corpo);
  for (let i = 0; i < 2; i++) {
    try {
      const r = await api(path, { method: "POST", body, headers });
      const id = corpo.background ? r?.job_id : r?.run_id;
      if (typeof id === "string" && id) return r;
    } catch (e) {
      if (signal.aborted || e.stato) throw e;
    }
  }
  throw new Error("Esito ignoto. Controlla in Memoria o nei Lavori prima di ripetere.");
}
async function conConsenso(path, corpo) {
  try { return await inviaCorsa(path, corpo); }
  catch (e) {
    // 403: chi chiede non può autorizzare il cloud, quindi la domanda sarebbe inutile.
    if (e.code !== "cloud_consent_required" || e.stato !== 409 || !e.motore) throw e;
    if (!await finestra("Inviare al cloud?", h("p", null, e.message), "Invia")) return null;
    // In una catena ogni motore cloud si conferma da solo.
    if (corpo.steps) return conConsenso(path, { ...corpo, cloud_engines: [...(corpo.cloud_engines || []), e.motore] });
    return inviaCorsa(path, { ...corpo, cloud_engine: e.motore });
  }
}
/* ---------- Testo formattato ----------
   Solo nodi e testo, mai HTML dal motore: collegamenti e immagini restano scritti per esteso. */
function inLinea(t) {
  if (t.length > 10000) return [t];
  const out = [], re = /(`+)([^`]|[^`][\s\S]*?[^`])\1(?!`)|\*\*(?=\S)([\s\S]+?)\*\*|(^|[^\w*])\*(?=[^\s*])([^*\n]+?)\*(?![\w*])/g; let i = 0, m;
  while ((m = re.exec(t))) {
    out.push(t.slice(i, m.index));
    if (m[2] !== undefined) out.push(h("code", null, m[2])); else if (m[3] !== undefined) out.push(h("strong", null, inLinea(m[3]))); else out.push(m[4], h("em", null, m[5]));
    i = re.lastIndex;
  }
  out.push(t.slice(i)); return out.filter(x => x !== "");
}
function formatta(testo, livello = 0) {
  const righe = testo.replace(/\r\n?/g, "\n").split("\n");
  // Un motore che si ripete non deve bloccare la pagina.
  if (livello > 20 || righe.some(r => r.length > 5000)) return [h("p", null, testo)];
  // Alcuni motori chiudono l'intera risposta in un blocco "markdown".
  while (righe.length && !righe.at(-1).trim()) righe.pop();
  const primo = righe.findIndex(r => r.trim());
  // L'involucro deve chiudersi all'ultima riga, non con un blocco più in alto.
  let aperti = 0;
  const fine = righe.findIndex((r, i) => i >= primo && /^\s*```/.test(r) && (aperti += /^\s*```\s*$/.test(r) ? -1 : 1) <= 0);
  if (!livello && /^```(markdown|md)$/i.test((righe[primo] || "").trim()) && fine === righe.length - 1) { righe.pop(); righe.splice(0, primo + 1); }
  const RECINTO = /^\s*(?:(`{3,})[^`]*|(~{3,}).*)$/, out = [], VOCE = /^(\s*)([-*+]|\d{1,3}[.)])\s+(.*)$/, celle = r => r.trim().replace(/\\\|/g, "\u0001").replace(/^\||\|$/g, "").split("|").map(c => c.trim().replace(/\u0001/g, "|"));
  const speciale = i => RECINTO.test(righe[i]) || /^\s*(#{1,6}\s|>)/.test(righe[i]) || VOCE.test(righe[i]) || /^\s*([-*_])(\s*\1){2,}\s*$/.test(righe[i]) || tab(i), tab = i => righe[i].includes("|") && /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)+\|?\s*$/.test(righe[i + 1] || "") && celle(righe[i + 1]).length === celle(righe[i]).length;
  for (let i = 0; i < righe.length;) {
    const r = righe[i]; let m;
    if (!r.trim()) { i++; continue; }
    if ((m = r.match(RECINTO))) {
      const segno = m[1] || m[2], chiude = v => v.length >= segno.length && v === segno[0].repeat(v.length), corpo = [];
      for (i++; i < righe.length && !chiude(righe[i].trim()); i++) corpo.push(righe[i]);
      i++; out.push(h("pre", null, corpo.join("\n"))); continue;
    }
    if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(r)) { out.push(h("hr")); i++; continue; }
    if ((m = r.trim().match(/^(#{1,6})\s+(.*)$/))) { out.push(h("h" + Math.min(m[1].length + 2, 6), null, inLinea(m[2].replace(/(^|\s)#+$/, "").trim()))); i++; continue; }
    if (tab(i)) {
      const testa = celle(r), corpo = [];
      for (i += 2; i < righe.length && righe[i].includes("|"); i++) {
        if ((corpo.length + 2) * testa.length > 5000) return [h("p", null, testo)];
        corpo.push(celle(righe[i]));
      }
      out.push(h("div.scorri", null, h("table", null, h("thead", null, h("tr", null, testa.map(c => h("th", null, inLinea(c))))), h("tbody", null, corpo.map(x => h("tr", null, testa.map((_, k) => h("td", null, inLinea((k === testa.length - 1 ? x.slice(k).join(" | ") : x[k]) || "")))))))));
      continue;
    }
    if (/^\s*>/.test(r)) { const q = []; for (; i < righe.length && /^\s*>/.test(righe[i]); i++) q.push(righe[i].replace(/^\s*> ?/, "")); out.push(h("blockquote", null, formatta(q.join("\n"), livello + 1))); continue; }
    if ((m = r.match(VOCE))) {
      const base = m[1].length, num = /\d/.test(m[2]), lista = h(num ? "ol" : "ul", num ? { start: parseInt(m[2]) } : null);
      while (i < righe.length && (m = righe[i].match(VOCE)) && m[1].length >= base && m[1].length < base + 2 && /\d/.test(m[2]) === num) {
        const voce = [m[3]], rientro = m[1].length + m[2].length + 1;
        for (i++; i < righe.length; i++) {
          const v = righe[i], sp = v.match(/^\s*/)[0].length;
          if (!v.trim()) { if (/^\s{2,}\S/.test(righe[i + 1] || "")) { voce.push(""); continue; } break; }
          if (sp >= base + 2) voce.push(v.slice(Math.min(sp, rientro))); else if (!speciale(i)) voce.push(v.trim()); else break;
        }
        const figli = formatta(voce.join("\n"), livello + 1); lista.append(h("li", null, figli.length && figli[0].tagName === "P" ? [...figli[0].childNodes, ...figli.slice(1)] : figli));
        while (i + 1 < righe.length && !righe[i].trim() && VOCE.test(righe[i + 1])) i++;
      }
      out.push(lista); continue;
    }
    const par = [r]; for (i++; i < righe.length && righe[i].trim() && !speciale(i); i++) par.push(righe[i]);
    out.push(h("p", null, inLinea(par.join("\n"))));
  }
  return out;
}
const quanti = (n, uno, molti) => `${num(n)} ${n === 1 ? uno : molti}`;
const motivo = t => !t ? "Non registrato" : t === "motore esplicito" ? "Scelto da te" : t[0].toUpperCase() + t.slice(1).replace(/\.$/, "");
// Una corsa per volta: il blocco scatta prima di qualsiasi attesa.
const avviaCorsa = async (path, corpo) => {
  if (corsa) { toast("C'è già una corsa in atto"); return; }
  const { signal } = sessione;
  corsa = "avvio"; componiPulsante();
  try { const r = await conConsenso(path, corpo); if (r) return r.run_id; } finally { if (!signal.aborted && corsa === "avvio") { corsa = null; componiPulsante(); } }
};
const componiPulsante = () => { if ($("#via")) $("#via").disabled = !!corsa; };
const rilancia = prova(async (id, scelte) => {
  const n = await avviaCorsa(`/exchanges/${id}/rerun`, scelte); if (!n) return;
  segui(n);
  if (location.hash !== "#/componi") location.hash = "#/componi";
});
const esegui = prova(async background => {
  if (!bozza.prompt.trim()) return toast("Scrivi prima la richiesta");
  if (bozza.chat) {
    const turno = { ...bozza.chat, prompt: bozza.prompt, files: [...bozza.files] };
    const n = await avviaCorsa(`/exchanges/${turno.id}/continue`, { prompt: turno.prompt, file_ids: turno.files.map(f => f.id) });
    if (n) {
      if (bozza.prompt === turno.prompt) bozza.prompt = "";
      bozza.files = bozza.files.filter(f => !turno.files.includes(f));
      segui(n, turno);
      if ((location.hash || "#/componi") === "#/componi") { fuocoChat = true; componi(); }
    }
    return;
  }
  if (bozza.passi.length && [bozza, ...bozza.passi].some(x => x.prompt.includes("{testo}"))) return toast("Metti il tuo testo al posto di {testo}");
  const corpo = { project: bozza.project, prompt: bozza.prompt, purpose: bozza.purpose, output_type: bozza.output_type, file_ids: bozza.files.map(f => f.id), memory_level: bozza.level, use_context: bozza.use_context, allow_cloud: false, background };
  if (bozza.engine) corpo.engine = bozza.engine;
  if (skillScelte().length) corpo.skills = skillScelte();
  if (background) { if (await conConsenso("/runs", corpo)) { toast("In coda"); location.hash = "#/lavori"; } return; }
  if (bozza.passi.length) {
    if (bozza.passi.some(x => !x.prompt.trim())) return toast("Scrivi la richiesta di ogni passo");
    const { project, memory_level, background: _, allow_cloud, ...primo } = corpo;
    const n = await avviaCorsa("/pipelines", { project, memory_level, steps: [primo, ...bozza.passi.map(x => ({ prompt: x.prompt, purpose: x.purpose, output_type: x.output_type || "text", ...(x.engine && { engine: x.engine }), ...(x.skills?.length && { skills: x.skills }), ...(x.use_context && { use_context: true }) }))] });
    if (n) { bozza.inviato = primo.prompt; segui(n); }
    return;
  }
  const n = await avviaCorsa("/runs", corpo); if (n) { bozza.inviato = corpo.prompt; segui(n); }
});
// EventSource non può inviare l'intestazione di accesso: stessa ripresa, con fetch.
async function eventi(id, riceve) {
  const { signal } = sessione;
  let ultimo = 0, errori = 0;
  while (!signal.aborted) {
    try {
      const r = await chiama(`/runs/${id}/events`, { headers: ultimo ? { "Last-Event-ID": String(ultimo) } : {} });
      if (!r.ok) return false;
      const flusso = r.body.pipeThrough(new TextDecoderStream()).getReader(); let resto = "";
      for (;;) {
        const { value, done } = await flusso.read(); if (signal.aborted) return false; if (done) break;
        errori = 0;
        const blocchi = (resto + value).split("\n\n"); resto = blocchi.pop();
        for (const b of blocchi) {
          let tipo = "", dati = "";
          for (const l of b.split("\n")) { if (l.startsWith("event:")) tipo = l.slice(6).trim(); else if (l.startsWith("data:")) dati += l.slice(5); else if (l.startsWith("id:")) ultimo = +l.slice(3); }
          if (!dati) continue;
          riceve(tipo, JSON.parse(dati)); if (tipo === "RUN_FINISHED" || tipo === "RUN_ERROR") return true;
        }
      }
    } catch (e) { if (signal.aborted) return false; }
    if (++errori > 5) return false;
    await new Promise(ok => setTimeout(ok, 1000 * errori));
  }
}
async function segui(id, turno) {
  const { signal } = sessione;
  corsa = id;
  let passi = {}, ol = h("ol.passi"), txt = h("div.risposta"), piede = h("div");
  const passo = (n, c) => { passi[n] ??= ol.appendChild(h("li", null, n)); passi[n].className = c; };
  const stop = h("button", { onclick: prova(() => api(`/runs/${id}/cancel`, { method: "POST" })) }, "Interrompi");
  const tratta = h("section.chat-turn", null, turno ? h("div.chat-origin", null, h("b", null, "Tu"), h("div.risposta", null, turno.prompt)) : null, ol, txt, piede, stop);
  if (turno && ultimoTurno === turno.id) uscita.append(tratta);
  else { uscita.replaceChildren(tratta); ultimoTurno = ""; }
  componiPulsante();
  // Lo scambio esiste solo quando tutta la corsa è registrata.
  const grezzo = new Map(), attesa = [], dopo = b => (attesa.push(b), b);
  let salvato, completato = false, fallito = false;
  const chiuso = await eventi(id, (tipo, d) => {
    if (tipo === "RUN_FINISHED") {
      completato = true; attesa.forEach(b => b.hidden = false);
      if (salvato) ultimoTurno = salvato.id;
    }
    if (tipo === "CUSTOM" && d.name === "pipeline_step") {
      if (d.value.index > 1) { passi = {}; ol = h("ol.passi"); txt = h("div.risposta"); piede = h("div"); }
      stop.before(h("h2", null, `Passo ${d.value.index} di ${d.value.count}`), ol, txt, piede);
    }
    if (tipo === "STEP_STARTED") passo(d.stepName, "on");
    if (tipo === "STEP_FINISHED") passo(d.stepName, "ok");
    if (tipo === "TEXT_MESSAGE_START") { txt.textContent = ""; grezzo.delete(txt); }
    if (tipo === "TEXT_MESSAGE_CONTENT") { txt.append(d.delta); grezzo.set(txt, (grezzo.get(txt) || "") + d.delta); }
    if (tipo === "CUSTOM" && d.name === "routing") piede.replaceChildren(h("p.small.soft", { style: "margin-top:14px" }, `${nomeMotore(d.value.engine)}. ${motivo(d.value.reason)}.`));
    const copia = grezzo.get(txt) || "";
    if (tipo === "CUSTOM" && d.name === "envelope" && d.value.intent.output_type === "text") txt.replaceChildren(...formatta(copia));
    if (tipo === "CUSTOM" && d.name === "envelope") {
      const e = d.value, persistente = ["project", "longterm"].includes(e.context.memory_level), chat = chatDi(e);
      if (persistente) salvato = chat;
      piede.append(h("div.barra", null,
        persistente ? dopo(h("button", { hidden: true, onclick: () => scambio(chat.id) }, "Dettagli dello scambio")) : h("span.small.soft", null, "Risposta temporanea: non resta in memoria."),
        persistente ? dopo(h("button", { hidden: true, onclick: () => cambiaChat(chat) }, `Continua con ${nomeMotore(chat.engine)}`)) : null,
        h("button", { onclick: () => navigator.clipboard.writeText(copia).then(() => toast("Copiato")) }, "Copia"), h("span.small.soft", null, consumo(e))));
    }
    if (tipo === "RUN_ERROR") { fallito = true; Object.values(passi).filter(x => x.className === "on").forEach(x => x.className = "ko"); txt.after(h("div.nota.ko", null, `${d.message} Nulla è stato salvato in memoria.`)); }
  });
  if (signal.aborted) return;
  if (!chiuso) txt.after(h("div.nota.ko", null, "Collegamento perso: non so com'è finita. Controlla in Memoria prima di ripetere."));
  corsa = null; stop.remove(); componiPulsante();
  if (turno && bozza.chat?.id === turno.id) {
    if (completato && salvato) bozza.chat = salvato;
    if (fallito && !bozza.prompt && !bozza.files.length) { bozza.prompt = turno.prompt; bozza.files = turno.files; }
    if ((location.hash || "#/componi") === "#/componi") {
      fuocoChat = document.activeElement?.id === "prompt";
      componi();
    }
  }
  base(true).catch(() => {});
}
const consumo = e => { const u = e.outcome.usage || {}; return `${u.estimated ? "circa " : ""}${num(u.input_tokens)} token in entrata, ${num(u.output_tokens)} in uscita`; };

/* ---------- Memoria ---------- */
const F = { q: "", project: "", level: "", category: "", mode: "auto" };
const GENERI = { decision: "Decisione", fact: "Fatto", instruction: "Istruzione", result: "Risultato" };
const MODI = { auto: "Significato e parole", meaning: "Solo significato", words: "Frase esatta" };
const memoria = async () => {
  const lista = h("div", { "aria-live": "polite" }), { signal } = sessione; let t, giro = 0;
  const [cat, prop] = await Promise.all([api("/categories"), api("/proposals")]), nomi = [...new Set(cat.items.map(c => c.name))];
  if (F.category && !nomi.includes(F.category)) F.category = "";
  const carica = async cursor => {
    if (signal.aborted) return;
    const q = new URLSearchParams({ limit: 40 }); for (const k in F) if (F[k] && (k !== "mode" || F.q.trim() && !cursor)) q.set(k, F[k]); if (cursor) q.set("cursor", cursor);
    // La ricerca per significato può tardare: vale solo l'ultima chiesta.
    const n = ++giro, r = await api("/exchanges?" + q); if (n !== giro) return; if (!cursor) lista.replaceChildren(); $("#altri")?.remove();
    if (!r.items.length && !cursor) lista.append(vuoto(F.q ? "Nessuno scambio trovato." : F.project || F.level || F.category ? "Nessuno scambio con questi filtri." : "La memoria è vuota. Ogni richiesta riuscita comparirà qui."));
    if (r.fallback && !cursor) lista.append(h("p.small.soft", null, "Ricerca per significato non disponibile: ho cercato la frase esatta."));
    lista.append(...r.items.map(({ envelope: e, excerpt_prompt: p, excerpt_response: a, category: c, kind: g }) => h("button.scambio", { onclick: () => scambio(e.identity.exchange_id) }, h("b", null, p), h("span.ris", null, a),
      h("span.riga", null, ...(e.execution.engine === "memoria" ? [tag("Ricordo", "v")] : [tag(SCOPI[e.intent.purpose] || e.intent.purpose, "v"), tag(nomeMotore(e.execution.engine), "r")]), tag(LIVELLI[e.context.memory_level], "b"), quando(e.outcome.started_at), e.context.interface === "cli" && e.execution.routing_reason === "importazione CLI" ? tag("Dal terminale", "g") : null, c && tag(c), g && tag(GENERI[g] || g)))));
    if (r.next_cursor) lista.append(h("button", { id: "altri", onclick: prova(() => carica(r.next_cursor)) }, "Mostra altri"));
  };
  const cambia = (k, w) => e => { F[k] = e.target.value; clearTimeout(t); t = setTimeout(prova(() => carica()), w); };
  main.replaceChildren(testata("Memoria", "Richieste e risposte, con motore e file usati.",
    h("button", { onclick: () => location.hash = "#/categorie" }, "Categorie"), h(prop.items.length ? "button.main" : "button", { onclick: () => location.hash = "#/proposte" }, prop.items.length ? `Da approvare: ${num(prop.items.length)}` : "Proposte")),
    h("div.filtri", null, h("input", { type: "search", value: F.q, placeholder: "Cerca, anche con parole tue", "aria-label": "Cerca", oninput: cambia("q", 350) }),
      h("select", { "aria-label": "Tipo di ricerca", onchange: cambia("mode", 0) }, opzioni(MODI, F.mode)),
      h("select", { "aria-label": "Progetto", onchange: cambia("project", 0) }, h("option", { value: "" }, "Tutti i progetti"), opzioni(progetti(), F.project)),
      h("select", { "aria-label": "Livello", onchange: cambia("level", 0) }, h("option", { value: "" }, "Tutti i livelli"), opzioni(LIVELLI, F.level)),
      nomi.length ? h("select", { "aria-label": "Categoria", onchange: cambia("category", 0) }, h("option", { value: "" }, "Tutte le categorie"), nomi.map(n => h("option", { value: n, selected: n === F.category }, n))) : null), lista);
  await carica();
};
const risposta = t => {
  const vista = h("div.risposta", null, formatta(t)); let grezza = false;
  const b = h("button", { onclick: () => { grezza = !grezza; vista.replaceChildren(...(grezza ? [t] : formatta(t))); b.textContent = grezza ? "Testo formattato" : "Testo originale"; } }, "Testo originale");
  return [vista, b];
};
const scambio = prova(async id => {
  const { signal } = sessione, [e, cat] = await Promise.all([api("/exchanges/" + id), api("/categories")]), env = e.envelope || e, x = env.execution;
  const testi = await Promise.all((env.data.inputs || []).filter(f => f.role === "prompt").concat((env.data.outputs || []).filter(f => f.role === "response")).map(async f => [f, await testo(f)]));
  signal.throwIfAborted();
  // Un ricordo approvato non viene da un motore: niente consumi, risposta o rilancio.
  const ricordo = x.engine === "memoria"; if (ricordo) testi.splice(1);
  apri(h("h1", null, ricordo ? "Ricordo" : "Scambio"), h("dl", null, ...[ricordo ? null : ["Motore", `${nomeMotore(x.engine)}, ${x.model}`], ["Perché", motivo(x.routing_reason)], ...(x.extensions?.length ? [["Skill", x.extensions.map(k => k.name).join(", ")]] : []), ["Quando", quando(env.outcome.started_at)], ricordo ? null : ["Durata", `${((new Date(env.outcome.ended_at) - new Date(env.outcome.started_at)) / 1000).toFixed(1)} s`], ricordo ? null : ["Consumo", consumo(env)], ["ID", env.identity.exchange_id], ["Transazione", env.identity.transaction_id]].filter(Boolean).flatMap(([a, b]) => [h("dt", null, a), h("dd", null, b)])),
    promuovi("exchange", id, env.context.memory_level), classifica(id, e, cat.items),
    ...ricordo ? [] : [h("div.barra", null, h("button.main", { onclick: () => cambiaChat(chatDi(env)) }, `Continua con ${nomeMotore(x.engine)}`)), h("h2", null, "Rilancia con un'altra combinazione"),
    h("div.frase", { style: "font-size:15px;margin:0" }, h("select.s-scopo", { id: "rs", "aria-label": "Scopo" }, opzioni(SCOPI, env.intent.purpose)), "con", h("select.s-motore", { id: "re", "aria-label": "Motore" }, h("option", { value: "" }, "scelta automatica"), S.engines.map(m => h("option", { value: m.id, selected: m.id === x.engine }, m.name))),
      h("button", { onclick: () => rilancia(id, { purpose: $("#rs").value, engine: $("#re").value || undefined }) }, "Rilancia"))],
    ...testi.flatMap(([f, t]) => [h("h2", null, ricordo ? "Testo" : f.role === "prompt" ? "Richiesta" : "Risposta"), ...[!/^text\/(plain|markdown)/.test(f.media_type) || f.role !== "prompt" && env.intent.output_type !== "text" ? h("pre", null, t) : f.role === "prompt" ? h("div.risposta", null, t) : risposta(t)].flat(), h("button", { onclick: () => fileDettaglio(f.file_id) }, "Provenienza")]),
    h("details", null, h("summary", null, "Busta completa"), h("pre", null, JSON.stringify(env, null, 2))));
});
// "auto" restituisce la scelta al calcolo.
const classifica = (id, e, categorie) => {
  const nomi = [...new Set(categorie.filter(c => !c.project || c.project === e.envelope.context.project).map(c => c.name))], invia = json => prova(async () => { await api(`/exchanges/${id}/classify`, { json }); toast("Aggiornato"); scambio(id); })();
  return h("div.barra", null, nomi.length ? h("select", { "aria-label": "Categoria", onchange: ({ target: { value: v } }) => invia(v === "auto" ? { auto: true } : { category: v.slice(2) }) },
      e.category_chosen && !e.category ? h("option", { value: "", selected: true, disabled: true }, "Categoria eliminata") : null, h("option", { value: "auto", selected: !e.category_chosen }, e.category && !e.category_chosen ? `Automatica: ${e.category}` : "Categoria automatica"), nomi.map(n => h("option", { value: "c:" + n, selected: !!e.category_chosen && n === e.category }, n))) : null,
    h("select", { "aria-label": "Tipo di ricordo", onchange: ({ target: { value: v } }) => invia({ kind: v }) }, h("option", { value: "" }, "Tipo non indicato"), opzioni(GENERI, e.kind)));
};
const promuovi = (kind, id, livello) => { const k = Object.keys(LIVELLI), su = k.slice(k.indexOf(livello) + 1);
  return h("div.barra", null, tag(LIVELLI[livello] || livello, "b"), su.map(l => h("button", { onclick: prova(async () => { await api("/promote", { json: { kind, id, level: l } }); toast("Promosso: " + LIVELLI[l]); aggiornaGrafo(true); kind === "file" ? fileDettaglio(id) : scambio(id); }) }, "Promuovi a " + LIVELLI[l].toLowerCase()))); };

/* ---------- Categorie ---------- */
const categorie = async () => {
  const l = (await api("/categories")).items, dove = c => c.project ? progetti()[c.project] || c.project : "Tutti i progetti";
  const modulo = c => finestra(c ? `Modifica “${c.name}”` : "Nuova categoria", h("div", null, c ? null : h("label", null, "Nome", h("input", { id: "cn", required: true, maxLength: 60 })), h("label", null, "Descrizione", h("textarea.corta", { id: "cd", value: c?.description || "", maxLength: 1000, placeholder: "Che cosa contiene, in una o due frasi" })),
    c ? null : h("label", null, "Dove vale", h("select", { id: "cp" }, h("option", { value: "" }, "Tutti i progetti"), opzioni(progetti()))), h("p.small.soft", null, "La descrizione serve ad assegnare gli scambi da soli. Senza descrizione la categoria si assegna a mano.")),
    c ? "Salva" : "Crea categoria", async () => {
      const name = c?.name || $("#cn").value.trim(), project = c ? c.project || "" : $("#cp").value;
      if (!c && l.some(x => x.name === name && (x.project || "") === project)) throw new Error("Questa categoria esiste già");
      await api("/categories", { json: { name, project, description: $("#cd").value } });
    }).then(ok => ok && prova(categorie)());
  const togli = prova(async c => { if (await finestra("Eliminare la categoria?", h("p", null, `“${c.name}” sparisce dai filtri. Gli scambi restano in memoria.`), "Elimina", () => api(`/categories/${encodeURIComponent(c.name)}?project=${encodeURIComponent(c.project || "")}`, { method: "DELETE" }), "danger")) await categorie(); });
  main.replaceChildren(testata("Categorie", "Gli scambi si assegnano da soli in base alla descrizione. La tua scelta vale sempre di più.", h("button", { onclick: () => location.hash = "#/memoria" }, "Torna alla memoria"), h("button.main", { onclick: () => modulo() }, "Nuova categoria")),
    l.length ? tabella([["Nome"], ["Descrizione"], ["Dove vale"], ["Scambi", 1], [""]], l.map(c => h("tr", null, h("td", null, c.name), h("td", null, c.description || h("span.soft", null, "Solo a mano")), h("td", null, dove(c)), h("td.n", null, num(c.count)), h("td", null, h("div.barra", { style: "margin:0;flex-wrap:nowrap;gap:8px" }, h("button", { onclick: () => modulo(c) }, "Modifica"), h("button.danger", { onclick: () => togli(c) }, "Elimina")))))) : vuoto("Nessuna categoria. Creane una e descrivi che cosa contiene."));
};

/* ---------- Proposte ---------- */
const proposte = async () => {
  const l = (await api("/proposals")).items, LIV = { project: LIVELLI.project, longterm: LIVELLI.longterm };
  const decidi = (p, azione, json, detto) => prova(async () => { await api(`/proposals/${p.id}/${azione}`, { json }); toast(detto); await proposte(); });
  main.replaceChildren(testata("Proposte", "Gli agenti propongono, tu decidi che cosa entra in memoria.", h("button", { onclick: () => location.hash = "#/memoria" }, "Torna alla memoria")),
    ...(l.length ? l.map(p => { const liv = h("select", { "aria-label": "Conserva in" }, opzioni(LIV, p.level));
      return h("article.proposta", null, h("div.risposta", null, p.text),
        h("div.riga", null, tag(progetti()[p.project] || p.project, "b"), p.kind && tag(GENERI[p.kind] || p.kind), `${p.actor}, ${quando(p.created_at)}`),
        p.sources.length ? h("div.riga", null, "Fonti:", p.sources.map((x, i) => h("button.small", { onclick: () => x.id.startsWith("ex") ? scambio(x.id) : fileDettaglio(x.id) }, `${x.id.startsWith("ex") ? "Scambio" : "File"} ${i + 1}`))) : null,
        p.neighbors.length ? h("div.nota", null, h("b", null, "Somiglia a ricordi già presenti"), p.neighbors.map(n => h("div.barra", null, h("span", { style: "flex:1 1 260px" }, n.excerpt_prompt), h("button", { onclick: () => scambio(n.id) }, "Apri"), h("button", { onclick: () => decidi(p, "accept", { level: liv.value, replaces: n.id }, "Ricordo sostituito")() }, "Approva e sostituisci questo")))) : null,
        p.meaning_checked ? null : h("p.small.soft", { style: "margin:8px 0 0" }, "Confrontata con gli altri ricordi solo per parole."),
        h("div.barra", null, liv, h("div.fine", null, h("button.danger", { onclick: decidi(p, "reject", {}, "Rifiutata") }, "Rifiuta"), h("button.main", { onclick: () => decidi(p, "accept", { level: liv.value }, "Aggiunta alla memoria")() }, "Approva")))); }) : [vuoto("Nessuna proposta in attesa.")]));
};

/* ---------- File ---------- */
const filtriFile = () => ({ q: "", dove: "nome", cartella: "", etichetta: "", tutti: false });
const FF = filtriFile();
const RIGHE = 200;
const percorso = f => (f.folder ? f.folder + "/" : "") + f.name;
const autore = f => f.producer === "user" ? "Tu" : f.producer === "engine" ? nomeMotore(f.engine) : f.engine ? `Forse ${nomeMotore(f.engine)}` : "Non noto";
const file = async () => {
  const lista = h("div", { "aria-live": "polite" }), scelte = h("div.filtri", { style: "margin:0" }); let t, giro = 0;
  const carica = async () => {
    const n = ++giro, dentro = FF.dove === "contenuto" && FF.q.trim(), q = new URLSearchParams(FF.tutti ? { all: true } : {});
    if (dentro) q.set("text", FF.q);
    const r = await api("/files?" + q); if (n !== giro) return;
    const cartelle = [...new Set(r.items.flatMap(f => f.folder.split("/").map((_, i, a) => a.slice(0, i + 1).join("/"))))].filter(Boolean).sort(), etichette = [...new Set(r.items.flatMap(f => f.labels || []))].sort();
    if (FF.cartella && !cartelle.includes(FF.cartella)) cartelle.push(FF.cartella);
    if (FF.etichetta && !etichette.includes(FF.etichetta)) etichette.push(FF.etichetta);
    const scegli = (k, tutte, voci) => voci.length ? h("select", { "aria-label": tutte, onchange: e => { FF[k] = e.target.value; prova(carica)(); } }, h("option", { value: "" }, tutte), voci.map(v => h("option", { value: v, selected: v === FF[k] }, v))) : null;
    scelte.replaceChildren(...[scegli("cartella", "Tutte le cartelle", cartelle), scegli("etichetta", "Tutte le etichette", etichette)].filter(Boolean));
    const cerca = dentro ? "" : FF.q.trim().toLowerCase(), l = r.items.filter(f => (!FF.cartella || (f.folder + "/").startsWith(FF.cartella + "/")) && (!FF.etichetta || (f.labels || []).includes(FF.etichetta)) && percorso(f).toLowerCase().includes(cerca));
    const righe = da => l.slice(da, da + RIGHE).map(f => h("tr.vai", { tabIndex: 0, onclick: () => fileDettaglio(f.id), onkeydown: e => e.key === "Enter" && fileDettaglio(f.id) },
      h("td", { style: "min-width:230px" }, h("b", null, f.name), f.folder ? h("div.small.soft", null, f.folder) : null, f.labels?.length ? h("div.riga", { style: "margin-top:4px" }, f.labels.map(x => tag(x))) : null),
      h("td", null, autore(f), f.request ? h("div.small.soft.due", null, f.request) : null), h("td.n", null, f.version), h("td.n", null, byte(f.bytes)), h("td", null, quando(f.updated_at))));
    const tab = l.length ? tabella([["Nome"], ["Ultima modifica di"], ["Versioni", 1], ["Dimensione", 1], ["Quando"]], righe(0)) : vuoto(FF.q || FF.cartella || FF.etichetta ? "Nessun file con questi filtri." : "Nessun file. Allegane uno da Componi, o attiva l'importazione dal terminale.");
    let da = RIGHE; const altri = h("button", { style: "margin-top:12px", onclick: () => { tab.querySelector("tbody").append(...righe(da)); da += RIGHE; altri.hidden = da >= l.length; } }, "Mostra altri");
    lista.replaceChildren(...[r.fallback ? h("p.small.soft", null, "Ricerca per significato non disponibile: ho cercato le parole.") : null, tab, l.length > RIGHE ? altri : null].filter(Boolean));
  };
  const presto = () => { clearTimeout(t); t = setTimeout(prova(carica), 300); };
  main.replaceChildren(testata("File", "Ogni file conserva le versioni, chi le ha fatte e con quale richiesta."),
    h("div.filtri", null, h("input", { type: "search", value: FF.q, placeholder: "Cerca un file", "aria-label": "Cerca un file", oninput: e => { FF.q = e.target.value; presto(); } }),
      h("select", { "aria-label": "Dove cercare", onchange: e => { FF.dove = e.target.value; presto(); } }, opzioni({ nome: "Nel nome", contenuto: "Nel contenuto" }, FF.dove)), scelte),
    h("label.ck", { style: "margin-bottom:12px" }, h("input", { type: "checkbox", checked: FF.tutti, onchange: e => { FF.tutti = e.target.checked; presto(); } }), "Mostra anche i testi di richieste e risposte"), lista);
  await carica();
};
// Gli stessi tipi che il server mostra: un SVG può contenere script.
const anteprima = async f => {
  if (!["image/png", "image/jpeg", "image/gif", "image/webp"].includes(f.media_type) || f.bytes > 10485760) return null;
  const { signal } = sessione, r = await chiama(`/files/${f.id}/content?version=${f.version}`); if (!r.ok) return null;
  const blob = await r.blob(), src = await new Promise(ok => { const l = new FileReader(); l.onload = () => ok(l.result); l.onerror = () => ok(""); l.readAsDataURL(blob); });
  signal.throwIfAborted(); return src ? h("img.anteprima", { src, alt: "Anteprima di " + f.name }) : null;
};
const fileDettaglio = prova(async (id, versione = 0) => {
  const q = versione ? `?version=${versione}` : "";
  const [f, g, elenco] = await Promise.all([api("/files/" + id + q), api(`/files/${id}/provenance` + q), api(`/files/${id}/versions` + q)]);
  const versioni = elenco.items;
  versioni.sort((a, b) => b.version - a.version);
  const storica = f.version !== versioni[0]?.version;
  const nome = Object.fromEntries(g.nodes.map(n => [chiaveNodo(n.id, n.version), n]));
  const nodo = n => n ? h("a", { href: "#", onclick: e => { e.preventDefault(); n.kind === "exchange" ? scambio(n.id) : fileDettaglio(n.id, n.version); } }, (n.label || n.id) + (n.id === id ? ` · v${n.version}` : "")) : "?";
  const differenze = h("div"), aggiorna = async detto => { toast(detto); await fileDettaglio(id); if (location.hash === "#/file") await file(); };
  const confronta = (da, a) => prova(async () => { const { diff } = await api(`/files/${id}/diff?from=${da}&to=${a}`); differenze.replaceChildren(h("h2", null, `Dalla versione ${da} alla ${a}`), diff ? h("pre", null, diff.split("\n").map(r => h("span." + (r[0] === "+" ? "piu" : r[0] === "-" ? "meno" : "uguale"), null, r + "\n"))) : h("p.soft", null, "Il testo è lo stesso: sono cambiati nome, cartella o etichette.")); differenze.scrollIntoView({ block: "nearest" }); });
  const ripristina = v => prova(async () => { if (await finestra(`Tornare alla versione ${v.version}?`, h("p", null, "Diventa la versione più recente. Quelle successive restano nell'elenco."), "Ripristina", () => api(`/files/${id}/restore`, { json: { version: v.version } }))) await aggiorna("Ripristinata"); });
  const sposta = prova(async () => {
    const c = h("input", { value: f.folder, placeholder: "Per esempio: relazioni/2026" }), n = h("input", { value: f.name, required: true }), e = h("input", { value: (f.labels || []).join(", "), placeholder: "Separate da virgole" });
    if (await finestra("Sposta, rinomina, etichetta", h("div", null, h("label", null, "Nome", n), h("label", null, "Cartella", c), h("label", null, "Etichette", e)), "Salva", () => api("/files/" + id, { method: "PATCH", json: { name: n.value.trim(), folder: c.value.trim(), labels: e.value.split(",").map(x => x.trim()).filter(Boolean) } }))) await aggiorna("Salvato");
  });
  const figura = await anteprima(f);
  apri(...[h("h1", null, f.name), storica ? h("p.small.soft", null, `Versione storica ${f.version}`) : null, figura].filter(Boolean), h("dl", null, ...[["Cartella", f.folder || "Nessuna"], ["Etichette", (f.labels || []).join(", ") || "Nessuna"], ["Tipo", f.media_type], ["Dimensione", byte(f.bytes)], ["Impronta", f.sha256], ["ID", f.id]].flatMap(([a, b]) => [h("dt", null, a), h("dd", null, b)])),
    ...(storica ? [] : [promuovi("file", id, f.level)]), h("div.barra", null, h("button", { onclick: prova(() => scarica(id, f.name, f.version)) }, "Scarica"), storica ? h("button", { onclick: () => fileDettaglio(id) }, "Versione corrente") : h("button", { onclick: sposta }, "Sposta o rinomina")),
    h("h2", null, "Versioni"), h("ol.versioni", null, versioni.map((v, i) => h("li", null, h("div", null, h("b", null, `Versione ${v.version}`), ` ${autore(v)}, ${quando(v.updated_at)}, ${byte(v.bytes)}`),
      v.request ? h("div.small.soft.due", null, v.request) : null, v.link === "observed" ? h("div.small.soft", null, "Letto dopo la richiesta: può averlo cambiato anche altro.") : null,
      h("div.barra", { style: "gap:8px;margin-top:6px" }, v.exchange_id ? h("button", { onclick: () => scambio(v.exchange_id) }, "Apri la richiesta") : null, versioni[i + 1] ? h("button", { onclick: confronta(versioni[i + 1].version, v.version) }, "Che cosa è cambiato") : null, i ? h("button", { onclick: ripristina(v) }, "Ripristina") : null)))), differenze,
    h("h2", null, "Provenienza"), g.edges.length ? h("ul.grafo", null, g.edges.map(e => h("li", null, nodo(nome[chiaveNodo(e.from, e.from_version)]), ` ${REL_GRAFO[e.rel] || e.rel} `, nodo(nome[chiaveNodo(e.to, e.to_version)])))) : h("p.soft", null, "Caricato da te, senza origine registrata."));
});

/* ---------- Lavori ---------- */
let polling;
const lavori = async () => {
  const r = await api("/jobs"), l = r.items || r, az = (id, a) => prova(async () => { await conConsenso(`/jobs/${id}/${a}`, {}); lavori(); });
  if (!location.hash.startsWith("#/lavori")) return;
  main.replaceChildren(testata("Lavori", "I motori locali eseguono un lavoro alla volta."),
    l.length ? tabella([["Richiesta"], ["Motore"], ["Stato"], ["Tentativi", 1], ["Creato"], [""]], l.map(j => h("tr", null, h("td", null, j.title, j.error ? h("div.small", { style: "color:var(--bad)" }, j.error) : null), h("td", null, nomeMotore(j.engine)), h("td", null, stato(j.status)), h("td.n", null, j.attempts), h("td", null, quando(j.created_at)),
      h("td", null, ["queued", "running"].includes(j.status) ? h("button", { onclick: az(j.id, "cancel") }, "Annulla") : ["failed", "cancelled"].includes(j.status) ? h("button", { onclick: az(j.id, "retry") }, "Riprova") : j.exchange_id ? h("button", { onclick: () => scambio(j.exchange_id) }, "Apri") : null)))) : vuoto("Nessun lavoro. Da Componi scegli “Metti in coda”."));
  clearTimeout(polling); if (l.some(j => ["queued", "running"].includes(j.status))) polling = setTimeout(prova(lavori), 2500);
};

/* ---------- Motori ---------- */
const motori = async () => {
  const [u] = await Promise.all([api("/usage?days=30"), base()]), g = {};
  for (const d of u.daily) g[d.date] = (g[d.date] || 0) + d.calls;
  const giorni = Array.from({ length: 30 }, (_, i) => { const d = new Date(); d.setDate(d.getDate() - 29 + i); const k = [d.getFullYear(), String(d.getMonth() + 1).padStart(2, "0"), String(d.getDate()).padStart(2, "0")].join("-"); return [k, g[k] || 0]; }), max = Math.max(1, ...giorni.map(x => x[1]));
  main.replaceChildren(testata("Motori", "Disponibilità e consumi di oggi: chiamate dell'harness e, se le importi, richieste fatte dal terminale."),
    ...S.engines.map(e => { const o = e.usage_today || {}, lim = e.limits?.daily_calls, ok = e.health?.state === "ok", finita = e.state === "exhausted";
      return h("div.motore", null, h("div", null, h("b", null, e.name), h("div.small.soft", null, !e.model || e.model === "unknown" ? "modello predefinito" : e.model), h("div.small.soft", null, "Uso commerciale: " + ({ yes: "consentito", no: "non consentito" }[e.commercial_use] || "da verificare"))),
        h("div", null, tag(e.local ? "Locale" : "Cloud", e.local ? "g" : "r"), " ", tag(ok ? "Pronto" : finita ? "Quota esaurita" : "Non disponibile", ok ? "g" : "ko"), finita ? h("div.small.soft", null, `${ORIGINI[e.state_source] || "Torna"} ${quando(e.reset_at)} `, e.state_source !== "local_limit" && h("button", { onclick: prova(async () => { await api(`/engines/${e.id}/reset`, { json: {} }); toast("Motore di nuovo disponibile"); await motori(); }) }, "Riprova ora")) : e.health?.detail && e.health.detail !== e.model ? h("div.small.soft", null, e.health.detail === "unavailable" ? "non risponde" : ESITI[e.health.detail] || e.health.detail) : null),
        h("div.small", null, lim ? `${num(e.limit_calls_today)} di ${num(lim)} chiamate dell'harness` : quanti(o.calls || 0, "chiamata", "chiamate"), lim ? h("div.uso", null, h("i", { style: `width:${Math.min(100, 100 * (e.limit_calls_today || 0) / lim)}%` })) : null,
          h("div.soft", null, `${lim ? quanti(o.calls || 0, "chiamata", "chiamate") + " con le CLI, " : ""}${num((o.input_tokens || 0) + (o.output_tokens || 0))} token`))); }),
    h("h2", null, `Chiamate negli ultimi 30 giorni: ${num(giorni.reduce((a, x) => a + x[1], 0))}`),
    h("div.giorni", { role: "img", "aria-label": "Chiamate al giorno" }, giorni.map(([d, n]) => h("div", { style: `height:${100 * n / max}%`, title: `${d}: ${n}` }))), h("div.testa.small.soft", null, h("span", null, "30 giorni fa"), h("span", null, `massimo ${num(max)}`), h("span", null, "oggi")));
};

/* ---------- Andamento ---------- */
const GIORNI = { 7: "Ultimi 7 giorni", 30: "Ultimi 30 giorni", 90: "Ultimi 90 giorni" }, GRAVITA = { warn: "Avvisi ed errori", error: "Solo errori", info: "Tutto" };
const ESITI = { quota_exhausted: "quota esaurita", auth_required: "accesso scaduto", timeout: "tempo scaduto", unavailable: "non disponibile", cancelled: "annullate", engine_error: "errore del motore", output_truncated: "risposta interrotta" };
let periodo = "30", gravita = "warn";
const durata = ms => ms == null ? "–" : ms < 1000 ? `${ms} ms` : ms < 60000 ? `${(ms / 1000).toLocaleString("it-IT", { maximumFractionDigits: 1 })} s` : `${Math.floor(ms / 60000)} min ${Math.round(ms % 60000 / 1000)} s`;
const andamento = async () => {
  const [m, reg] = await Promise.all([api("/metrics?days=" + periodo), facoltativa(`/log?level=${gravita}&limit=50`)]);
  // I giorni delle misure sono in UTC.
  const giorni = Array.from({ length: m.days }, (_, i) => new Date(Date.now() - (m.days - 1 - i) * 864e5).toISOString().slice(0, 10)), max = Math.max(1, ...m.engines.flatMap(e => e.daily.map(d => d.calls)));
  const grafico = e => { const per = Object.fromEntries(e.daily.map(d => [d.date, d]));
    return h("figure.serie", null, h("figcaption", null, h("b", null, nomeMotore(e.engine)), h("span.small.soft", null, quanti(e.calls, "chiamata", "chiamate"))),
      h("div.giorni", { role: "img", "aria-label": `${nomeMotore(e.engine)}: ${quanti(e.calls, "chiamata", "chiamate")} in ${m.days} giorni` }, giorni.map(g => { const d = per[g], c = d?.calls || 0, data = new Date(g + "T12:00").toLocaleDateString("it-IT", { day: "numeric", month: "short" });
        return h("span", { title: `${data}: ${quanti(c, "chiamata", "chiamate")}${d?.failed ? `, ${num(d.failed)} non riuscite` : ""}${d?.duration_p50_ms != null ? `, durata tipica ${durata(d.duration_p50_ms)}` : ""}` }, h("i", { style: `height:${100 * c / max}%` })); }))); };
  const errori = e => Object.entries(e.errors).sort((a, b) => b[1] - a[1]).map(([k, n]) => `${num(n)} ${ESITI[k] || k}`).join(", ");
  const elenco = h("div");
  const registro = l => elenco.replaceChildren(l.length ? tabella([["Quando"], ["Livello"], ["Che cosa"], ["Riferimento"]], l.map(x => h("tr", null, h("td", { style: "white-space:nowrap" }, quando(x.time)), h("td", null, tag({ INFO: "Informazione", WARN: "Avviso", ERROR: "Errore" }[x.level] || x.level, x.level === "ERROR" ? "ko" : "")), h("td", null, x.event, x.code ? h("div.small.soft", null, ESITI[x.code] || x.code) : null),
    h("td.small", null, x.engine ? nomeMotore(x.engine) + " " : "", x.exchange && !x.code ? h("button.small", { onclick: () => scambio(x.exchange) }, "Apri scambio") : x.job || (x.engine ? "" : x.component) || "")))) : vuoto(gravita === "info" ? "Registro vuoto." : "Nessun avviso."));
  if (reg) registro(reg.items);
  main.replaceChildren(...[testata("Andamento", "Tempi ed errori delle chiamate fatte dall'harness. Il lavoro importato dalle CLI non entra nei tempi.", h("select", { "aria-label": "Periodo", onchange: e => { periodo = e.target.value; prova(andamento)(); } }, Object.entries(GIORNI).map(([k, t]) => h("option", { value: k, selected: k === periodo }, t)))),
    m.exhausted.map(x => h("div.nota", null, h("b", null, nomeMotore(x.engine)), `: quota esaurita. ${ORIGINI[x.state_source] || "Torna"} ${quando(x.reset_at)}.`)),
    m.jobs.queued + m.jobs.running ? h("div.nota", null, `${quanti(m.jobs.running, "lavoro in corso", "lavori in corso")}, ${num(m.jobs.queued)} in coda. `, h("a", { href: "#/lavori" }, "Apri i lavori")) : null,
    m.engines.length ? [tabella([["Motore"], ["Chiamate", 1], ["Non riuscite"], ["Durata tipica", 1], ["Una su 20 supera", 1], ["Primo testo", 1], ["In coda", 1], ["Token/s", 1]], m.engines.map(e => h("tr", null, h("td", { style: "white-space:nowrap" }, nomeMotore(e.engine)), h("td.n", null, num(e.calls)), h("td", null, e.failed ? errori(e) : "Nessuna"), h("td.n", null, durata(e.duration_ms?.p50)), h("td.n", null, durata(e.duration_ms?.p95)), h("td.n", null, durata(e.first_text_ms?.p50)), h("td.n", null, durata(e.queued_ms?.p50)),
      h("td.n", { title: e.estimated_calls ? `Token stimati in ${quanti(e.estimated_calls, "chiamata", "chiamate")}` : "" }, e.tokens_per_second == null ? "–" : (e.estimated_calls ? "~" : "") + num(Math.round(e.tokens_per_second)))))),
      h("h2", null, "Chiamate al giorno"), h("p.small.soft", null, `Stessa scala per tutti, massimo ${num(max)} in un giorno.`), h("div.multipli", null, m.engines.map(grafico))] : vuoto("Nessuna chiamata in questo periodo. Le misure partono dalla versione 0.6."),
    reg ? [h("div.testa", { style: "margin-top:28px;align-items:center" }, h("h2", { style: "margin:0" }, "Registro"), h("select", { "aria-label": "Livello del registro", onchange: prova(async e => { gravita = e.target.value; registro((await api(`/log?level=${gravita}&limit=50`)).items); }) }, Object.entries(GRAVITA).map(([k, t]) => h("option", { value: k, selected: k === gravita }, t)))), elenco] : null].flat().filter(Boolean));
};

/* ---------- Progetti ---------- */
const progettiV = async () => {
  await base();
  const modulo = p => finestra(p ? "Modifica progetto" : "Nuovo progetto", h("div", null, h("label", null, "Nome", h("input", { id: "pn", value: p?.name || "", required: true })), h("label", null, "Uso del cloud", h("select", { id: "pc" }, opzioni(CLOUD, p?.cloud || "ask"))), h("label", null, "Motore predefinito", h("select", { id: "pe" }, h("option", { value: "" }, "Scelta automatica"), S.engines.map(e => h("option", { value: e.id, selected: e.id === p?.default_engine }, e.name))))),
    p ? "Salva" : "Crea progetto", () => api(p ? "/projects/" + p.id : "/projects", { method: p ? "PATCH" : "POST", json: { name: $("#pn").value, cloud: $("#pc").value, default_engine: $("#pe").value } })).then(ok => ok && prova(progettiV)());
  main.replaceChildren(testata("Progetti", "Ogni progetto decide cosa può uscire dal Mac.", h("button.main", { onclick: () => modulo() }, "Nuovo progetto")),
    tabella([["Nome"], ["Cloud"], ["Motore"], [""]], S.projects.map(p => h("tr", null, h("td", null, p.name, p.archived ? h("span.soft", null, " (archiviato)") : null), h("td", null, tag(CLOUD[p.cloud], p.cloud === "deny" ? "g" : "")), h("td", null, p.default_engine ? nomeMotore(p.default_engine) : "Automatico"), h("td", null, h("button", { onclick: () => modulo(p) }, "Modifica"))))));
};

/* ---------- Curatore ---------- */
const curatore = async () => {
  const [r, el] = await Promise.all([api("/curator/candidates"), facoltativa("/curator/purge")]), l = r.items || r, scelti = new Set(), casella = {};
  // Chi usa un dato va scartato con lui; togliere una scelta toglie anche ciò che ne dipende.
  const usi = Object.fromEntries(l.map(c => [c.id, c.used_by || []]));
  const segna = (id, si) => { if (scelti.has(id) === si || !casella[id]) return; si ? scelti.add(id) : scelti.delete(id); casella[id].checked = si; (si ? usi[id] : l.filter(c => usi[c.id].includes(id)).map(c => c.id)).forEach(x => segna(x, si)); b.disabled = !scelti.size; };
  const b = h("button.danger", { disabled: true, onclick: prova(async () => {
    const x = l.filter(c => scelti.has(c.id));
    if (await finestra("Scartare gli elementi scelti?", h("p", null, `${x.length} elementi, ${byte(x.reduce((a, c) => a + c.bytes, 0))}. Spariscono da memoria e ricerca.`), "Scarta", () => api("/curator/discard", { json: { ids: [...scelti] } }), "danger")) curatore(); }) }, "Scarta scelti");
  main.replaceChildren(...[testata("Curatore", "Candidati allo scarto. Ciò che serve a un dato conservato non si può togliere.", b),
    l.length ? tabella([[""], ["Contenuto"], ["Livello"], ["Motivo"], ["Usato da", 1], ["Spazio", 1]], l.map(c => h("tr", null, h("td", null, casella[c.id] = h("input", { type: "checkbox", disabled: !c.deletable, "aria-label": "Scegli " + c.preview, onchange: e => segna(c.id, e.target.checked) })), h("td", null, c.preview), h("td", null, tag(LIVELLI[c.level] || c.level, "b")), h("td", null, c.reason), h("td.n", null, (c.used_by || []).length), h("td.n", null, byte(c.bytes))))) : vuoto("Niente da scartare."),
    el && h("h2", null, "Eliminazione definitiva"),
    el && h("p.soft", null, el.ids.length ? `${quanti(el.ids.length, "elemento scartato", "elementi scartati")} da più di ${el.days} giorni. Eliminandoli si liberano ${byte(el.bytes)}.` : `Nessun elemento scartato da più di ${el.days} giorni. Fino ad allora si può tornare indietro da Storia e backup.`),
    el?.ids.length ? h("button.danger", { onclick: prova(async () => {
      if (await finestra("Eliminare per sempre?", h("p", null, `${quanti(el.ids.length, "elemento", "elementi")}. Non si torna indietro, neanche ripristinando una revisione. I backup già fatti ne conservano una copia.`), "Elimina", async () => { const x = await api("/curator/purge", { json: { days: el.days, ids: el.ids } }); toast(x.warning || "Eliminati"); }, "danger")) curatore(); }) }, "Elimina per sempre") : null].filter(Boolean));
};

/* ---------- Storia ---------- */
const storia = async () => {
  const [rv, tx, bk] = (await Promise.all([api("/revisions"), api("/transactions"), facoltativa("/backups")])).map(x => x?.items || x);
  main.replaceChildren(testata("Storia e backup", "Tornare indietro crea una nuova revisione: non si perde nulla.", bk && h("button.main", { onclick: prova(async e => { e.target.disabled = true; try { await api("/backups", { method: "POST" }); toast("Backup creato"); } finally { storia(); } }) }, "Crea backup")),
    h("h2", null, "Revisioni"), tabella([["Revisione", 1], ["Quando"], ["Descrizione"], [""]], rv.map((r, i) => h("tr", null, h("td.n", null, r.revision), h("td", null, quando(r.created_at)), h("td", null, r.restored_from ? `Ripristino della ${r.restored_from}` : TIPI_REV[r.kind] || r.kind), h("td", null, i ? h("button", { onclick: prova(async () => { if (await finestra(`Tornare alla revisione ${r.revision}?`, h("p", null, "Memoria e file torneranno com'erano. Potrai annullare."), "Ripristina", () => api(`/revisions/${r.revision}/restore`, { method: "POST" }))) { await base(); storia(); } }) }, "Ripristina") : "Attuale")))),
    h("h2", null, "Backup"), !bk ? h("p.soft", null, "I backup non sono disponibili con questo accesso.") : bk.length ? tabella([["Creato"], ["Dimensione", 1], ["Ultima prova"], [""]], bk.map(b => h("tr", null, h("td", null, quando(b.created_at)), h("td.n", null, byte(b.bytes)), h("td", null, b.verified_at ? quando(b.verified_at) + (b.verify_ok ? ", riuscita" : ", fallita") : "Mai provato"), h("td", null, h("button", { onclick: prova(async e => { e.target.disabled = true; e.target.textContent = "Prova in corso…"; try { await api(`/backups/${b.id}/verify`, { method: "POST" }); } finally { storia(); } }) }, "Prova il ripristino"))))) : h("p.soft", null, "Nessun backup."),
    h("h2", null, "Transazioni"), tabella([["Inizio"], ["Stato"], ["Descrizione"], ["ID"]], tx.map(t => h("tr", null, h("td", null, quando(t.started_at)), h("td", null, stato(t.status)), h("td", null, t.summary || t.error), h("td.small", null, t.id)))));
};

const VISTE = { componi, memoria, categorie, proposte, file, lavori, motori, andamento, progetti: progettiV, curatore, storia };
const naviga = prova(async () => {
  const v = location.hash.slice(2) || "componi"; clearTimeout(polling); chiudi();
  document.querySelectorAll("#nav a").forEach(a => a.getAttribute("href") === "#/" + (["categorie", "proposte"].includes(v) ? "memoria" : v) ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current"));
  $("#nav a[aria-current]")?.scrollIntoView({ block: "nearest", inline: "center" });
  const usc = $("#uscita"); await (VISTE[v] || componi)(); main.scrollTop = 0; if (v === "componi" && usc) $("#uscita").replaceWith(usc);
});
const avvia = prova(async () => { await base(); addEventListener("hashchange", naviga); await naviga(); });
addEventListener("storage", aggiornaSessione);
/* ---------- Avvio ---------- */
// Vale anche per un collegamento aperto in una scheda già carica.
const daCodice = () => {
  const m = location.hash.match(/^#token=(.+)$/); if (!m) return false;
  history.replaceState(null, "", "/"); entra(decodeURIComponent(m[1])).catch(e => { if (!credenziale) accesso(); toast(e.message); }); return true;
};
addEventListener("hashchange", e => { if (daCodice()) e.stopImmediatePropagation(); });
if (!daCodice()) avvia();
}

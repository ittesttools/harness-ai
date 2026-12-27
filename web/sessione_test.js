// DOM e rete simulati: le attese sono risolte a mano, senza timer né browser.
class Node {
  constructor() { this.classList = { add() {}, remove() {} }; this.childNodes = []; }
  addEventListener(k, v) { this[k] = v; }
  setAttribute(k, v) { this[k] = v; }
  append(...n) { this.childNodes.push(...n); }
  replaceChildren(...n) { this.childNodes = n; }
  get firstChild() { return this.childNodes[0]; }
  showModal() { this.open = true; }
  close(v) { this.open = false; this.returnValue = v; this.onclose?.(); }
}
const elementi = {}, document = { body: new Node(), querySelector: k => elementi[k] ??= new Node(), createElement: () => new Node() };
const localStorage = { valore: "A", titolare: "uno", campo: k => k === "harness_holder" ? "titolare" : "valore", getItem(k) { return this[this.campo(k)]; }, removeItem(k) { this[this.campo(k)] = null; }, setItem(k, v) { this[this.campo(k)] = v; } };
class AbortController {
  signal = { throwIfAborted() { if (this.aborted) throw Error("annullata"); } };
  abort() { this.signal.aborted = true; }
}
const addEventListener = () => {}, removeEventListener = () => {}, clearTimeout = () => {}, setTimeout = () => {};
const rispostaHTTP = (status, corpo) => ({ status, ok: status < 400, json: async () => corpo });
let chiavi = 0;
const crypto = { randomUUID: () => String(++chiavi) };
let rete;
const fetch = (...args) => rete(...args);
function verifica(ok, msg) { if (!ok) throw Error(msg); }
class TextDecoderStream {}
async function avvio() {
  for (const persa of [false, true]) {
    const post = [];
    rete = async (_, opt) => {
      post.push(opt.headers["Idempotency-Key"]);
      return rispostaHTTP(202, post.length === 1 || persa ? null : { run_id: "corsa" });
    };
    const esito = await conConsenso("/pipelines", { steps: [] }).catch(e => e.message);
    verifica(post.length === 2 && post[0] && post[0] === post[1], "ripetizione POST");
    verifica(persa ? /esito ignoto/i.test(esito) : esito.run_id === "corsa", "esito POST");
  }
}
async function dialoghi() {
  let risolvi;
  const invia = () => dlg.firstChild.submit({ preventDefault() {} });
  const salvataggio = finestra("Salva", "", "Salva", () => new Promise(ok => risolvi = ok));
  const pending = invia();
  dlg.close(""); verifica(!await salvataggio, "salvataggio annullato");
  const consenso = finestra("Inviare al cloud?", "", "Invia");
  risolvi(); await pending;
  verifica(dlg.open, "il salvataggio ha confermato il cloud");
  await invia(); verifica(await consenso, "conferma esplicita");

}
async function cambioUtente() {
  let risolvi, inviaEvento, pronto, segnale, ricevuto = false;
  const inLettura = new Promise(ok => pronto = ok);
  rete = async (_, opt) => {
    segnale = opt.signal;
    const lettore = { read: () => new Promise(ok => { inviaEvento = ok; pronto(); }) };
    return { ok: true, body: { pipeThrough: () => ({ getReader: () => lettore }) } };
  };
  const lettura = eventi("prima", () => ricevuto = true);
  await inLettura;
  bozza.prompt = "privato"; bozza.passi = [{ prompt: "altro" }]; S.catene = [{}]; corsa = "prima";
  uscita.append("risposta"); detail.append("dati"); F.q = "segreto";
  rete = () => new Promise(ok => risolvi = ok);
  const vecchia = api("/status").catch(() => null);
  rete = async () => rispostaHTTP(401);
  await api("/status").catch(() => {});
  verifica(!S.catene.length && !corsa && !F.q && !uscita.firstChild && !detail.firstChild, "dati rimasti dopo il 401");
  verifica(bozza.prompt === "privato" && bozza.passi.length, "bozza persa con la sessione scaduta");
  rete = async () => rispostaHTTP(200, { session: "A2", holder: "uno" });
  await entra("x"); verifica(bozza.prompt === "privato", "bozza persa al rientro dello stesso titolare");
  localStorage.titolare = "due"; localStorage.valore = "B"; rete = () => new Promise(() => {}); aggiornaSessione();
  verifica(!bozza.prompt && !bozza.passi.length, "bozza passata a un altro titolare");
  inviaEvento({ value: 'event: RUN_FINISHED\ndata: {}\n\n' }); await lettura;
  verifica(segnale.aborted && !ricevuto, "lettore della sessione precedente ancora attivo");
  risolvi(rispostaHTTP(401)); await vecchia;
  verifica(localStorage.valore === "B", "il vecchio 401 ha chiuso la nuova sessione");
}
// Con "harness open" un'altra scheda riceve la sessione nuova: qui non cambia nulla.
async function stessoUtente() {
  localStorage.titolare = "uno"; localStorage.valore = "C"; azzera();
  bozza.prompt = "lungo"; corsa = "in corso";
  const inviate = [];
  rete = async (_, opt) => {
    inviate.push(opt.headers.Authorization);
    if (inviate.length > 1) return rispostaHTTP(200, {});
    localStorage.valore = "D"; return rispostaHTTP(401);
  };
  await api("/status");
  verifica(inviate.join() === "Bearer C,Bearer D", "richiesta non ripetuta con la sessione nuova");
  verifica(localStorage.valore === "D" && bozza.prompt === "lungo" && corsa === "in corso", "scheda azzerata per lo stesso titolare");
}
async function senzaSessione() {
  localStorage.valore = null; azzera(); main.replaceChildren();
  rete = async () => rispostaHTTP(401);
  await api("/status").catch(() => {});
  verifica(main.firstChild, "modulo di accesso assente");
}
const sorgente = readFile("app.js");
const prove = [dialoghi, cambioUtente, stessoUtente, senzaSessione, avvio];
eval(sorgente.slice(0, sorgente.indexOf("/* ---------- Avvio")) + prove.map(fn => fn.toString()).join("\n") + `
  (async () => {
    for (const fn of [dialoghi, cambioUtente, stessoUtente, senzaSessione, avvio]) {
      try { await fn(); } catch (e) { print(fn.name, e, e.stack); }
    }
    print("fatto");
  })();
}`);

# Ambiente AI unificato: schema generale

Ogni interazione combina quattro scelte: **interfaccia (④)**, **scopo (②)**, **tipo di dati (③)** e **fonte AI (①)**. Tutte passano da un unico **orchestratore**, che sceglie il motore, prende chiavi ed estensioni e registra lo scambio. Sotto, sette **servizi condivisi** (A–G) conservano tutto ciò che più elementi usano, protetti da uno strato di **operazioni**: così ogni risultato resta ritrovabile e riusabile in una combinazione diversa. Ogni dato ha un **livello di memoria** che decide quanto vive, e ogni operazione è una **transazione**, con commit o rollback. Un **contratto comune**, una busta in JSON Schema, fissa il formato di ogni scambio e viaggia sugli standard esistenti (MCP, A2A, AG-UI, Open Responses, OpenTelemetry, C2PA).

## Vista d'insieme

```mermaid
flowchart LR
    I["④ Interfacce<br/>App · GUI web · CLI · Voce · IDE · Agenti AI"]
    O["Orchestratore<br/>Router · Contesto · Strumenti · Adattatori · Registratore"]
    F["① Fonti AI<br/>Motori locali · Provider remoti"]
    S[("Strato condiviso A–G<br/>+ Operazioni")]
    I <-->|richiesta / risposta| O
    O <-->|invoca il motore| F
    O <-->|legge / scrive| S
```

---

## ④ Interfacce

Da dove parte la richiesta.

- App desktop / mobile
- GUI web
- CLI / terminale
- Voce
- IDE / ambiente di sviluppo
- Agenti AI (via A2A o MCP)

## Orchestratore: gateway unico

**Parametri scelti a ogni richiesta**

- **② Scopo**: creazione · modifica · trasformazione · analisi · ricerca · traduzione
- **③ Tipo di dati**: testo · immagini · video · audio · codice · dati strutturati

**Componenti**

| Componente | Cosa fa |
|---|---|
| Router | sceglie il motore dal catalogo in D e applica le policy di G |
| Contesto | recupera dalla memoria A ciò che serve alla richiesta |
| Strumenti | carica skill, plugin, MCP e agenti A2A dal registro D |
| Adattatori | un'unica API verso tutti i motori; chiavi da C, lavori lunghi via E |
| Registratore transazionale | scrive in A, B ed F con commit o rollback |

## ① Fonti AI

**Motori locali**

- Testo e codice (es. Ollama, vLLM)
- Immagini e video (es. ComfyUI)
- Audio e voce (es. Whisper)

**Provider remoti**

- LLM cloud (Anthropic, OpenAI, Google…)
- Immagini e video via API
- Voce e musica via API

---

## Strato condiviso: A–G

| Servizio | Contenuto |
|---|---|
| **A · Memoria e provenienza** | Ogni scambio: richiesta, risposta, modello, parametri, file usati. Indice semantico per riusarlo; grafo di provenienza: quale file deriva da cosa. |
| **B · Archivio file** | Un solo spazio versionato per testi, immagini, audio, video e codice; ogni file ha un ID citato dalla memoria. |
| **C · Cassaforte segreti** | Chiavi API e token dei provider. Li legge solo l'orchestratore, al momento della chiamata: le interfacce non li vedono mai. |
| **D · Registro estensioni e modelli** | Skill, plugin, server MCP, agenti A2A, prompt, template e catalogo dei modelli: capacità, costi, licenze, locale o cloud. |
| **E · Coda lavori** | Job lunghi (video, audio, batch) con stato, ripetizioni e notifiche; assegna la GPU locale un lavoro alla volta. |
| **F · Osservabilità** | Log, metriche, costi ed errori di ogni chiamata, da orchestratore, motori e interfacce. |
| **G · Identità e policy** | Utenti e permessi limitati per agenti e interfacce; regole su cosa può andare al cloud; tetti di spesa per provider. |

**Operazioni** · backup, versioni e prove di ripristino di tutti i servizi A–G.

---

## Livelli di memoria in A e B: cosa tenere e cosa buttare

Durata crescente →  un dato sale di livello solo se lo promuovi tu o lo fa una regola.

```mermaid
flowchart LR
    S1["Step"] -->|promuovi| S2["Operazione"] -->|promuovi| S3["Progetto"] -->|promuovi| S4["Lungo termine"]
```

| Livello | Cosa contiene | Destino di default |
|---|---|---|
| Step | prompt intermedi, tentativi, file temporanei | si butta a fine step |
| Operazione | contesto e bozze di un lavoro in più step | si butta dopo il commit |
| Progetto | personaggi, ambientazioni, decisioni, versioni approvate | si tiene in A e B fino all'archivio del progetto |
| Lungo termine | stile, preferenze, asset riusabili tra progetti | si tiene in A e B, con revisione periodica |

**Curatore: decidi tu cosa tenere** · regole automatiche (scadenza, tag, livello) più una revisione periodica con la lista dei candidati allo scarto: anteprima, spazio occupato, chi li usa. Ciò che compare nella provenienza di un dato tenuto non si può buttare.

---

## Transazioni: ogni operazione riesce tutta o non lascia traccia

```mermaid
flowchart LR
    A["1 · Inizio<br/>ID transazione e snapshot<br/>delle versioni di A e B"] --> B["2 · Step 1…n<br/>scrivono solo nell'area di lavoro"]
    B --> C{"Tutti riusciti?"}
    C -->|sì| D["3a · Commit<br/>A, B ed F aggiornati insieme"]
    C -->|no| E["3b · Rollback<br/>A e B restano allo snapshot"]
    D -->|se serve, più tardi| R["4 · Ripristino<br/>versione precedente di A e B"]
```

1. **Inizio** · ID transazione e snapshot delle versioni di A e B.
2. **Step 1…n** · scrivono solo nell'area di lavoro (livelli step e operazione), mai in A e B.
3. **Tutti riusciti?**
   - sì → **3a · Commit**: A, B ed F aggiornati insieme, con nuove versioni.
   - no → **3b · Rollback**: si scarta l'area di lavoro; A e B restano allo snapshot.
4. **Ripristino** · si torna a una versione precedente di A e B, anche giorni dopo.

**Effetti non annullabili** (costi API, pubblicazioni, messaggi inviati): partono solo dopo il commit, e ognuno è registrato con la sua azione di compensazione.

---

## Contratto comune dello scambio: la busta e gli standard che la trasportano

**Il principio** · MCP, A2A e gli altri standard sono binari: ognuno copre un tratto. Nessuno descrive per intero uno scambio, quindi la busta la definisci tu, in JSON Schema con versione. Ogni adattatore la traduce nel protocollo del suo tratto, e l'ID transazione viaggia ovunque.

**La busta** · un record per ogni scambio, salvato in A

- **Identità**: ID scambio, ID transazione, trace, versione dello schema
- **Contesto**: interfaccia, autore o agente, progetto, livello di memoria
- **Intento**: scopo, tipo di dati in ingresso e in uscita
- **Esecuzione**: motore e modello, parametri, seed, estensioni usate (da D)
- **Dati**: riferimenti ai file in B, mai i file stessi
- **Esito**: stato, costi, errori, credenziali di contenuto dei file prodotti

### Tratto per tratto

| Tratto | Standard | Cosa porta della busta | Maturità (dic 2026) |
|---|---|---|---|
| Interfacce ↔ orchestratore | AG-UI (+ A2UI per i componenti) | streaming, chiamate a strumenti, richieste di approvazione | Diffuso, open source |
| Agenti esterni ↔ orchestratore | A2A v1.0 | task, stato, artefatti, Agent Card con le capacità | Stabile da marzo 2026 |
| Orchestratore ↔ strumenti e dati | MCP 2026-07-28 | chiamate a strumenti; ID transazione come handle esplicito | Stabile, senza stato |
| Orchestratore ↔ LLM | Open Responses | messaggi, strumenti, streaming, stati dell'esecuzione | In AAIF da ottobre 2026 |
| Orchestratore ↔ immagini, video, audio | Nessuno standard comune | adattatori su misura (es. API di ComfyUI) | ⚠️ Lacuna: da coprire a mano |
| Estensioni in D | Agent Skills, registro MCP, Agent Card | cosa è disponibile e in quale versione | Skills in AAIF da ottobre 2026 |
| Osservabilità in F | OpenTelemetry GenAI | trace = ID transazione; modello, token, costi, strumenti | ⚠️ In sviluppo: nomi ancora mobili |
| Eventi e coda in E | CloudEvents 1.0 | involucro degli eventi: job avviato, finito, fallito | Maturo |
| Provenienza dei file in B | C2PA (+ W3C PROV per il grafo) | chi ha generato il file, con quale modello, quanto intervento umano | C2PA 2.3, guida AI luglio 2026 |
| Schema della busta | JSON Schema | la definizione versionata della busta stessa | Maturo |

### Alternative per la busta

| Opzione | A favore | Contro |
|---|---|---|
| **Consigliata · busta propria in JSON Schema** | copre tutto lo scambio, anche ciò che nessuno standard descrive | la mantieni tu, con le traduzioni verso ogni standard |
| OpenTelemetry GenAI come record | standard, molti strumenti la leggono già | nata per la telemetria, non per la memoria; ancora in sviluppo |
| Task e Message di A2A come record | ha già task, stati e artefatti | interfacce e motori non lo parlano |
| CloudEvents come record | maturo, indipendente dal trasporto | è solo l'involucro: il contenuto resta da definire |

Proposte emergenti da seguire, senza costruirci sopra: bozze IETF sperimentali per una busta tra agenti (Agent Envelope Exchange) e per l'osservabilità degli agenti.

---

## Esempio di riuso: ogni passo riprende da A e B il risultato del precedente

| # | Passo | Interfaccia | Scopo | Tipo di dati | Fonte |
|---|---|---|---|---|---|
| 1 | Idea di scena | Voce | creazione | audio → testo | motore locale |
| 2 | Soggetto | GUI web | modifica | testo | LLM remoto |
| 3 | Concept art | App | trasformazione | testo → immagine | motore locale |
| 4 | Animatic | Agente AI | creazione | immagini → video | provider remoto |

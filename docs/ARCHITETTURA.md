# Architettura e contratti

Modulo Go `harness`. Dipendenze ammesse: libreria standard, `modernc.org/sqlite`, `github.com/santhosh-tekuri/jsonschema/v6`, `maragu.dev/goqite`, `github.com/zalando/go-keyring`, `github.com/modelcontextprotocol/go-sdk`. I vettori usano `modernc.org/sqlite/vec`, già nel driver. Eseguibili esterni: `restic`, e `llama-server` se si attiva la ricerca per significato. Niente CGO. Commenti e messaggi all'utente in italiano, identificatori in inglese.

## Pacchetti
```
cmd/harness            CLI e avvio del server
internal/envelope      busta: tipi, schema JSON incorporato, validazione
internal/store         SQLite + blob; UNICO pacchetto che scrive su A, B, F
internal/txn           transazioni: workspace, commit, rollback, ripristino
internal/registry      D: motori, prompt, skill (config + tabella)
internal/policy        G: privacy, tetti, token delle interfacce
internal/secrets       C: interfaccia Vault; Portachiavi macOS o CLI esterna di una cassaforte; in memoria per i test
internal/adapter       interfaccia Engine; openai (HTTP), cli (codex, claude, agy), mock; isolamento con sandbox-exec o bwrap; immagini allegate
internal/journal       registro JSON con rotazione: mai testi di richieste, risposte o messaggi grezzi
internal/notice        avvisi sul computer, solo identificativi
internal/orchestrator  router, contesto, esecuzione, registrazione
internal/ingest        lettori delle sessioni di Codex, Claude Code e Antigravity (sola lettura)
internal/semantic      brani, servizio dei vettori avviato al bisogno, interfaccia Embedder
internal/queue         E
internal/curator       livelli, scadenze, candidati allo scarto
internal/backup        backup e prova di ripristino
internal/api           HTTP + SSE
internal/mcpserver     strumenti MCP, cliente dell'API HTTP: nessuna regola di accesso è duplicata
internal/skills        lettura e convalida delle skill (formato Agent Skills)
web/                   interfaccia incorporata in JavaScript senza dipendenze
```
Le dipendenze vanno solo verso il basso: api → orchestrator → (registry, policy, adapter, txn) → store → envelope.

## Cartella dati
`$HARNESS_DATA`, predefinita `~/Library/Application Support/harness`, permessi 0700:
`harness.db` (WAL, foreign_keys ON, busy_timeout), `blobs/ab/<sha256>`, `work/<txn_id>/`, `backups/`, `config.json`, `token` (0600).

## Busta v1.0 (`internal/envelope/schema/envelope-1.0.json`, additionalProperties false)
```
schema_version "1.0"
identity   { exchange_id, transaction_id, trace_id (32 hex), span_id (16 hex), parent_exchange_id? }
context    { interface: cli|web|desktop|mobile|voice|ide|agent, actor, project, memory_level: step|operation|project|longterm }
intent     { purpose: create|edit|transform|analyze|search|translate, input_types[], output_type }   tipi: text|image|video|audio|code|data
execution  { engine, provider, model, local bool, params{}, seed?, extensions[], routing_reason }
data       { inputs[], outputs[] }  ognuno { file_id, version, role, media_type }
outcome    { status: ok|error|cancelled, started_at, ended_at, usage{input_tokens,output_tokens,estimated bool}, cost{amount,currency,basis: subscription|api|local}, error?{code,message}, content_credentials[] }
```
ID ordinabili nel tempo (UUIDv7) con prefisso: `ex_ tx_ fl_ jb_ pr_`. Richiesta e risposta sono file in B con ruolo `prompt` e `response`: la busta contiene solo riferimenti.

## Transazioni
1. `Begin` crea ID, annota la revisione corrente, crea `work/<txn>`.
2. Gli step scrivono solo nel workspace. Nessuna riga in A o B.
3. `Commit`: prima i blob (file temporaneo, fsync, rename; idempotente), poi UNA transazione SQLite che inserisce buste, file, versioni, provenienza, eventi F e incrementa `revision`. Se il database fallisce, i blob orfani li raccoglie il GC.
4. `Rollback`: cancella il workspace; in F resta un evento con consumi ed errore.
5. All'avvio: le transazioni rimaste aperte da un processo morto diventano `rolled_back`.
6. Conflitto: se un file modificato ha una versione più nuova dello snapshot, `Commit` fallisce con `ErrConflict`.
7. `Restore(rev)`: nuova revisione con lo stato di `rev`; la storia non si cancella mai.
8. Effetti non annullabili (`effects`: tipo, payload, compensazione) partono solo dopo il commit, con stato pending|done|failed|compensated.

## Scritture nelle memorie
Scrive solo l'harness. Un agente può creare una proposta (`propose_memory`, ambito `run`) e l'utente la approva: un token con interfaccia `agent` non può decidere né classificare. Le CLI non sanno dell'harness: `internal/ingest` legge le loro sessioni e salva ogni turno concluso una sola volta (chiave: origine, sessione, turno); se il turno cambia, lo scambio nuovo sostituisce il precedente. Si importa solo da `ingest.folders`.

## Quote
Stato per motore `available|exhausted` con ora di ritorno e origine (`provider`, `estimate`, `local_limit`). Una scelta automatica salta il motore esaurito; quella esplicita risponde con `reset_at`. Un lavoro in coda aspetta senza consumare tentativi. La stima, se il fornitore non dice l'ora, cresce 15, 30, 60 minuti.

## Memoria A: indice
Tabella derivata, ricostruibile con `harness index --rebuild`, calcolata fuori dalla transazione e fusa con FTS5 (RRF, k=60). Il modello è identificato da un'impronta: se cambia, l'indice si rifà. Verso un servizio di vettori remoto non partono dati privati o di progetti senza cloud. Categorie: vettore della descrizione, soglia 0,40; ricordi simili 0,70 (misurate con Qwen3-Embedding 0.6B: con un altro modello vanno ritarate in `semantic`).

## Memoria B: file
Percorso logico `cartella/nome`, etichette e versioni immutabili: spostare, rinominare o ripristinare crea una versione. Un arco `generated` lega la versione allo scambio che l'ha scritta; `observed` dice che il file è cambiato durante quel turno ma la sessione non lo dichiara. Identità dei file delle CLI: progetto, cartella importata, percorso relativo.

## Livelli di memoria
step: scartato a fine step. operation: scartato dopo il commit. project e longterm: in A e B. Si sale solo con promozione esplicita o regola. Lo scarto nasconde e si può annullare con un ripristino; l'eliminazione definitiva (`Store.Purge`) toglie righe, testo e blob solo per ciò che è scartato da N giorni e non serve a dati tenuti, e non tocca i backup. Lo scarto non è mai ammesso se il dato compare nella provenienza di un dato tenuto; lo scarto effettivo richiede sempre l'elenco di ID mostrato in anteprima.

## Engine
```go
type Engine interface {
  ID() string
  Health(ctx) Health                          // senza consumare quota
  Generate(ctx, Request, emit func(Delta)) (Result, error)
}
```
Il ctx annullato termina l'intero gruppo di processi della CLI figlia. L'ambiente passato ai figli è una lista ammessa, non quello del padre. Il prompt passa da stdin quando la CLI lo permette, mai attraverso una shell. Output limitato (8 MiB). Directory di lavoro vuota.

## Router
Ordine: motore chiesto esplicitamente → regole di policy (che possono solo escludere) → regola per scopo e tipo → predefinito locale. Predefiniti: codice → codex; revisione di codice → claude; ricerca → gemini; testi lunghi e tutto il resto → qwen. La ripiegata su un altro motore avviene solo se consentita dal progetto e mai da locale a cloud. `routing_reason` spiega la scelta.

## Policy
Progetto: `cloud: allow|ask|deny` (predefinito ask), con `ask` serve `allow_cloud: true` nella richiesta. Un file con etichetta `private` non va mai al cloud, nemmeno se arriva dal contesto. Tetti per motore: chiamate e token al giorno, importo al mese. Si controllano PRIMA della chiamata, con prenotazione per evitare corse.

## API HTTP (prefisso /api/v1, JSON, errori `{error:{code,message}}`)
Accesso: sempre `Authorization: Bearer`, con il token principale (file `token`), un token limitato o una sessione. Niente cookie: valgono per tutte le porte di 127.0.0.1. `harness open` chiede `POST /session/code` (codice di 60 s, usabile una volta), il browser lo scambia con `POST /session` → `{session, expires_at}` (12 ore di inattività, massimo 50), `DELETE /session` esce.
Ambiti dei token: read, run, cloud, curate, admin, con progetti facoltativi. Un dato con un'origine, anche indiretta, in un progetto non visibile risulta inesistente (404) e non compare in elenchi, ricerca e conteggi.
Consenso: senza `allow_cloud` una corsa verso il cloud risponde 403 `cloud_consent_required` con `error.engine`; il cliente ripete con `cloud_engine: "<quel motore>"`, che non vale per eventuali ripieghi. Con l'API OpenAI serve l'ambito `cloud`, o l'intestazione `X-Harness-Allow-Cloud: true` per il token principale.
Controllo di Host e Origin contro il DNS rebinding.
```
GET  /status                      {version, revision, data_dir, counts, disk_bytes}   (revision e disk_bytes solo a chi vede tutto l'archivio)
GET  /engines                     [{id,name,provider,model,local,capabilities[],health{state,detail},usage_today{calls,input_tokens,output_tokens},limits,state,reset_at?,state_source?}]   (state available|exhausted, state_source provider|estimate|local_limit)
POST /engines/{id}/reset          ambito admin: azzera la quota esaurita → {engine,state}; i tetti locali si calcolano e non si azzerano
GET  /projects · POST /projects   {id,name,cloud,default_engine?,archived}   PATCH /projects/{id}
POST /runs                        {project,prompt,purpose,output_type,engine?,file_ids[],memory_level,allow_cloud,cloud_engine?,use_context,background,skills[]}  → 202 {run_id} oppure {job_id}
POST /exchanges/{id}/rerun        {engine?,purpose?,output_type?,project?,skills?,allow_cloud?,cloud_engine?,background?}
POST /exchanges/{id}/continue     {prompt,file_ids?,allow_cloud?,cloud_engine?} → 202 {run_id}; stesso motore e progetto, nuovi input e provenienza del turno precedente
POST /pipelines                   {project,memory_level,allow_cloud,cloud_engines[],steps[2..6]{prompt,purpose,output_type,engine?,file_ids[],use_context,skills[]}} → 202 {run_id}; evento CUSTOM pipeline_step {index,count}; consenso chiesto un motore alla volta prima di partire
GET /chains, PUT|DELETE /chains/{nome}   catene salvate {steps[]}; scrittura solo admin, invisibili ai token limitati
GET  /skills                      {items:[{name,description,sha256,error?}]}
GET  /runs/{id}/events            SSE AG-UI: RUN_STARTED, STEP_STARTED, TEXT_MESSAGE_START/CONTENT/END, STEP_FINISHED, CUSTOM(routing|envelope), RUN_FINISHED, RUN_ERROR. Riprende con Last-Event-ID
POST /runs/{id}/cancel
GET  /exchanges?project&q&engine&level&category&mode&limit&cursor   {items:[{envelope,excerpt_prompt,excerpt_response,category?,category_chosen?,kind?}],next_cursor,mode?,fallback?}   mode auto|words|meaning
GET  /exchanges/{id}
GET  /memory/graph?level&project&offset   {nodes[],edges[],next_offset?}; level project|longterm, selected distingue i nodi dell'ambito dai riferimenti
GET|POST /categories {name,project?,description} · DELETE /categories/{nome}?project · POST /exchanges/{id}/classify {category|auto,kind}
GET|POST /proposals · POST /proposals/{id}/accept {replaces?,level?} · POST /proposals/{id}/reject
GET  /files?project&q&folder&label&type&text&mode&all · POST /files (multipart) · GET /files/{id} · PATCH /files/{id} {folder,name,labels[]}
GET  /files/{id}/content?version · /versions?version · /diff?from&to · /provenance?version {nodes[],edges[]} · POST /files/{id}/restore {version}
POST /promote                     {kind:exchange|file,id,level}
GET  /curator/candidates          [{kind,id,preview,bytes,level,reason,used_by[],deletable}]   POST /curator/discard {ids[]}
GET  /curator/purge?days=30       {ids[],files,exchanges,bytes,days}   POST /curator/purge {days,ids[]} (409 se l'elenco è cambiato; ambito admin su tutti i progetti)
GET  /transactions · GET /revisions · POST /revisions/{n}/restore
GET  /jobs · POST /jobs/{id}/cancel · POST /jobs/{id}/retry
GET  /metrics?days                code, errori, attese e durate per motore · GET /log?level&limit&before
GET  /usage?days                  {daily:[{date,engine,calls,input_tokens,output_tokens,errors}],totals}
GET  /backups · POST /backups · POST /backups/{id}/verify
```
I file scaricati escono con `X-Content-Type-Options: nosniff` e `Content-Disposition: attachment`, salvo immagini e testo semplice.

API compatibile OpenAI: `GET /v1/models`, `POST /v1/chat/completions` (anche in streaming).

## Coda
goqite su SQLite. Corsie `locale` e `cloud`; una sola generazione locale alla volta in tutto il programma. Il lavoro si chiude nello stesso commit dello scambio, quindi un arresto improvviso non lo ripete. Tre tentativi, annullamento conservato.

## Backup
restic, password nel Portachiavi. La copia contiene un'istantanea coerente del database, i blob e `manifest.json`; i token vi sono revocati. `verify` ripristina davvero in una cartella temporanea e controlla ogni file.

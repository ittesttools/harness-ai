# Guida rapida di Harness

Un solo programma che invia le richieste a Qwen (locale), Codex, Claude Code e Gemini, e conserva tutto in un archivio unico sul computer. Per compilarlo vedi il [README](../README.md).

## Avvio
```bash
./bin/harness doctor
```
```bash
./bin/harness open
```
`doctor` controlla archivio e motori. `open` avvia il server locale, se serve, e apre l'interfaccia nel browser. L'indirizzo è `http://127.0.0.1:7788` e risponde solo a questo Mac.

Per avere sempre il server attivo c'è `./bin/harness launchd print`: stampa la configurazione di avvio automatico, senza installarla.

## Uso dal terminale
| Cosa vuoi fare | Comando |
|---|---|
| Fare una domanda (Qwen, se non scegli altro) | `./bin/harness run "testo"` |
| Scegliere il motore | `./bin/harness run --engine claude "testo"` |
| Allegare un file | `./bin/harness files add percorso`, poi `run --file ID "testo"` |
| Chiedere di un'immagine (Codex o Claude Code) | come sopra, con un file PNG, JPEG, WebP o GIF fino a 10 MB |
| Usare la memoria del progetto | `./bin/harness run --context "testo"` |
| Ripetere con un altro motore | `./bin/harness rerun ID --engine gemini` |
| Cercare | `./bin/harness search "domanda o parole"` |
| Vedere uno scambio | `./bin/harness show ID` |
| Vedere i consumi | `./bin/harness usage` |
| Tornare indietro | `./bin/harness revisions`, poi `restore NUMERO` |

Con `--json` ogni comando stampa dati per script.

## Che cosa esce dal Mac
Ogni progetto ha una regola: **Consentito**, **Chiedi prima** (predefinita) o **Solo locale**. Con "Chiedi prima" l'harness chiede conferma, oppure si usa `--allow-cloud`. Un file segnato `--private` non va mai a un motore cloud.

Codex, Claude Code e Gemini partono in una gabbia di macOS che nasconde la cartella utente, tranne i file che servono al loro accesso. I dischi esterni restano leggibili.

Senza scelta esplicita il router usa: codice → Codex, revisione di codice → Claude Code, ricerca → Gemini, tutto il resto → Qwen. I motori cloud usano gli abbonamenti già attivi.

## Attivare le funzioni della 0.6
Importazione dal terminale e ricerca per significato sono spente finché non le attivi in `config.json`, nella cartella dati (se il file non c'è, crealo):
```json
{
  "ingest": {"enabled": true, "folders": {"/Users/nome/progetti": ""}},
  "semantic": {
    "server": "/percorso/di/llama-server",
    "model": "/percorso/di/Qwen3-Embedding-0.6B-Q8_0.gguf",
    "query_prefix": "Instruct: Data una domanda, trova i testi che la riguardano\nQuery:"
  }
}
```
Un esempio completo, con le regole per quando Qwen è spento, è in [esempi/config.json](esempi/config.json). Sostituisci i percorsi con i tuoi.

Poi riavvia il server: `kill $(lsof -tiTCP:7788 -sTCP:LISTEN)` lo ferma, `./bin/harness open` lo riaccende con la versione nuova. `folders` elenca le cartelle da cui importare, con l'ID del progetto di destinazione; se è vuoto, l'harness usa un progetto con il nome della cartella. Il modello della ricerca occupa tra 1 e 1,7 GB di RAM solo mentre serve, poi si spegne da solo.

Per vedere che cosa verrebbe importato, senza scrivere nulla:
```bash
./bin/harness ingest --dry-run
```

## Lavoro fatto dal terminale
Con l'importazione attiva, ciò che chiedi a Codex, Claude Code e Antigravity da qualunque terminale, Herdr compreso, entra in memoria con la risposta. Il server controlla ogni 30 secondi, `./bin/harness ingest` lo fa subito. Ogni richiesta entra una volta sola. Le CLI non scrivono nell'archivio: è l'harness che legge le loro sessioni.

## Memoria: ricerca, categorie, ricordi
- **Ricerca.** «Significato e parole» trova uno scambio anche se usi parole diverse. «Frase esatta» cerca il testo così com'è.
- **Categorie.** Da Memoria, **Categorie**: scrivi un nome e una descrizione di una o due frasi, e gli scambi si assegnano da soli. Se correggi a mano, vale la tua scelta. Senza la ricerca per significato si assegnano solo a mano.
- **Tipo.** Ogni scambio si può segnare come decisione, fatto, istruzione o risultato.
- **Proposte.** Un agente può proporre un ricordo ma non salvarlo: compare in **Da approvare**. Se somiglia a uno già presente puoi sostituirlo. Un agente che può usare il tuo terminale può però lanciare `harness proposals accept` al posto tuo.

Dal terminale: `categories`, `classify ID NOME`, `proposals`, `search --category NOME`.

### Grafo delle memorie

Sotto i menu, **Grafo delle memorie** collega gli scambi della memoria A alle versioni dei file in B. Scegli **Progetto** e il progetto da consultare, oppure **Globale · lungo termine** per vedere gli elementi promossi. I nodi con bordo tratteggiato sono riferimenti di provenienza fuori dalla selezione corrente. Seleziona un nodo per aprire lo scambio o la versione del file.

### Nuova chat e messaggi successivi

In **Componi**, **Nuova chat** apre una bozza senza collegarla alla conversazione precedente. Da una risposta salvata o dai dettagli di uno scambio, **Continua con …** apre un nuovo messaggio nello stesso progetto e con lo stesso motore. Harness usa dalla propria memoria estratti degli ultimi quattro turni, con gli stessi controlli su dati privati e consenso al cloud. Il nuovo scambio si conserva a livello di progetto. Per ripetere la richiesta originale con una combinazione diversa, usa **Rilancia** nei dettagli.

## File
La pagina File mostra cartelle, etichette e, per ogni versione, chi l'ha fatta e con quale richiesta. Da lì si confrontano due versioni, si torna a una precedente, si sposta o si rinomina: ogni cambiamento è una versione nuova e la storia resta. «Nel contenuto» cerca dentro i file di testo fino a 1 MB.

I file creati o modificati dalle CLI entrano da soli quando se ne importano le richieste. «Forse Codex» vuol dire che il file è cambiato mentre Codex lavorava, ma la sua sessione non lo dichiara. Restano fuori i file ignorati da git, quelli nascosti e quelli oltre 32 MB. **Un file con password non ignorato da git entra nell'archivio**: tienilo fuori dalle cartelle importate o aggiungilo a `.gitignore`.

Dal terminale: `files`, `files search TESTO`, `files versions ID`, `files diff ID V1 V2`, `files restore ID V`, `files move ID CARTELLA/NOME`.

## Quando un servizio esaurisce la quota
Il motore risulta «Quota esaurita» con l'ora di ritorno. Le richieste automatiche passano a un altro motore se il progetto lo consente, i lavori in coda aspettano e ripartono da soli. Se il servizio torna prima: **Riprova ora** nella pagina Motori, oppure `./bin/harness engines reset NOME`.

## Scegliere i motori
Senza altre indicazioni le richieste generiche vanno a Qwen e, se è spento, falliscono. Per usare un altro motore al suo posto aggiungi in `config.json` le regole di scelta: vince la prima che corrisponde e, al suo interno, il primo motore disponibile e con quota.
```json
{"routes": [
  {"purpose": "search", "engines": ["gemini"]},
  {"output_type": "code", "engines": ["codex", "claude"]},
  {"engines": ["qwen", "claude", "codex"]}
]}
```
Il consenso al cloud resta quello del progetto. Ogni scambio registra quale regola ha deciso e quali motori ha saltato.

Un altro modello si aggiunge in `engines`, per esempio un secondo server locale: `"engines": {"piccolo": {"type": "openai", "name": "Modello piccolo", "url": "http://127.0.0.1:8081"}}`. È locale solo se l'indirizzo è di questo computer (`127.0.0.1`); gli altri sono cloud, richiedono `https`, il `model` e un segreto salvato con `harness secrets set NOME`.

## Segreti in una cassaforte esterna
Di norma i segreti (password dei backup, chiavi dei motori aggiunti) stanno nel Portachiavi. Per tenerli in Bitwarden Secrets Manager, 1Password o altro, l'harness lancia la loro CLI:
```json
{"vault": {
  "type": "command",
  "get": ["bws", "secret", "get", "{ref}"],
  "field": "value",
  "refs": {"backup": "ID-DEL-SEGRETO"},
  "env": {"BWS_ACCESS_TOKEN": "keychain:bws"}
}}
```
Il token di accesso si salva nel Portachiavi con `harness secrets set bws`. L'harness legge soltanto: i segreti si creano e si cambiano nella cassaforte. Se hai già dei backup, prima esporta la password con `backup export-key` e metti là la stessa. `harness doctor` dice se la cassaforte risponde. Con `bws` vero non è ancora stato provato.

## Andamento, registro e avvisi
La pagina Andamento mostra per ogni motore chiamate, errori, durata tipica, tempo al primo testo e token al secondo, più il registro degli ultimi avvisi. Dal terminale: `./bin/harness stats --days 7` e `./bin/harness log --level warn`. Il registro sta in `logs/harness.log` nella cartella dati e non contiene mai testi, risposte o segreti.

Il server avvisa sul Mac quando un lavoro finisce, un servizio esaurisce la quota o torna, un motore fallisce tre volte di fila, o l'importazione si ferma. In `config.json` si scelgono gli eventi: `"notifications": ["quota", "recovered", "failing"]`. I nomi sono `job`, `quota`, `recovered`, `failing`, `stalled`; `false` li spegne tutti.

## Catene di motori
Nella pagina Componi, **Fai continuare un altro motore** aggiunge un passo che riceve la risposta del precedente: per esempio Qwen scrive e Claude Code rivede. Fino a 6 passi. Il consenso per ogni motore cloud si chiede prima di partire e, se un passo fallisce, non si salva nulla.
Una catena che usi spesso si conserva con **Salva catena** e si riapre da **Catene salvate**. Dove scrivi `{testo}` va, ogni volta, l'argomento del momento.

Dal terminale:
```bash
./bin/harness pipeline save "scrivi e rivedi" docs/esempi/scrivi-e-rivedi.json
```
```bash
./bin/harness pipeline run "scrivi e rivedi" "perché i backup vanno provati" --allow-cloud
```
`pipeline list`, `show` e `rm` elencano, mostrano ed eliminano le catene salvate.

## Skill
Una skill è una cartella con un file `SKILL.md`: istruzioni riusabili da anteporre a una richiesta. Nessuno script contenuto nella cartella viene eseguito.
`./bin/harness skills add CARTELLA` la aggiunge, `./bin/harness run --skill NOME "testo"` la usa. Nella pagina Componi compare un menu quando ce n'è almeno una.

## Scartare ed eliminare
Il curatore propone che cosa togliere. Un dato **scartato** sparisce da memoria e ricerca ma si recupera da Storia e backup. Dopo 30 giorni si può **eliminare per sempre**, sempre dopo aver visto l'elenco. I backup già fatti ne conservano una copia.

## Backup
```bash
./bin/harness backup create
```
```bash
./bin/harness backup list
```
`backup verify ID` ripristina davvero la copia in una cartella temporanea e ne controlla ogni file. `backup restore ID CARTELLA` ricompone la copia in una cartella nuova, senza toccare quella in uso: per usarla si avvia harness con `HARNESS_DATA` impostato su quella cartella. La password è nel Portachiavi. **Senza quella password il backup non si legge**: salvane una copia con `backup export-key`. Se `backup.repo` non è impostato le copie stanno nella cartella dati, e una cartella ripristinata comincia un elenco nuovo. Su un altro Mac, o se il Portachiavi la perde, si reinserisce con `pbpaste | ./bin/harness backup import-key`. I lavori che erano in coda nella copia risultano annullati: vanno rilanciati a mano.

## Collegare altri programmi
`tokens add NOME --scope read,run` crea un accesso limitato; il valore compare una sola volta. L'ambito `cloud` va dato apposta.

- Programmi compatibili con OpenAI: indirizzo `http://127.0.0.1:7788/v1`, il token come chiave, modello `auto`, `qwen`, `codex`, `claude` o `gemini`.
- Agenti MCP: `harness mcp`, con il token nella variabile `HARNESS_TOKEN`. Usa un token creato apposta, non quello principale: con quello principale ogni invio al cloud sarebbe già autorizzato.

## Dove sono i dati
`~/Library/Application Support/harness`, oppure la cartella indicata in `HARNESS_DATA`. Limiti giornalieri, notifiche e percorso dei backup si impostano nel suo `config.json`.

Quando qualcosa non va: [PROBLEMI.md](PROBLEMI.md) elenca i messaggi e che cosa fare.

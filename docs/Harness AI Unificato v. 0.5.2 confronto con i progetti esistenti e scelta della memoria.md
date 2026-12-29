# Harness AI uinificato: <br/>confronto con i progetti simili e scelta della memoria

27 dic 2026 · @It Test Tools

**Le memorie A e B restano nell’harness, unico punto che le scrive. Ad A va aggiunto l’indice per significato con sqlite-vec; Hindsight e Oxen sono i migliori progetti esterni da affiancare.** Omnigent è il progetto più vicino al nostro e più avanti su telefono, app e agenti che agiscono.

Delle memorie elencate da SkynetLab, due su cinque non sono davvero aperte e le altre richiedono un modello per ogni ricordo. Nessun progetto è stato installato o provato: il confronto si basa su documentazione e repository.

## Memorie A e B a gestione centrale

Nello schema scrive solo il registratore dell’orchestratore. Interfacce, motori e agenti leggono e chiedono, ma non scrivono. Questo requisito esclude ai-memory, in cui gli agenti scrivono direttamente.

|                                               |                                       |                                                             |
| --------------------------------------------- | ------------------------------------- | ----------------------------------------------------------- |
| Che cosa chiede lo schema                     | Oggi nell’harness                     | Che cosa manca                                              |
| A: ogni scambio con modello, parametri e file | Presente                              | Le conversazioni fatte direttamente in Herdr non vi entrano |
| A: grafo di provenienza                       | Presente                              | Nulla di essenziale                                         |
| A: indice semantico                           | **Assente**: si cerca solo per parole | Ricerca per significato                                     |
| B: archivio unico con versioni e ID           | Presente                              | Anteprime e ricerca dentro immagini, audio e video          |
| A e B confermate o annullate insieme          | Presente                              | Nulla di essenziale                                         |

### Candidati per A

|                                                        |                         |                                                |                                          |            |                                                                |
| ------------------------------------------------------ | ----------------------- | ---------------------------------------------- | ---------------------------------------- | ---------- | -------------------------------------------------------------- |
| Progetto                                               | Vettori                 | Grafo                                          | Scrittura centrale                       | Licenza    | Giudizio                                                       |
| [sqlite-vec](https://github.com/asg017/sqlite-vec)     | Sì                      | No, resta il nostro                            | Sì, nella stessa transazione di A e B    | Apache-2.0 | **Prima scelta**                                               |
| [Hindsight](https://github.com/hindsightai/hindsight)  | Sì                      | Sì: entità, tempo, cause                       | Sì, se gli agenti non ricevono l’accesso | MIT        | **Migliore prodotto completo**, da provare come secondo strato |
| [Cognee](https://github.com/topoteretes/cognee)        | Sì                      | Sì                                             | Sì, alla stessa condizione               | Apache-2.0 | Riserva: estrae il grafo anche senza un modello grande         |
| [Graphiti](https://github.com/getzep/graphiti)         | Sì                      | Sì, con date di validità                       | Sì, è una libreria                       | Apache-2.0 | Il grafo più rigoroso, ma il servizio attorno va costruito     |
| [ai-memory](https://github.com/akitaonrails/ai-memory) | Sì, insieme alle parole | Collegamenti tra pagine, non un grafo di fatti | **No**                                   | MIT        | Escluso                                                        |

sqlite-vec è già nel componente database che usiamo. In una prova con 20.000 vettori casuali la ricerca ha richiesto circa 35 ms, e l’annullamento ha tolto insieme scambio e vettore. La qualità dei risultati in italiano non è stata misurata.

Hindsight [unisce i doppioni, registra come cambia un fatto e conserva le prove](https://hindsight.ai/oss/developer/observations). Richiede Python, un database Postgres incorporato, circa 2 GB di memoria e un modello che estrae i fatti. Le sue conclusioni sarebbero una copia derivata, ricostruibile da A.

### Candidati per B

|                                                     |                                  |                                                                       |                                                                                    |                                                          |
| --------------------------------------------------- | -------------------------------- | --------------------------------------------------------------------- | ---------------------------------------------------------------------------------- | -------------------------------------------------------- |
| Progetto                                            | Adatto a immagini, audio e video | Area di lavoro e conferma                                             | Licenza                                                                            | Giudizio                                                 |
| Archivio dell’harness                               | Sì, qualsiasi file               | Sì, insieme ad A                                                      | Nostro                                                                             | **Si tiene**                                             |
| [Oxen](https://github.com/Oxen-AI/Oxen)             | Sì, nato per questo              | [Sì](https://docs.oxen.ai/examples/data/workspaces), ma separata da A | Apache-2.0                                                                         | **Migliore alternativa**, se i file diventano moltissimi |
| [SeaweedFS](https://github.com/seaweedfs/seaweedfs) | Sì                               | Versioni per singolo file                                             | Apache-2.0                                                                         | Buon magazzino per grandi volumi, su più macchine        |
| [DVC](https://github.com/treeverse/dvc)             | Sì                               | Tramite Git                                                           | Apache-2.0                                                                         | Pensato per esperimenti di apprendimento automatico      |
| [lakeFS](https://github.com/treeverse/lakeFS)       | Sì                               | Sì, molto vicino allo schema                                          | [Business Source License](https://github.com/treeverse/lakeFS/blob/master/LICENSE) | Escluso: non è open source                               |

Nessuno dei progetti esaminati conferma insieme memoria e file. Due prodotti separati richiederebbero un meccanismo per riallinearli dopo un errore.

### Come diventa centrale anche per gli agenti

1. Gli agenti ricevono strumenti di ricerca e uno strumento per **proporre** un ricordo.
2. L’harness controlla origine, privacy, doppioni e contraddizioni.
3. Il registratore scrive in A e B, oppure mette la proposta in attesa della tua decisione.
4. Gli indici si aggiornano da A e si possono sempre ricostruire.

I passi 1 e 2 sono da scrivere, salvo i controlli di privacy già presenti. Restano fuori i file che un agente salva per conto proprio, come le note private di Claude Code: vanno spenti o importati.

## Progetti simili a Omnigent

Omnigent e CAO sono i due più vicini al nostro harness. Gli altri quattro servono soprattutto a far lavorare in parallelo più agenti che scrivono codice, ognuno nella propria copia del progetto.

|                                                                             |                                                                         |                                     |                                         |                                     |                                                                                                                                            |                                                |
| --------------------------------------------------------------------------- | ----------------------------------------------------------------------- | ----------------------------------- | --------------------------------------- | ----------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------- |
| Progetto                                                                    | Che cos’è                                                               | Antigravity                         | Modello locale come Qwen                | Mac e telefono                      | Memoria condivisa                                                                                                                          | Licenza, ultima versione, stelle               |
| **Il nostro harness**                                                       | Registro transazionale di richieste, file e memoria, con quattro motori | Sì                                  | Sì, motore principale                   | Pagina web sul Mac; niente telefono | Sì, con origine di ogni ricordo e ritorno indietro                                                                                         | Uso personale, 0.5.2                           |
| [Omnigent](https://github.com/omnigent-ai/omnigent)                         | Regia di agenti con regole e tetti di spesa                             | Sì                                  | Sì, con un indirizzo compatibile OpenAI | App Mac, web e telefono             | [Sì, da attivare](https://github.com/omnigent-ai/omnigent/blob/main/docs/MEMORY.md); la ricerca richiede un servizio aggiuntivo            | Apache-2.0, 0.27.0 del 23/12/2026, 11.951      |
| [CAO](https://github.com/awslabs/cli-agent-orchestrator) (AWS Labs)         | Supervisore che assegna lavori ad altri agenti in tmux                  | Sì                                  | Solo tramite un agente che lo supporti  | Pagina web locale                   | [Sì, in file Markdown](https://github.com/awslabs/cli-agent-orchestrator/blob/main/docs/memory.md), con ricerca e registro delle modifiche | Apache-2.0, 2.7.0 del 25/12/2026, 2.047        |
| [Orca](https://github.com/stablyai/orca)                                    | App per agenti di programmazione in parallelo                           | Sì                                  | Sì, secondo la ricerca                  | App Mac e telefono                  | Solo per i suoi bot                                                                                                                        | MIT, 1.4.324 del 27/12/2026, 216.124           |
| [Paradev](https://github.com/ParadevAI/Paradev) (ex Superset)               | App per agenti di programmazione in parallelo                           | Gemini CLI; altre CLI si aggiungono | Solo tramite un agente che lo supporti  | App Mac; telefono a pagamento       | Non trovata                                                                                                                                | MIT, 2.0.25 del 27/12/2026, 17.732             |
| [Agent Orchestrator](https://github.com/OrchestratorInc/agent-orchestrator) | Agenti che portano il codice fino alla pull request                     | Sì, secondo la ricerca              | Con un adattatore, secondo la ricerca   | App Mac e telefono                  | Non trovata                                                                                                                                | Apache-2.0, 0.16.3-rc.1 del 27/12/2026, 16.226 |
| [Emdash](https://github.com/generalaction/emdash)                           | App per agenti di programmazione in parallelo                           | Gemini CLI, secondo la ricerca      | Sì, secondo la ricerca                  | App Mac                             | Non trovata                                                                                                                                | Apache-2.0, 1.2.28 del 27/12/2026, 6.411       |
| [Claude Squad](https://github.com/smtg-ai/claude-squad)                     | Più agenti affiancati nel terminale                                     | Gemini CLI, secondo la ricerca      | Tramite Aider                           | Solo terminale                      | No                                                                                                                                         | AGPL-3.0, 1.0.20 del 20/08/2026, 9.026         |

Tutti riusano gli abbonamenti già attivi attraverso le CLI ufficiali.

### Dove il nostro è più avanti

- **Consenso prima del cloud.** Ogni progetto è privato, da confermare o libero, e un contenuto privato non parte. Omnigent ha regole di approvazione e un [filtro sui dati personali](https://github.com/omnigent-ai/omnigent/blob/main/docs/POLICIES.md), ma non ho trovato una classificazione per progetto. Codex aveva trovato casi rari in cui la 0.5.1 non rispettava il blocco: sono corretti nella 0.5.2.
- **Origine e ritorno indietro.** Richiesta, risposta, file e ricordi entrano insieme nel registro e si annullano insieme. Gli altri si affidano a Git, che copre solo il codice.
- **Backup verificato ed eliminazione definitiva.** Non li ho trovati in nessuno degli altri.

### Dove siamo più indietro

- **Telefono e app Mac.** Omnigent, Orca e Agent Orchestrator le hanno già.
- **Agenti che agiscono.** I nostri motori rispondono in sola lettura. Gli altri modificano file, lanciano comandi e aprono pull request.
- **Maturità.** Il nostro ha pochi giorni e un solo utente. Omnigent si dichiara ancora alpha, ma ha un gruppo di sviluppo e rilasci settimanali.

### Che cosa conviene fare

Conviene tenere l’harness come registro e memoria, senza rifare ciò che gli altri fanno già bene. Per comandare gli agenti dal telefono, la strada più breve è provare Omnigent accanto all’harness, collegato via MCP. Il collegamento è plausibile ma non è stato provato.

## Memorie open source

Questa tabella confronta le memorie elencate con ai-memory. La scelta per A e B è nella sezione precedente.

|                                                                  |                       |                                                  |                                 |                                    |                                                  |                                                            |
| ---------------------------------------------------------------- | --------------------- | ------------------------------------------------ | ------------------------------- | ---------------------------------- | ------------------------------------------------ | ---------------------------------------------------------- |
| Progetto                                                         | Nell’elenco SkynetLab | Davvero open source                              | Che cosa richiede sul Mac       | Serve un modello per ricordare     | Origine e cronologia                             | Giudizio                                                   |
| [ai-memory](https://github.com/akitaonrails/ai-memory) 3.8.3     | No                    | Sì, MIT                                          | Un solo programma               | No                                 | Sì, pagine Markdown in Git con versioni          | Escluso: gli agenti vi scrivono direttamente               |
| [Graphiti](https://github.com/getzep/graphiti) 1.0.1             | Sì                    | Sì, Apache-2.0                                   | Python e un database a grafo    | Sì, con risposte in formato rigido | Sì, ogni fatto ha origine e date di validità     | Seconda scelta                                             |
| [Mem0](https://github.com/mem0ai/mem0) 2.2.1                     | Sì                    | Sì, Apache-2.0; alcune funzioni solo a pagamento | Python e un archivio di vettori | Sì                                 | Cronologia sì, origine debole secondo la ricerca | Non conviene                                               |
| [Letta](https://github.com/letta-ai/letta)                       | Sì                    | Sì, Apache-2.0                                   | Node                            | Sì                                 | Sì, file in Git                                  | È un altro gestore di agenti, non una memoria da collegare |
| [Supermemory](https://supermemory.ai/docs/self-hosting/overview) | Sì                    | **No**: il server locale è chiuso                | Un solo programma               | Sì                                 | Non verificata                                   | Escluso come Cortex                                        |
| [Zep](https://github.com/getzep/zep)                             | Sì                    | No: il servizio è chiuso, resta aperto Graphiti  | Solo cloud                      | Sì                                 | Sì                                               | Escluso come Cortex                                        |

NOTA: La documentazione del progetto Supermemory dice  che il server locale non è OSS e che è gratuito fino a 10.000 documenti.

### Perché non Graphiti o Mem0

- **Occupano Qwen.** Ogni ricordo passa da un modello che ne estrae i fatti. Qwen elabora una richiesta alla volta, quindi la memoria rallenterebbe il lavoro vero. Usare un motore cloud significherebbe spedirgli tutti i ricordi.
- **Aggiungono servizi da tenere accesi.** Graphiti [richiede un database a grafo](https://github.com/getzep/graphiti#installation) e segnala che i modelli senza risposte strutturate possono sbagliare l’inserimento.
- **Interpretano.** Conservano fatti ricavati da un modello, mentre l’harness conserva il testo originale.

Graphiti diventa interessante se un giorno servirà chiedere «che cosa era vero a marzo».

### Sei funzioni di ai-memory

ai-memory 3.8.3 copre bene la cronologia e la condivisione tra i programmi sul Mac. Non ha un filtro che rifiuta i doppioni di significato, né conflitti con stato aperto o risolto.

|                                |              |                                                                                                                                                                                                                              |                                                                                                                                                                                           |
| ------------------------------ | ------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Funzione                       | Esito        | Come funziona                                                                                                                                                                                                                | Che cosa manca                                                                                                                                                                            |
| Filtro in scrittura            | **Quasi no** | Lo stesso testo sulla stessa pagina non crea una nuova versione. Per una pagina nuova [segnala fino a tre pagine simili](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/ARCHITECTURE.md), ma dopo averla salvata | Il rifiuto dei ricordi ridondanti. Si può aggiungere con un [controllo esterno](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/admission-webhooks.md) che blocca la scrittura |
| Fatti che cambiano             | **In parte** | La versione nuova sostituisce la vecchia, che resta consultabile [a una certa data](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/temporal.md)                                                                  | La data è quella di registrazione, non quella in cui il fatto era vero. È l’agente a dover aggiornare la pagina giusta                                                                    |
| Conflitti visibili             | **In parte** | Una pagina può [dichiarare di contraddirne un’altra](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/typed-edges.md); il rapporto la segnala finché non si corregge                                               | Uno stato aperto o risolto, e chi ha deciso. La ricerca automatica delle contraddizioni richiede un modello ed è spenta                                                                   |
| Consolidamento in background   | **Sì**       | Unisce le note vecchie e simili quando il Mac è inattivo; [gli originali restano recuperabili](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/ARCHITECTURE.md)                                                   | La fusione va accesa. Con un modello configurato parte invece da sola una revisione oraria che approva le proprie modifiche                                                               |
| Fonti citate                   | **In parte** | Ogni risultato indica la pagina; la risposta generata da ai-memory viene bloccata se cita una fonte inesistente                                                                                                              | Codex, Claude e Gemini non sono obbligati a citare                                                                                                                                        |
| Stessa memoria per tutte le AI | **In parte** | Funziona con Codex, Claude Code e Antigravity, anche con cattura automatica                                                                                                                                                  | Le app web e il modello locale richiedono altro lavoro, descritto sotto                                                                                                                   |

|                                 |                   |                    |                                                                                                                                                                                                         |
| ------------------------------- | ----------------- | ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Programma                       | Legge e scrive    | Cattura automatica | Che cosa serve                                                                                                                                                                                          |
| Codex, Claude Code, Antigravity | Sì                | Sì                 | [Collegamento locale](https://github.com/akitaonrails/ai-memory/blob/v3.8.3/docs/support-matrix.md)                                                                                                     |
| App Claude sul Mac, chat        | Sì                | No                 | Collegamento locale                                                                                                                                                                                     |
| Claude sul web                  | Possibile         | No                 | Indirizzo pubblico HTTPS; [un connettore anche nel piano gratuito](https://support.claude.com/en/articles/11175166-getting-started-with-custom-connectors-using-remote-mcp)                             |
| ChatGPT sul web                 | Possibile         | No                 | Indirizzo pubblico o tunnel OpenAI; la [guida ufficiale](https://help.openai.com/en/articles/12584461-developer-mode-and-full-mcp-connectors-in-chatgpt-beta) indica i piani Business ed Enterprise/Edu |
| Gemini sul web                  | Non dall’Italia   | No                 | Per ora la funzione è [solo negli Stati Uniti e in inglese](https://support.google.com/gemini/answer/17209137?hl=en)                                                                                    |
| Qwen locale                     | Tramite l’harness | Tramite l’harness  | Il modulo da scrivere: Qwen da solo non si collega a una memoria                                                                                                                                        |

L’accesso con login per le app web è [già scritto ma previsto per la 3.9.0](https://github.com/akitaonrails/ai-memory/issues/2950), non ancora pubblicata.

## Fonti e punti non verificati

Le tre ricerche sono di Gemini in Antigravity. Licenze, versioni, date e stelle sono state ricontrollate su GitHub il 27/12/2026, con i documenti collegati nelle sezioni.

Le celle con «secondo la ricerca» vengono da Gemini e non sono state ricontrollate. «Non trovata» significa assente nella presentazione del progetto, non che la funzione manchi con certezza.

Tre risultati di Gemini sono stati corretti:

- **Letta** non richiede più Docker e Postgres: quel server è stato [ritirato](https://github.com/letta-ai/letta).
- **ai-memory** non si può scrivere dalla sua interfaccia web, solo via MCP.
- **Omnigent** ha la memoria condivisa, ma [spenta finché non la si attiva](https://github.com/omnigent-ai/omnigent/blob/main/docs/MEMORY.md).

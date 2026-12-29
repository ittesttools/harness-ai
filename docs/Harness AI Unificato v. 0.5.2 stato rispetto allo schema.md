# Harness: stato rispetto allo schema

27 dic 2026 · @It Test Tools

L’harness 0.5.2 copre il percorso del testo e del codice, dalla richiesta al salvataggio. Mancano la ricerca per significato, gli strumenti esterni e tutti i media. Il quadro viene dalla lettura del codice, non dai soli documenti.

«Previsto» significa scritto nel piano o già proposto, ma non realizzato. «Fuori» significa assente sia dal codice sia dal piano, oppure escluso di proposito.

## Orchestratore

|                                |                                                                                                                         |                                                                              |                                                                                     |
| ------------------------------ | ----------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| Blocco                         | Già presente                                                                                                            | Previsto                                                                     | Fuori                                                                               |
| **Scopo**                      | Creazione, modifica, trasformazione, analisi, ricerca, traduzione                                                       | –                                                                            | Lo scopo guida la scelta del motore solo per ricerca e codice                       |
| **Tipo di dati**               | Testo, codice, dati strutturati                                                                                         | –                                                                            | Immagini, video e audio come richiesta o risposta                                   |
| **Router**                     | Regole per scopo, tipo e progetto; motivo della scelta registrato; ripiego solo se autorizzato; mai dal locale al cloud | –                                                                            | Scelta in base a costi e capacità del catalogo; scelta del modello dentro un motore |
| **Contesto**                   | File allegati, scambio precedente, ricerca per parole nel progetto; fino a 8 frammenti                                  | Ricerca per significato                                                      | Memorie a lungo termine degli altri progetti                                        |
| **Strumenti**                  | Skill come istruzioni di testo; catene di 2–6 passi                                                                     | Uso di server MCP esterni                                                    | Plugin e agenti A2A                                                                 |
| **Adattatori**                 | Qwen, Codex, Claude Code, Gemini e un simulatore, con interfaccia unica                                                 | Esecuzione visibile in Herdr                                                 | Generatori di immagini, video e voce; motori con chiave API; Open Responses         |
| **Registratore transazionale** | Conferma, annullamento e ripristino di A e B; consumi registrati anche se la richiesta fallisce                         | Proposte di memoria dagli agenti, con controllo di doppioni e contraddizioni | Azioni esterne con compensazione: la base c’è, nessuna funzione la usa              |

## Strato condiviso A–G

|                               |                                                                                                              |                                         |                                                                                                                                             |
| ----------------------------- | ------------------------------------------------------------------------------------------------------------ | --------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| Servizio                      | Già presente                                                                                                 | Previsto                                | Fuori                                                                                                                                       |
| **A · Memoria e provenienza** | Scambi completi, ricerca per parole, grafo di provenienza, rilancio con un altro motore                      | Indice semantico; proposte dagli agenti | Registrazione del lavoro svolto direttamente nelle sessioni Herdr; seed e parametri scelti dall’utente                                      |
| **B · Archivio file**         | Qualsiasi file, con ID, versioni, etichette e nessun doppione                                                | –                                       | Anteprime e ricerca nel contenuto dei media; credenziali C2PA; altri file prodotti dai motori oltre alla risposta                           |
| **C · Cassaforte segreti**    | Portachiavi di macOS; valori mai mostrati né scritti nell’archivio                                           | –                                       | Chiavi dei provider lette dall’orchestratore: i motori usano l’accesso delle proprie CLI. Oggi l’harness vi legge solo la chiave dei backup |
| **D · Estensioni e modelli**  | Motori, prezzi e limiti dei modelli, licenza d’uso da compilare a mano, skill, catene salvate                | Server MCP esterni                      | Plugin, agenti A2A e un archivio di prompt; motori aggiungibili senza modificare il codice                                                  |
| **E · Coda lavori**           | Stato, ripetizioni, annullamento, ripresa dopo un arresto; un lavoro locale alla volta; notifiche da provare | –                                       | Lavori video e audio; eventi CloudEvents                                                                                                    |
| **F · Osservabilità**         | Chiamate, token, tempi, errori e costo stimato per motore                                                    | Esportazione OpenTelemetry              | Raccolta centrale dei log delle interfacce; avvisi automatici                                                                               |
| **G · Identità e policy**     | Accessi limitati per agente, progetto e azione; consenso al cloud; file privati; tetti per motore            | –                                       | Più utenti; riconoscimento automatico dei dati sensibili. Il tetto in denaro non incide sugli abbonamenti, che costano zero per chiamata    |
| **Operazioni**                | Backup cifrati, prova di ripristino, ritorno a una versione precedente                                       | –                                       | Backup e revisione del curatore a cadenza automatica                                                                                        |

Per i livelli di memoria ci sono la promozione manuale e i candidati allo scarto con anteprima. Mancano la promozione tramite regola e le regole per etichetta.

## Che cosa conviene decidere

L’archivio predefinito è vuoto: finora l’harness è stato provato solo su dati temporanei. L’ordine proposto porta prima nell’archivio il lavoro reale, poi amplia le funzioni.

1. **Completare A.** Indice semantico, memorie a lungo termine valide per tutti i progetti, proposte di memoria dagli agenti.
2. **Registrare il lavoro svolto in Herdr.** Senza questo passo la memoria centrale ignora la maggior parte dell’attività.
3. **Rendere automatici** i backup e la revisione del curatore.
4. **Collegare strumenti esterni** tramite MCP.
5. **Aprire ai media**, partendo dalle immagini. È il passo più grande: tocca adattatori, archivio file, coda e catalogo.

A2A, C2PA, CloudEvents e Open Responses possono restare fuori finché nessun programma collegato li usa.

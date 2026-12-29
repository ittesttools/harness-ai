# Harness AI

Un solo programma per usare insieme modelli locali e in abbonamento, con una memoria e un archivio di file comuni.

Harness invia ogni richiesta al motore adatto (un server locale compatibile con le API di OpenAI, Codex, Claude Code, Antigravity) e conserva richiesta, risposta, consumi e file prodotti. I motori non scrivono mai nell'archivio: lo fa soltanto harness, in un'unica transazione.

## Che cosa fa
- **Sceglie il motore** con regole configurabili. Salta quelli spenti o senza quota e riprende i lavori in coda quando la quota torna.
- **Ricorda.** Ricerca per parole e per significato, categorie, ricordi proposti dagli agenti e approvati da te.
- **Conserva i file** con cartelle, etichette, versioni, confronto, ripristino e provenienza.
- **Importa il lavoro fatto nel terminale** con Codex, Claude Code e Antigravity, dalle sole cartelle che indichi.
- **Chiede il consenso** prima di inviare dati al cloud, con regole per progetto e file privati che non escono mai.
- **Si controlla** da riga di comando, interfaccia web locale, API HTTP, API compatibile OpenAI e MCP.
- **Tiene traccia** di consumi, errori e tempi, con avvisi sul computer. I backup sono cifrati, tramite restic.

## Requisiti
- macOS. Su Linux compila, ma l'esecuzione non è ancora stata provata; Windows non è supportato.
- Go 1.27.5 o successivo per compilare. Non serve CGO.
- Almeno un motore: un server locale su `http://127.0.0.1:8080`, oppure `codex`, `claude` o `agy` già installati e con l'accesso fatto.
- Facoltativi: `restic` per i backup, `llama-server` con un modello di embedding per la ricerca per significato.

## Installazione
Dalla cartella del progetto:

```bash
go build -o bin/harness ./cmd/harness
```
```bash
./bin/harness doctor
```
```bash
./bin/harness open
```

`doctor` controlla archivio e motori. `open` avvia il server e apre l'interfaccia su `http://127.0.0.1:7788`, raggiungibile solo da questo computer.

## Primo uso
```bash
./bin/harness run --engine codex --allow-cloud "Spiega che cos'è un indice in SQLite"
```
```bash
./bin/harness search "indice SQLite"
```

Importazione dal terminale e ricerca per significato sono spente finché non le attivi in `config.json`: parti da [docs/esempi/config.json](docs/esempi/config.json).

**Attenzione:** nelle cartelle importate entrano anche i file con password, se git non li ignora. I dati restano sul computer, in `~/Library/Application Support/harness` o nella cartella indicata da `HARNESS_DATA`.

## Documentazione
| Documento | Contenuto |
|---|---|
| [Guida](docs/GUIDA.md) | Uso quotidiano, configurazione, backup, collegamento di altri programmi |
| [Problemi](docs/PROBLEMI.md) | Messaggi di errore e che cosa fare |
| [Architettura](docs/ARCHITETTURA.md) | Pacchetti, formato dei dati, API HTTP, transazioni |
| [Schema teorico](docs/Schema%20TEORICO%20CONCETTUALE%20ambiente%20AI%20unificato.md) · [PDF](docs/Schema%20TEORICO%20CONCETTUALE%20ambiente%20AI%20unificato.pdf) | Progetto concettuale dell’ambiente AI unificato |
| [Stato rispetto allo schema nella v. 0.5.2](docs/Harness%20AI%20Unificato%20v.%200.5.2%20stato%20rispetto%20allo%20schema.md) | Funzioni presenti, previste e fuori ambito nella v. 0.5.2 |
| [Confronto e scelta della memoria nella v. 0.5.2](docs/Harness%20AI%20Unificato%20v.%200.5.2%20confronto%20con%20i%20progetti%20esistenti%20e%20scelta%20della%20memoria.md) | Progetti affini e alternative per le memorie condivise |
| [Dipendenze](docs/DIPENDENZE.md) | Librerie usate e loro licenze |
| [Modifiche](CHANGELOG.md) | Novità per versione |

## Sviluppo
```bash
go vet ./... && go test ./...
```

I test usano motori e cassaforti finti e dati temporanei: non consumano quote. Quelli dei backup si saltano se manca `.toolchain/tools/restic`, quelli dell'interfaccia se manca `jsc` (presente in macOS).

## Limiti noti
- Audio, video e immagini generate non sono gestiti. Le immagini in ingresso funzionano con Codex, Claude Code e i server compatibili OpenAI che le accettano.
- La cassaforte esterna, per esempio Bitwarden Secrets Manager, è provata solo con una CLI finta.
- Un agente che può usare il tuo terminale può approvare ricordi al posto tuo.

## Licenza
[MIT](LICENSE). I nomi dei motori appartengono ai rispettivi proprietari; questo progetto non è affiliato né approvato da loro.

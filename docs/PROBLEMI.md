# Problemi di Harness

Guida breve per chi amministra il sistema. Ogni sezione: sintomo, causa, comando da usare.
Prima di tutto: `./bin/harness doctor` (archivio e motori) e `./bin/harness engines`.
I log del server stanno in `server.log` nella cartella dati (`~/Library/Application Support/harness`, o `HARNESS_DATA`).

## Server non attivo
- Sintomo: `il server non risponde`, oppure `il server non è partito: vedere …/server.log`, oppure `il server non risponde: vedere …/server.log`.
- Causa: nessun server in ascolto, oppure il processo è morto all'avvio.
- Fare: `./bin/harness doctor`, poi `./bin/harness open`. Per tenerlo sempre attivo: `./bin/harness launchd print`, salvare il plist in `~/Library/LaunchAgents/it.harness.server.plist`, poi `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/it.harness.server.plist`.

## Porta occupata
- Sintomo: `porta 7788 non disponibile: …`, oppure `un server è già attivo per questa cartella dati`.
- Causa: la porta è usata da un altro processo, o un server è già in ascolto sulla stessa cartella dati.
- Fare: se il server è già attivo non avviarne un altro, `./bin/harness open` si collega a quello in ascolto. Altrimenti usare un'altra porta: `./bin/harness open --port 7789`.

## Fermare o aggiornare il server
- Sintomo: `l'archivio va aggiornato, ma un server di una versione precedente è acceso: fermarlo e riprovare`.
- Causa: `open` lascia il server acceso anche a terminale chiuso.
- Fare: `kill $(lsof -ti tcp:7788 -sTCP:LISTEN)`, con la porta usata, poi `./bin/harness open`. Se è avviato da launchd: `launchctl bootout gui/$(id -u)/it.harness.server`.

## File token manomesso
- Sintomo: `il file token è troppo corto: eliminarlo, ne verrà creato uno nuovo`, `il file token è un collegamento: eliminarlo, ne verrà creato uno nuovo`, `il file token non è un file normale di questo utente: eliminarlo, ne verrà creato uno nuovo`.
- Causa: il file `token` della cartella dati è stato sostituito o è di un altro utente.
- Fare: eliminare quel file. Al prossimo avvio `./bin/harness open` ne crea uno nuovo.

## Motore non disponibile
- Sintomo: `Il motore non è disponibile.` (esito 4 dal terminale).
- Causa: il motore non è installato o non risponde.
- Fare: `./bin/harness doctor` per lo stato di ogni motore; poi rilanciare su un altro motore: `./bin/harness rerun ID --engine gemini`.

## Accesso al motore scaduto
- Sintomo: `Accesso al motore scaduto: accedi di nuovo dalla sua riga di comando.`
- Causa: l'accesso del motore cloud non è più valido.
- Fare: rifare l'accesso dalla riga di comando del motore, poi `./bin/harness rerun ID --engine claude`.

## Quota del motore esaurita
- Sintomo: `Quota del motore esaurita.`
- Causa: quota dell'abbonamento del motore finita. I lavori in coda ripartono da soli all'ora indicata.
- Fare: `./bin/harness usage --days 30` per i consumi, poi usare un altro motore: `./bin/harness rerun ID --engine codex`. Se l'ora è stimata e il motore è già tornato: `./bin/harness engines reset NOME`.

## Tetto di utilizzo raggiunto
- Sintomo: `Tetto di utilizzo del motore raggiunto.`
- Causa: limite giornaliero o mensile impostato nel `config.json`. Riparte alla mezzanotte UTC, o a inizio mese.
- Fare: `./bin/harness usage` per vedere i consumi di oggi; aspettare l'ora indicata, o alzare i limiti nel `config.json` e riavviare il server.
- `La richiesta supera da sola il tetto`: aspettare non serve. Accorciarla, oppure alzare il tetto o abbassare `output_tokens`.

## Consenso cloud richiesto
- Sintomo: `Serve il consenso per usare il cloud.` (codice `cloud_consent_required`).
- Causa: il progetto sta su "Chiedi prima" e nessuno ha confermato.
- Fare: `./bin/harness run --allow-cloud "testo"`, oppure cambiare regola: `./bin/harness projects set ID --cloud allow`. Per la coda: `./bin/harness jobs retry ID --allow-cloud`. Il consenso dato alla prima richiesta non vale per chi riprova.

## Cloud vietato o file privato
- Sintomo: `Il progetto non consente l'uso del cloud.`, `Un file privato non può essere inviato al cloud.`, `Il ripiego su un motore cloud è vietato.`, `Il motore scelto non è disponibile e il consenso non vale per il ripiego su un altro motore cloud.`
- Causa: regola del progetto, file segnato privato, ripiego vietato.
- Fare: usare un motore locale: `./bin/harness run --engine qwen "testo"`. Per il progetto: `./bin/harness projects set ID --cloud ask`. Per il file, solo se il contenuto può uscire: `./bin/harness files label ID --public`.

## Skill cambiata
- Sintomo: `Una skill dello scambio è cambiata o non c'è più: indicare di nuovo le skill da usare.`, oppure `Skill non utilizzabile.`
- Causa: la cartella della skill è stata modificata o rimossa.
- Fare: `./bin/harness skills` per lo stato (valida o non valida); riaggiungerla con `./bin/harness skills add CARTELLA`; poi `./bin/harness rerun ID --skill NOME`. Senza `--skill` si riprendono quelle di partenza, con `--skill=` nessuna.

## Backup o eliminazione già in corso
- Sintomo: `Un backup o un'eliminazione è già in corso: riprova tra poco.`, oppure `i backup sono in uso, o un'operazione interrotta li ha lasciati bloccati: riprovare tra mezz'ora`
- Causa: un'operazione di manutenzione sta lavorando sull'archivio.
- Fare: aspettare e riprovare; `./bin/harness backup list` per lo stato. All'avvio può comparire `Spazio non ancora recuperato dopo un'eliminazione:`: lo spazio torna libero al tentativo successivo.

## Password dei backup mancante
- Sintomo: `password del backup non leggibile dal Portachiavi`, `password non trovata: creare prima un backup`, `questa password non apre i backup`.
- Causa: la chiave `backup-password` è persa o il Portachiavi non risponde.
- Fare: con una copia esportata a portata di clipboard: `pbpaste | ./bin/harness backup import-key`. Per crearne una copia: `./bin/harness backup export-key` (mostra la password solo da terminale e chiede conferma). La chiave non si gestisce con `secrets`.

## Import-key rifiutato
- Sintomo: `nessun backup nel percorso configurato: controllare backup.repo in config.json`, `passare la password da una pipe, per esempio: pbpaste | harness backup import-key`.
- Causa: percorso delle copie sbagliato, o password letta dal terminale invece che da una pipe.
- Fare: controllare `backup.repo` nel `config.json`, poi rilanciare `pbpaste | ./bin/harness backup import-key`. Se compare `questa password non apre i backup`, la chiave è quella sbagliata.

## Chiave dei backup già presente
- Sintomo: `conservarne una copia prima di usare import-key --replace`.
- Causa: nel Portachiavi c'è già una password diversa per questa cartella dati. Può essere l'unica che apre altre copie, quindi non viene sostituita da sola.
- Fare: salvarla con `./bin/harness backup export-key`, poi `pbpaste | ./bin/harness backup import-key --replace`.

## Archivio danneggiato
- Sintomo: `archivio danneggiato: manca il contenuto …` durante un backup, oppure `L'archivio è danneggiato` nella pagina.
- Causa: un file della cartella `blobs` è sparito. Il backup si ferma per non creare una copia incompleta. Un file alterato invece non lo ferma: lo scopre `backup verify ID`.
- Fare: non eliminare nulla. Copiare a parte la cartella dati, poi `./bin/harness backup list` e `./bin/harness backup restore ID CARTELLA` con l'ultima copia che supera `./bin/harness backup verify ID`.

## Ripristino di un backup su un altro Mac
- Sintomo: `restic non trovato: indicare il percorso in config.json, campo backup.restic`, oppure `Copia ricomposta, ma la password dei backup non è passata alla cartella nuova: usare lì harness backup import-key.`
- Causa: il Mac nuovo non conosce né le copie né la loro password.
- Fare, in quest'ordine: in `config.json` impostare `backup.repo` (il percorso delle copie) e `backup.restic`; poi `pbpaste | ./bin/harness backup import-key`; poi `./bin/harness backup list` e `./bin/harness backup restore ID CARTELLA`. Per usare la copia, avviare harness con `HARNESS_DATA` impostato su quella cartella. I token creati prima risultano revocati: rifarli con `./bin/harness tokens add NOME --scope read,run`. I lavori in coda risultano annullati: rilanciarli con `./bin/harness jobs retry ID`.

## Lavori interrotti
- Sintomo: `Il lavoro è già concluso.`, `Si riprovano solo i lavori falliti o annullati.`, `Il lavoro partirà con il prossimo avvio del server.`, `arresto forzato: il lavoro interrotto riprenderà al prossimo avvio`.
- Causa: il lavoro è stato chiuso, oppure il server si è fermato a metà corsa.
- Fare: `./bin/harness jobs list` per gli stati; `./bin/harness jobs retry ID` (con `--allow-cloud` se serve il consenso); `./bin/harness jobs cancel ID` per fermarne uno. Se compare `Il lavoro partirà con il prossimo avvio del server.`, avviare il server con `./bin/harness open`.

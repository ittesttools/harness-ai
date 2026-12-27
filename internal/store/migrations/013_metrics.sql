-- Una riga per ogni chiamata a un motore, anche fallita o di una transazione
-- annullata. Mai quelle importate dalle CLI. Nessun testo, quindi resta dopo purge.
CREATE TABLE IF NOT EXISTS metrics(
 id TEXT PRIMARY KEY, -- lo scambio, che può non essere stato conservato
 engine TEXT NOT NULL, model TEXT NOT NULL, purpose TEXT NOT NULL,
 origins TEXT NOT NULL, -- progetti dei dati usati: chi non li vede tutti non vede la riga
 started_at TEXT NOT NULL,
 queued_ms INTEGER NOT NULL, first_ms INTEGER, duration_ms INTEGER NOT NULL, -- first_ms manca se non è arrivato testo
 input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, estimated INTEGER NOT NULL,
 error TEXT NOT NULL -- solo il codice, vuoto se riuscita
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS metrics_by_engine ON metrics(engine,started_at);

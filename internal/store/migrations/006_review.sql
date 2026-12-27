-- Una chiamata avviata si conta anche se manca il consuntivo, per esempio in
-- una copia dell'archivio fatta mentre il motore scrive.
ALTER TABLE engine_usage ADD COLUMN call_id TEXT NOT NULL DEFAULT '';
ALTER TABLE engine_usage ADD COLUMN provisional INTEGER NOT NULL DEFAULT 0 CHECK(provisional IN (0,1));
CREATE INDEX provisional_calls ON engine_usage(transaction_id) WHERE provisional=1;

-- L'annullamento di un lavoro in corso sopravvive all'arresto del server.
ALTER TABLE jobs ADD COLUMN cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK(cancel_requested IN (0,1));

-- Catene salvate dall'utente: solo la ricetta, mai i risultati.
CREATE TABLE chains (
  name TEXT PRIMARY KEY COLLATE NOCASE,
  steps TEXT NOT NULL CHECK (json_valid(steps)),
  updated_at TEXT NOT NULL
) STRICT;

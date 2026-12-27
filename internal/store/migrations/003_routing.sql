ALTER TABLE projects ADD COLUMN fallback_engine TEXT;
INSERT OR IGNORE INTO projects(id,name) VALUES('pr_00000000-0000-7000-8000-000000000001','Generale');
CREATE INDEX reservation_owner ON reservations(transaction_id);

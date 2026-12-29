-- Numeric IDs may be reused. Give each enrollment and each session its own
-- stable, public management generation, including rows from older backups.
ALTER TABLE passkeys ADD COLUMN generation TEXT NOT NULL DEFAULT '';
UPDATE passkeys SET generation = hex(randomblob(16));
CREATE TRIGGER passkey_generation AFTER INSERT ON passkeys BEGIN
    UPDATE passkeys SET generation = hex(randomblob(16)) WHERE id = NEW.id;
END;

ALTER TABLE sessions ADD COLUMN generation TEXT NOT NULL DEFAULT '';
UPDATE sessions SET generation = hex(randomblob(16));
CREATE TRIGGER session_generation AFTER INSERT ON sessions BEGIN
    UPDATE sessions SET generation = hex(randomblob(16)) WHERE id = NEW.id;
END;

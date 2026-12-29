-- Retry records outlive import cleanup. Purging an item clears the target
-- but retains the reservation, even if SQLite reuses the item's number.
ALTER TABLE idempotency_keys RENAME TO old_idempotency_keys;

CREATE TABLE idempotency_keys (
    household_id INTEGER NOT NULL REFERENCES households(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    operation TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    resource_id INTEGER REFERENCES items(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (household_id, user_id, operation, idempotency_key)
);

CREATE INDEX idempotency_target ON idempotency_keys(resource_id);

-- The old records had neither an operation nor a foreign key. Even a
-- matching ID today could belong to a different item. Reserve these keys
-- across operations without attaching them to any current item.
INSERT INTO idempotency_keys (household_id, user_id, operation, idempotency_key, resource_id, created_at)
SELECT u.household_id, k.user_id, 'legacy', k.idempotency_key, NULL, k.created_at
FROM old_idempotency_keys k JOIN users u ON u.id = k.user_id;

DROP TABLE old_idempotency_keys;

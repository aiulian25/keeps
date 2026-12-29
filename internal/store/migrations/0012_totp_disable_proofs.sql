-- A verified factor may authorize removal only for this session and enrollment.
-- The timestamp must match the session's current, recent confirmation.
CREATE TABLE totp_disable_proofs (
    token_hash BLOB PRIMARY KEY NOT NULL REFERENCES sessions(token_hash) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES totp_credentials(user_id) ON DELETE CASCADE,
    verified_at TEXT NOT NULL
);

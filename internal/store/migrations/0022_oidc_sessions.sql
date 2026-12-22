CREATE TABLE oidc_sessions (
    digest TEXT PRIMARY KEY,
    ciphertext BLOB NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX oidc_sessions_expiry ON oidc_sessions(expires_at);

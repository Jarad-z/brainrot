-- Personal Access Tokens (PATs) for the brainrot CLI.
-- Token format on the wire: "bri_" + 32 bytes base64url. We store sha256(token).
-- The "prefix" column is the first 8 chars of the base64 part (post-"bri_"),
-- shown in UI so the human can recognise tokens without revealing the secret.
CREATE TABLE auth_token (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    token_hash      TEXT NOT NULL UNIQUE,
    prefix          TEXT NOT NULL,
    expires_at      TIMESTAMPTZ,
    revoked_at      TIMESTAMPTZ,
    last_used_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_auth_token_user      ON auth_token(user_id);
CREATE INDEX idx_auth_token_active    ON auth_token(user_id)
  WHERE revoked_at IS NULL;

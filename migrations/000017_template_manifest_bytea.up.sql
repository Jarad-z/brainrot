-- The frozen template manifest is content-addressed: project_template_version
-- stores the EXACT canonical bytes that were hashed into checksum_sha256, and
-- ForkTemplate re-verifies ChecksumSHA256(stored_bytes) == checksum_sha256
-- before trusting the manifest (tamper / corruption check).
--
-- A JSONB column breaks this: Postgres normalizes JSONB on storage (reorders
-- object keys, rewrites whitespace), so the bytes read back never match the
-- canonical bytes that were hashed at freeze time, and the checksum can never
-- re-verify. Store the manifest as TEXT so the canonical bytes round-trip
-- byte-for-byte. The manifest is only ever read whole and unmarshaled in Go;
-- it is never queried with JSONB operators, so nothing depends on the JSONB type.
--
-- BYTEA (not TEXT) so sqlc keeps the Go type as []byte — the canonical manifest
-- bytes are already produced/consumed as []byte throughout the service layer.
ALTER TABLE project_template_version
    ALTER COLUMN manifest TYPE BYTEA USING manifest::text::bytea;

-- Re-impose NOT NULL. Requires no NULL rows exist; unbound agents must be
-- bound or removed before downgrading.
ALTER TABLE agent ALTER COLUMN runtime_id SET NOT NULL;

ALTER TABLE project_template_version
    ALTER COLUMN manifest TYPE JSONB USING convert_from(manifest, 'UTF8')::jsonb;

ALTER TABLE atlas_records ADD COLUMN updated_at timestamptz;
UPDATE atlas_records SET updated_at = created_at WHERE updated_at IS NULL;
ALTER TABLE atlas_records ALTER COLUMN updated_at SET NOT NULL;
ALTER TABLE atlas_records ALTER COLUMN updated_at SET DEFAULT now();

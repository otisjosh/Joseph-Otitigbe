ALTER TABLE atlas_webhook_endpoints
    ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

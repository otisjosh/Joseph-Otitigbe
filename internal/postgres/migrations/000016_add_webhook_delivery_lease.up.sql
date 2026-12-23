ALTER TABLE atlas_webhook_deliveries
    ADD COLUMN claim_token uuid,
    ADD COLUMN claimed_until timestamptz;

CREATE INDEX atlas_webhook_deliveries_claim_expiry_idx
    ON atlas_webhook_deliveries (claimed_until)
    WHERE status = 'delivering';

CREATE INDEX atlas_webhook_deliveries_retention_succeeded_idx
    ON atlas_webhook_deliveries (delivered_at, id)
    WHERE status = 'succeeded';

CREATE INDEX atlas_webhook_deliveries_retention_failed_idx
    ON atlas_webhook_deliveries (updated_at, id)
    WHERE status = 'failed';

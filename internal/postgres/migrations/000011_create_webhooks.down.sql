DELETE FROM atlas_audit_events WHERE resource_type = 'webhook_endpoint';

ALTER TABLE atlas_audit_events
    DROP CONSTRAINT IF EXISTS atlas_audit_events_resource_type_check;
ALTER TABLE atlas_audit_events
    ADD CONSTRAINT atlas_audit_events_resource_type_check
        CHECK (resource_type IN ('record', 'api_key', 'authentication'));

DROP TABLE IF EXISTS atlas_webhook_deliveries;
DROP TABLE IF EXISTS atlas_webhook_endpoints;

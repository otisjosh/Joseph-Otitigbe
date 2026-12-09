ALTER TABLE atlas_audit_events
    ADD COLUMN request_id text,
    ADD COLUMN outcome text;

ALTER TABLE atlas_audit_events
    ADD CONSTRAINT atlas_audit_events_request_id_check
        CHECK (request_id IS NULL OR request_id ~ '^[0-9a-f]{32}$'),
    ADD CONSTRAINT atlas_audit_events_outcome_check
        CHECK (outcome IS NULL OR outcome IN ('success', 'failure'));

ALTER TABLE atlas_audit_events
    DROP CONSTRAINT IF EXISTS atlas_audit_events_resource_type_check;

ALTER TABLE atlas_audit_events
    ADD CONSTRAINT atlas_audit_events_resource_type_check
        CHECK (resource_type IN ('record', 'api_key', 'authentication'));

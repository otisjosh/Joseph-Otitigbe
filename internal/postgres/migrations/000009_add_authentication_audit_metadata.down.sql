DELETE FROM atlas_audit_events WHERE resource_type = 'authentication';

ALTER TABLE atlas_audit_events
    DROP CONSTRAINT IF EXISTS atlas_audit_events_request_id_check,
    DROP CONSTRAINT IF EXISTS atlas_audit_events_outcome_check,
    DROP COLUMN IF EXISTS outcome,
    DROP COLUMN IF EXISTS request_id;

ALTER TABLE atlas_audit_events
    DROP CONSTRAINT IF EXISTS atlas_audit_events_resource_type_check;

ALTER TABLE atlas_audit_events
    ADD CONSTRAINT atlas_audit_events_resource_type_check
        CHECK (resource_type IN ('record', 'api_key'));

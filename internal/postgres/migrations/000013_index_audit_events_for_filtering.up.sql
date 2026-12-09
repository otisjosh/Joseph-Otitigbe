CREATE INDEX atlas_audit_events_action_id_idx
    ON atlas_audit_events (action, id DESC);

CREATE INDEX atlas_audit_events_resource_type_id_idx
    ON atlas_audit_events (resource_type, id DESC);

CREATE INDEX atlas_audit_events_actor_key_id_id_idx
    ON atlas_audit_events (actor_key_id, id DESC)
    WHERE actor_key_id IS NOT NULL;

CREATE INDEX atlas_audit_events_outcome_id_idx
    ON atlas_audit_events (outcome, id DESC)
    WHERE outcome IS NOT NULL;

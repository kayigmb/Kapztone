-- Postgres 18+: time-ordered uuidv7() keys. New rows land at the right edge
-- of each primary-key index instead of a random page, so inserts touch fewer
-- pages and the indexes stay compact. Existing ids are left as they are.
DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT table_name, column_name FROM information_schema.columns
             WHERE table_schema = 'public' AND column_default = 'gen_random_uuid()'
    LOOP
        EXECUTE format('ALTER TABLE %I ALTER COLUMN %I SET DEFAULT uuidv7()', c.table_name, c.column_name);
    END LOOP;
END $$;

-- Members of an organisation, looked up by organisation alone (people list, mailer).
CREATE INDEX userscope_organisation_id_idx ON userscope (organisation_id) WHERE NOT is_deleted;

-- Passports an organisation sent or received (passport visibility).
CREATE INDEX trace_events_from_org_idx ON trace_events (from_org);
CREATE INDEX trace_events_to_org_idx ON trace_events (to_org);

-- The relayer's queue and the dashboard's outbox counts read only these rows;
-- confirmed rows pile up forever and stay out of this index.
CREATE INDEX chain_outbox_open_idx ON chain_outbox (seq)
    WHERE status IN ('pending', 'failed') AND NOT is_deleted;

-- "Has this commodity's split yield been queued?" on every issue.
CREATE INDEX chain_outbox_yield_idx ON chain_outbox (kind, (payload->>'commodity'), (payload->>'stage'));

-- An organisation's audit log, newest first (its default sort).
CREATE INDEX audit_log_org_created_idx ON audit_log (organisation_id, created_at DESC);

-- The dashboard's per-day activity reads only the last few weeks.
CREATE INDEX passports_created_at_idx ON passports (created_at);
CREATE INDEX transforms_created_at_idx ON transforms (created_at);
CREATE INDEX flags_created_at_idx ON flags (created_at);
CREATE INDEX handovers_updated_at_idx ON handovers (updated_at);

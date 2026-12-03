DROP INDEX handovers_updated_at_idx;
DROP INDEX flags_created_at_idx;
DROP INDEX transforms_created_at_idx;
DROP INDEX passports_created_at_idx;
DROP INDEX audit_log_org_created_idx;
DROP INDEX chain_outbox_yield_idx;
DROP INDEX chain_outbox_open_idx;
DROP INDEX trace_events_to_org_idx;
DROP INDEX trace_events_from_org_idx;
DROP INDEX userscope_organisation_id_idx;

DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT table_name, column_name FROM information_schema.columns
             WHERE table_schema = 'public' AND column_default = 'uuidv7()'
    LOOP
        EXECUTE format('ALTER TABLE %I ALTER COLUMN %I SET DEFAULT gen_random_uuid()', c.table_name, c.column_name);
    END LOOP;
END $$;

ALTER TABLE model_prices
    ALTER COLUMN input_price DROP NOT NULL,
    ALTER COLUMN output_price DROP NOT NULL,
    ALTER COLUMN cached_input_price DROP NOT NULL,
    ALTER COLUMN cache_creation_price DROP NOT NULL;

DO $$
DECLARE
    old_unique record;
BEGIN
    -- 识别旧普通 name 唯一键，兼容约束和独立索引的不同命名。
    FOR old_unique IN
        SELECT c.conname, ns.nspname, idx.relname
        FROM pg_index i
        JOIN pg_class idx ON idx.oid = i.indexrelid
        JOIN pg_namespace ns ON ns.oid = idx.relnamespace
        JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attname = 'name'
        JOIN pg_am am ON am.oid = idx.relam
        JOIN pg_opclass op ON op.oid = i.indclass[0]
        LEFT JOIN pg_constraint c ON c.conindid = i.indexrelid
              AND c.conrelid = i.indrelid AND c.contype = 'u'
        WHERE i.indrelid = 'model_prices'::regclass
          AND i.indisunique AND NOT i.indisprimary AND NOT i.indisexclusion
          AND NOT i.indisreplident AND NOT i.indisclustered
          AND i.indpred IS NULL AND i.indexprs IS NULL
          AND i.indnatts = 1 AND i.indkey[0] = a.attnum
          AND i.indcollation[0] = a.attcollation
          AND am.amname = 'btree' AND op.opcname = 'text_ops'
          AND op.opcnamespace = 'pg_catalog'::regnamespace
    LOOP
        IF old_unique.conname IS NOT NULL THEN
            EXECUTE format('ALTER TABLE model_prices DROP CONSTRAINT %I RESTRICT',
                           old_unique.conname);
        ELSE
            EXECUTE format('DROP INDEX %I.%I RESTRICT',
                           old_unique.nspname, old_unique.relname);
        END IF;
    END LOOP;

    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'model_prices'::regclass AND conname = 'chk_model_prices_plan_row'
    ) THEN
        ALTER TABLE model_prices ADD CONSTRAINT chk_model_prices_plan_row CHECK (
            (
                (service_mode = 'standard'
                 AND input_price IS NOT NULL AND output_price IS NOT NULL
                 AND cached_input_price IS NOT NULL AND cache_creation_price IS NOT NULL
                 AND (cache_write_short_price IS NULL) = (cache_write_long_price IS NULL))
                OR
                (service_mode <> 'standard' AND input_price IS NULL AND output_price IS NULL
                 AND cached_input_price IS NULL AND cache_creation_price IS NULL
                 AND cache_write_short_price IS NULL AND cache_write_long_price IS NULL)
            )
        );
    END IF;
END $$;

ALTER TABLE model_prices ADD CONSTRAINT chk_model_prices_mode_rates CHECK (
    service_mode ~ '^[a-z][a-z0-9_]{0,63}$'
    AND mode_multiplier <> 'NaN'::numeric
    AND cache_write_short_price IS DISTINCT FROM 'NaN'::numeric
    AND cache_write_long_price IS DISTINCT FROM 'NaN'::numeric
);

ALTER TABLE billing_records
    ALTER COLUMN input_price TYPE numeric(32,12),
    ALTER COLUMN output_price TYPE numeric(32,12),
    ALTER COLUMN cached_input_price TYPE numeric(32,12),
    ALTER COLUMN cache_creation_price TYPE numeric(32,12);

CREATE FUNCTION validate_model_price_entry() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $fn$
BEGIN
    IF NEW.deleted_at IS NULL AND NOT EXISTS (
        SELECT 1 FROM model_prices
        WHERE id = NEW.model_price_id AND tier_min_input_tokens = 0 AND service_mode = 'standard'
        FOR KEY SHARE
    ) THEN
        RAISE EXCEPTION 'binding must reference a price plan entry' USING ERRCODE = '23503';
    END IF;
    RETURN NEW;
END
$fn$;
CREATE TRIGGER validate_model_price_entry
BEFORE INSERT OR UPDATE OF model_price_id, deleted_at ON model_price_bindings
FOR EACH ROW EXECUTE FUNCTION validate_model_price_entry();

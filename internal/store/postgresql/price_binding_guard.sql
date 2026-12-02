-- A soft-deleted binding keeps the historical ID, but has no live foreign key.
-- NOT VALID leaves pre-upgrade dangling bindings visible for explicit repair.
ALTER TABLE model_price_bindings ADD COLUMN live_price_id bigint
    GENERATED ALWAYS AS (CASE WHEN deleted_at IS NULL THEN model_price_id END) STORED;
ALTER TABLE model_price_bindings ADD CONSTRAINT fk_live_model_price
    FOREIGN KEY (live_price_id) REFERENCES model_prices(id) NOT VALID;
CREATE INDEX idx_live_model_price ON model_price_bindings(live_price_id)
    WHERE live_price_id IS NOT NULL;

-- Older gateways implement DELETE price as two statements: soft-delete all
-- references, then delete the price. Reject both statements together if the
-- first detached a live model. An explicit unbind in an earlier request is fine.
CREATE FUNCTION remember_detached_model_price() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $fn$
DECLARE
    detached jsonb := COALESCE(NULLIF(current_setting('xin.detached_model_prices', true), ''), '{}')::jsonb;
BEGIN
    IF NOT (detached ? OLD.model_price_id::text) AND EXISTS (
        SELECT 1 FROM models m JOIN channels ch ON ch.id = m.channel_id
        WHERE m.id = OLD.model_id AND m.deleted_at IS NULL AND ch.deleted_at IS NULL
    ) THEN
        PERFORM set_config('xin.detached_model_prices',
            (detached || jsonb_build_object(OLD.model_price_id::text, true))::text, true);
    END IF;
    RETURN NEW;
END
$fn$;
CREATE TRIGGER remember_detached_model_price AFTER UPDATE OF deleted_at ON model_price_bindings
FOR EACH ROW WHEN (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL)
EXECUTE FUNCTION remember_detached_model_price();

CREATE FUNCTION reject_implicit_model_unbind() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
    IF NULLIF(current_setting('xin.detached_model_prices', true), '')::jsonb ? OLD.id::text THEN
        RAISE EXCEPTION 'unbind live models before deleting their price plan'
            USING ERRCODE = '23503', CONSTRAINT = 'fk_live_model_price';
    END IF;
    RETURN OLD;
END
$fn$;
CREATE TRIGGER reject_implicit_model_unbind BEFORE DELETE ON model_prices
FOR EACH ROW EXECUTE FUNCTION reject_implicit_model_unbind();

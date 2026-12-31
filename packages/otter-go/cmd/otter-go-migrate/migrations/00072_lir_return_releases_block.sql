-- +goose Up
-- A confirmed return releases the block: the tenant's supernet is deleted in
-- the statement that sets the allocation to 'returned'. While subnets or
-- child supernets refer to the block, their foreign keys refuse the whole
-- return. The allocation stays as history and keeps tenant_supernet_id, which
-- for a returned one names a supernet that is gone.
--
-- Changes no data. Blocks returned before this migration stay in supernets
-- until someone deletes them; ListAllocatedPrefixesInPool counts them as taken.

-- Runs with its owner's rights, so that dcim_lir needs no DELETE on supernets.
-- EXECUTE is revoked because dcim_lir could otherwise use the function in a
-- trigger on a temporary table of its own and delete any owned supernet.
--
-- COMPLIANCE MAPPING:
-- - NIST 800-53: AC-3 (Access Enforcement) — a returned block has no owner left
-- - NIST 800-53: AC-6 (Least Privilege) — deletes only the block of the allocation being returned
-- +goose StatementBegin
CREATE FUNCTION lir_release_tenant_supernet() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    DELETE FROM public.supernets
    WHERE id = NEW.tenant_supernet_id AND owner_organization_id = NEW.organization_id;
    -- Already gone is fine. Still there means that another owner was set by hand.
    IF EXISTS (SELECT 1 FROM public.supernets WHERE id = NEW.tenant_supernet_id) THEN
        RAISE EXCEPTION 'allocation %: its organization does not own the tenant supernet', NEW.id USING
            TABLE = 'lir_allocations', CONSTRAINT = 'lir_release_tenant_supernet';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION lir_release_tenant_supernet() FROM PUBLIC;
CREATE TRIGGER lir_allocation_returned AFTER UPDATE ON lir_allocations FOR EACH ROW
    WHEN (OLD.status <> 'returned' AND NEW.status = 'returned')
    EXECUTE FUNCTION lir_release_tenant_supernet();

-- Replaces the foreign key dropped below: a block that is not returned cannot
-- be deleted, and the caller gets the same SQLSTATE.
-- +goose StatementBegin
CREATE FUNCTION lir_keep_held_supernet() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM public.lir_allocations
               WHERE tenant_supernet_id = OLD.id AND status <> 'returned') THEN
        RAISE EXCEPTION 'supernet is held by an allocation' USING
            ERRCODE = 'foreign_key_violation', TABLE = 'lir_allocations',
            CONSTRAINT = 'lir_keep_held_supernet';
    END IF;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER lir_supernet_held BEFORE DELETE ON supernets FOR EACH ROW
    EXECUTE FUNCTION lir_keep_held_supernet();

ALTER TABLE lir_allocations DROP CONSTRAINT lir_allocations_tenant_supernet_id_fkey;

-- +goose Down
-- NOT VALID: returned allocations may name supernets that are gone. Those
-- supernets do not come back.
DROP TRIGGER lir_supernet_held ON supernets;
DROP TRIGGER lir_allocation_returned ON lir_allocations;
DROP FUNCTION lir_keep_held_supernet();
DROP FUNCTION lir_release_tenant_supernet();
ALTER TABLE lir_allocations ADD CONSTRAINT lir_allocations_tenant_supernet_id_fkey
    FOREIGN KEY (tenant_supernet_id) REFERENCES supernets (id) NOT VALID;

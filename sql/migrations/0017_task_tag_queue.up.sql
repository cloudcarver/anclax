BEGIN;

-- The trigger swap needs this lock anyway. Take it before locking task_tags
-- so an existing producer can finish writing its memberships during upgrade.
LOCK TABLE anclax.tasks IN ACCESS EXCLUSIVE MODE;

CREATE TABLE anclax.task_tag_queue_limits (
    tag TEXT PRIMARY KEY CHECK (tag <> ''),
    max_outstanding INT NOT NULL CHECK (max_outstanding >= 0)
);

-- Higher-isolation producers must detect configuration committed after their
-- snapshot. Only configuration writes change this singleton.
CREATE TABLE anclax.task_tag_queue_epoch (singleton BOOLEAN PRIMARY KEY CHECK (singleton));
INSERT INTO anclax.task_tag_queue_epoch VALUES (TRUE);

CREATE TABLE anclax.task_tag_queue_slots (
    tag TEXT NOT NULL REFERENCES anclax.task_tag_queue_limits(tag) ON DELETE CASCADE,
    slot_no INT NOT NULL CHECK (slot_no > 0),
    retired BOOLEAN NOT NULL DEFAULT FALSE,
    task_id INT,
    PRIMARY KEY (tag, slot_no),
    -- Membership survives ready, execution, retries and pending lease cleanup.
    -- Removing it releases just this task's slot, including on task deletion.
    FOREIGN KEY (task_id, tag) REFERENCES anclax.task_tags(task_id, tag)
        ON DELETE SET NULL (task_id)
);
CREATE UNIQUE INDEX idx_task_tag_queue_owner ON anclax.task_tag_queue_slots(task_id, tag)
    WHERE task_id IS NOT NULL;
CREATE INDEX idx_task_tag_queue_free ON anclax.task_tag_queue_slots(tag, slot_no)
    WHERE task_id IS NULL AND NOT retired;
CREATE INDEX idx_task_tag_queue_overflow ON anclax.task_tag_queue_slots(tag)
    WHERE task_id IS NOT NULL AND retired;

CREATE VIEW anclax.task_tag_queue_usage AS
SELECT l.tag, l.max_outstanding,
    (SELECT count(*)::int FROM anclax.task_tag_queue_slots s
     WHERE s.tag = l.tag AND s.task_id IS NOT NULL) AS in_use
FROM anclax.task_tag_queue_limits l;

-- Configuration is a cold operation. Acquire the same task-table barrier as
-- execution quota configuration before reading or changing any quota row.
CREATE TRIGGER lock_task_queue_configuration BEFORE INSERT OR UPDATE OR DELETE
ON anclax.task_tag_queue_limits FOR EACH STATEMENT EXECUTE FUNCTION anclax.lock_task_tag_configuration();

CREATE FUNCTION anclax.advance_task_queue_epoch() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    UPDATE anclax.task_tag_queue_epoch SET singleton = TRUE WHERE singleton;
    RETURN NULL;
END;
$$;
CREATE TRIGGER advance_task_queue_epoch AFTER INSERT OR UPDATE OR DELETE
ON anclax.task_tag_queue_limits FOR EACH STATEMENT EXECUTE FUNCTION anclax.advance_task_queue_epoch();

CREATE FUNCTION anclax.discard_retired_queue_slot() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM anclax.task_tag_queue_slots WHERE tag = NEW.tag AND slot_no = NEW.slot_no;
    RETURN NULL;
END;
$$;
CREATE TRIGGER discard_retired_queue_slot AFTER UPDATE OF task_id ON anclax.task_tag_queue_slots
FOR EACH ROW WHEN (OLD.retired AND NEW.task_id IS NULL) EXECUTE FUNCTION anclax.discard_retired_queue_slot();

CREATE FUNCTION anclax.resize_task_queue_slots() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.max_outstanding = OLD.max_outstanding THEN
        RETURN NEW;
    END IF;
    DELETE FROM anclax.task_tag_queue_slots WHERE tag = NEW.tag;
    WITH owners AS MATERIALIZED (
        SELECT tt.task_id, row_number() OVER (ORDER BY tt.task_id)::int AS slot_no
        FROM anclax.task_tags tt JOIN anclax.tasks t ON t.id = tt.task_id
        WHERE tt.tag = NEW.tag AND anclax.is_system_task(t.spec->>'type') IS NOT TRUE
    )
    INSERT INTO anclax.task_tag_queue_slots(tag, slot_no, retired, task_id)
    SELECT NEW.tag, n, n > NEW.max_outstanding, o.task_id
    FROM generate_series(1, GREATEST(NEW.max_outstanding, (SELECT count(*)::int FROM owners))) n
    LEFT JOIN owners o ON o.slot_no = n;
    RETURN NEW;
END;
$$;
CREATE TRIGGER resize_task_queue_slots AFTER INSERT OR UPDATE OF max_outstanding
ON anclax.task_tag_queue_limits FOR EACH ROW EXECUTE FUNCTION anclax.resize_task_queue_slots();

-- TRUNCATE tasks CASCADE also truncates the slot table through the membership
-- foreign key. Recreate vacant slots for any configuration the purge retained.
CREATE FUNCTION anclax.reset_truncated_queue_slots() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO anclax.task_tag_queue_slots(tag, slot_no)
    SELECT l.tag, n FROM anclax.task_tag_queue_limits l
    CROSS JOIN LATERAL generate_series(1, l.max_outstanding) n;
    RETURN NULL;
END;
$$;
CREATE TRIGGER reset_truncated_queue_slots AFTER TRUNCATE ON anclax.tasks
FOR EACH STATEMENT EXECUTE FUNCTION anclax.reset_truncated_queue_slots();

CREATE FUNCTION anclax.reserve_task_queue_slot() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    capacity INT;
    candidate INT;
BEGIN
    -- A snapshot predating activation could miss even the existence of the rule.
    IF current_setting('transaction_isolation') NOT IN ('read committed', 'read uncommitted') THEN
        PERFORM 1 FROM anclax.task_tag_queue_epoch WHERE singleton FOR SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'queue configuration changed since transaction snapshot' USING ERRCODE = '40001';
        END IF;
    END IF;
    SELECT max_outstanding INTO capacity FROM anclax.task_tag_queue_limits WHERE tag = NEW.tag;
    IF NOT FOUND THEN RETURN NEW; END IF;
    IF EXISTS (SELECT 1 FROM anclax.tasks WHERE id = NEW.task_id AND anclax.is_system_task(spec->>'type')) THEN
        RETURN NEW;
    END IF;

    -- While grandfathered overflow exists, serialize admissions for this tag
    -- and check total occupancy in a fresh snapshot. Releases never take this lock.
    IF EXISTS (SELECT 1 FROM anclax.task_tag_queue_slots WHERE tag = NEW.tag AND retired AND task_id IS NOT NULL) THEN
        PERFORM 1 FROM anclax.task_tag_queue_limits WHERE tag = NEW.tag FOR NO KEY UPDATE;
        IF (SELECT count(*) FROM anclax.task_tag_queue_slots WHERE tag = NEW.tag AND task_id IS NOT NULL) >= capacity THEN
            RAISE EXCEPTION 'task tag queue full' USING ERRCODE = 'P0Q01', DETAIL = NEW.tag;
        END IF;
    END IF;

    LOOP
        SELECT slot_no INTO candidate FROM anclax.task_tag_queue_slots
        WHERE tag = NEW.tag AND task_id IS NULL AND NOT retired
        ORDER BY slot_no LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED;
        EXIT WHEN FOUND;
        -- A skipped writer can still roll back. Only an empty *nonlocking*
        -- snapshot proves full. Wait for a contender when free slots are busy.
        IF NOT EXISTS (SELECT 1 FROM anclax.task_tag_queue_slots
                       WHERE tag = NEW.tag AND task_id IS NULL AND NOT retired) THEN
            RAISE EXCEPTION 'task tag queue full' USING ERRCODE = 'P0Q01', DETAIL = NEW.tag;
        END IF;
        SELECT slot_no INTO candidate FROM anclax.task_tag_queue_slots
        WHERE tag = NEW.tag AND task_id IS NULL AND NOT retired
        ORDER BY slot_no LIMIT 1 FOR NO KEY UPDATE;
        EXIT WHEN FOUND;
    END LOOP;
    UPDATE anclax.task_tag_queue_slots SET task_id = NEW.task_id
    WHERE tag = NEW.tag AND slot_no = candidate;
    RETURN NEW;
END;
$$;
CREATE TRIGGER reserve_task_queue_slot AFTER INSERT ON anclax.task_tags
FOR EACH ROW EXECUTE FUNCTION anclax.reserve_task_queue_slot();

-- Keep unchanged memberships and their queue slots through edits, even when a
-- limit has since been reduced. Sorted inserts acquire multiple tags in order.
CREATE OR REPLACE FUNCTION anclax.sync_task_tags() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    active BOOLEAN := NEW.status IN ('pending','ready','running','paused') OR NEW.locked_at IS NOT NULL;
    tags JSONB := COALESCE(NULLIF(NEW.attributes->'tags','null'::jsonb), '[]'::jsonb);
    changed_class BOOLEAN;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        changed_class := NEW.spec->>'type' IS DISTINCT FROM OLD.spec->>'type'
            AND (anclax.is_system_task(NEW.spec->>'type') IS TRUE) <> (anclax.is_system_task(OLD.spec->>'type') IS TRUE);
        IF NOT changed_class AND NEW.attributes->'tags' IS NOT DISTINCT FROM OLD.attributes->'tags'
           AND active = (OLD.status IN ('pending','ready','running','paused') OR OLD.locked_at IS NOT NULL) THEN
            RETURN NEW;
        END IF;
        DELETE FROM anclax.task_tags tt WHERE tt.task_id = NEW.id
            AND (NOT active OR changed_class OR NOT (tags ? tt.tag));
    END IF;
    IF active AND tags <> '[]'::jsonb THEN
        INSERT INTO anclax.task_tags(task_id, tag)
        SELECT DISTINCT NEW.id, value FROM jsonb_array_elements_text(tags) ORDER BY value
        ON CONFLICT (task_id, tag) DO NOTHING;
    END IF;
    RETURN NEW;
END;
$$;
DROP TRIGGER sync_task_tags ON anclax.tasks;
CREATE TRIGGER sync_task_tags AFTER INSERT OR UPDATE OF attributes, spec, status, locked_at ON anclax.tasks
FOR EACH ROW EXECUTE FUNCTION anclax.sync_task_tags();

-- Expected rejection rolls back the insert, partial slot ownership and row
-- locks inside this subtransaction. A producer's surrounding transaction lives
-- on. Unique conflicts produce zero rows for the existing deduplication path.
CREATE FUNCTION anclax.enqueue_tagged_task(
    attrs JSONB, task_spec JSONB, task_status TEXT, start_time TIMESTAMPTZ,
    unique_key TEXT, parent_id INT, serial_group TEXT, serial_number INT, task_priority INT, task_weight INT
) RETURNS TABLE(id INT, full_tag TEXT) LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO anclax.tasks AS t(attributes,spec,status,started_at,unique_tag,parent_task_id,serial_key,serial_id,priority,weight)
    VALUES (attrs,task_spec,task_status,start_time,unique_key,parent_id,serial_group,serial_number,task_priority,task_weight)
    ON CONFLICT (unique_tag) DO NOTHING RETURNING t.id INTO id;
    -- Publish the ID only after all AFTER triggers have succeeded.
    IF FOUND THEN RETURN NEXT; END IF;
EXCEPTION WHEN SQLSTATE 'P0Q01' THEN
    id := NULL;
    GET STACKED DIAGNOSTICS full_tag = PG_EXCEPTION_DETAIL;
    RETURN NEXT;
END;
$$;

COMMIT;

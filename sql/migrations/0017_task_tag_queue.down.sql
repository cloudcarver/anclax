BEGIN;

DROP TRIGGER sync_task_tags ON anclax.tasks;
CREATE TRIGGER sync_task_tags AFTER INSERT OR UPDATE OF attributes, status, locked_at ON anclax.tasks
FOR EACH ROW EXECUTE FUNCTION anclax.sync_task_tags();

CREATE OR REPLACE FUNCTION anclax.sync_task_tags() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    needs_membership BOOLEAN := NEW.status IN ('pending', 'ready', 'running', 'paused') OR NEW.locked_at IS NOT NULL;
BEGIN
    -- Status and lease transitions maintain membership too. Ordinary renewals
    -- return before touching any tag rows, while restoring a historical task
    -- rebuilds membership even when its tags did not change.
    IF TG_OP = 'UPDATE' AND NEW.attributes->'tags' IS NOT DISTINCT FROM OLD.attributes->'tags'
       AND needs_membership = (OLD.status IN ('pending', 'ready', 'running', 'paused') OR OLD.locked_at IS NOT NULL) THEN
        RETURN NEW;
    END IF;
    IF NOT needs_membership THEN
        IF TG_OP = 'UPDATE' THEN
            DELETE FROM anclax.task_tags WHERE task_id = NEW.id;
        END IF;
        RETURN NEW;
    END IF;
    DELETE FROM anclax.task_tags WHERE task_id = NEW.id;
    INSERT INTO anclax.task_tags (task_id, tag)
    SELECT DISTINCT NEW.id, tag
    FROM jsonb_array_elements_text(COALESCE(NULLIF(NEW.attributes->'tags', 'null'::jsonb), '[]'::jsonb)) AS tags(tag);
    RETURN NEW;
END;
$$;

DROP FUNCTION anclax.enqueue_tagged_task(jsonb,jsonb,text,timestamptz,text,int,text,int,int,int);
DROP TRIGGER reserve_task_queue_slot ON anclax.task_tags;
DROP FUNCTION anclax.reserve_task_queue_slot();
DROP TRIGGER reset_truncated_queue_slots ON anclax.tasks;
DROP FUNCTION anclax.reset_truncated_queue_slots();
DROP VIEW anclax.task_tag_queue_usage;
DROP TABLE anclax.task_tag_queue_slots;
DROP TABLE anclax.task_tag_queue_limits;
DROP FUNCTION anclax.resize_task_queue_slots();
DROP FUNCTION anclax.discard_retired_queue_slot();
DROP FUNCTION anclax.advance_task_queue_epoch();
DROP TABLE anclax.task_tag_queue_epoch;

COMMIT;

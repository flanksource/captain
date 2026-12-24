# Keying on the transaction keeps concurrent transactions from ever touching
# each other's queue rows, and ON CONFLICT DO NOTHING folds one transaction's
# repeated writes to a session or run into one entry, so a 10,000-message
# ingest recomputes its session once. Rows live only for their transaction:
# the flush deletes them, a rollback discards them, and being UNLOGGED costs
# nothing because a crash also ends every transaction that wrote one.
table "captain_overview_pending" {
  schema  = schema.public
  comment = "Sessions and prompt runs the current transaction touched, flushed into their overview rows at commit."
  column "txid" {
    null = false
    type = sql("xid8")
  }
  column "kind" {
    null = false
    type = text
  }
  column "id" {
    null = false
    type = uuid
  }

  primary_key {
    columns = [column.txid, column.kind, column.id]
  }

  check "captain_overview_pending_kind" {
    expr = "kind IN ('session', 'prompt_run')"
  }
}

function "captain_overview_enqueue" {
  schema = schema.public
  lang   = SQL
  arg "p_kind" {
    type = text
  }
  arg "p_ids" {
    type = sql("uuid[]")
  }
  return   = void
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    INSERT INTO public.captain_overview_pending (txid, kind, id)
    SELECT DISTINCT pg_current_xact_id(), p_kind, queued.id
    FROM unnest(p_ids) AS queued(id)
    WHERE queued.id IS NOT NULL
    ON CONFLICT DO NOTHING
  SQL
}

# Queues what one statement touched. TG_ARGV holds (kind, expression) pairs;
# each expression reads a changed row as c and names the session or run it
# feeds, so a table that feeds both overviews, or one overview through two
# columns, is one trigger. The expressions are this migration's own, never
# caller input.
function "captain_overview_queue" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      changed text := public.captain_session_overview_changed(TG_OP);
      branches text[] := '{}';
    BEGIN
      IF TG_NARGS = 0 OR TG_NARGS % 2 <> 0 THEN
        RAISE EXCEPTION 'captain_overview_queue on % needs (kind, expression) pairs, got % arguments',
          TG_TABLE_NAME, TG_NARGS;
      END IF;
      FOR i IN 0 .. TG_NARGS - 1 BY 2 LOOP
        branches := branches || format('SELECT %L::text AS kind, (%s)::uuid AS id FROM %s c',
          TG_ARGV[i], TG_ARGV[i + 1], changed);
      END LOOP;
      EXECUTE format(
        'INSERT INTO public.captain_overview_pending (txid, kind, id)
         SELECT DISTINCT pg_current_xact_id(), q.kind, q.id FROM (%s) q
         WHERE q.id IS NOT NULL
         ON CONFLICT DO NOTHING',
        array_to_string(branches, ' UNION ALL '));
      RETURN NULL;
    END;
  SQL
}

# A session row feeds its own overview, and agent_count follows parent links,
# so an insert, a delete or a reparent also queues every root above it. Other
# session updates (activity touches, state) leave the hierarchy alone.
function "captain_overview_queue_sessions" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      CASE TG_OP
        WHEN 'INSERT' THEN
          PERFORM public.captain_overview_enqueue('session', ARRAY(SELECT n.id FROM new_rows n)
            || public.captain_session_overview_lineage(
              ARRAY(SELECT unnest(ARRAY[n.parent_session_id, n.root_session_id]) FROM new_rows n)));
        WHEN 'DELETE' THEN
          PERFORM public.captain_overview_enqueue('session', public.captain_session_overview_lineage(
            ARRAY(SELECT unnest(ARRAY[o.parent_session_id, o.root_session_id]) FROM old_rows o)));
        ELSE
          PERFORM public.captain_overview_enqueue('session', ARRAY(SELECT n.id FROM new_rows n)
            || public.captain_session_overview_lineage(ARRAY(
              SELECT unnest(ARRAY[n.parent_session_id, n.root_session_id, o.parent_session_id, o.root_session_id])
              FROM new_rows n
              JOIN old_rows o ON o.id = n.id
              WHERE (n.parent_session_id, n.root_session_id, n.parent_relation)
                IS DISTINCT FROM (o.parent_session_id, o.root_session_id, o.parent_relation))));
      END CASE;
      RETURN NULL;
    END;
  SQL
}

# Runs first, then sessions, each as one id-sorted batch. The first firing in
# a transaction takes every queued row; the rest find none and return. A
# session or run deleted in the same transaction has no source row left, and
# both recomputes skip it.
function "captain_overview_flush" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      runs uuid[];
      sessions uuid[];
    BEGIN
      WITH taken AS (
        DELETE FROM public.captain_overview_pending p
        WHERE p.txid = pg_current_xact_id()
        RETURNING p.kind, p.id
      )
      SELECT ARRAY(SELECT t.id FROM taken t WHERE t.kind = 'prompt_run' ORDER BY t.id),
             ARRAY(SELECT t.id FROM taken t WHERE t.kind = 'session' ORDER BY t.id)
        INTO runs, sessions;
      IF cardinality(runs) > 0 THEN
        PERFORM public.captain_prompt_run_overview_refresh(runs);
      END IF;
      IF cardinality(sessions) > 0 THEN
        PERFORM public.captain_session_overview_rebuild(sessions);
      END IF;
      RETURN NULL;
    END;
  SQL
}

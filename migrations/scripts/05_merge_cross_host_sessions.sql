-- phase: pre
-- dependsOn: 02_merge_duplicate_sessions.sql, 04_demote_extra_transcript_children.sql

-- captain_sessions_provider_identity_key used to include host_id, and a host's
-- name is not stable: DHCP renames a laptop, a deploy replaces a pod, a run is
-- resumed or taken over elsewhere. Each new name minted another session row for
-- the same conversation, which then read as two unrelated sessions. The key
-- narrows to (source, provider_session_id) in 10_sessions.pg.hcl and cannot be
-- created while those rows exist, which is why this runs in the pre phase.
--
-- 02 could keep one row and drop the others' transcript, because only one ever
-- had any. That does not hold here. Ingest resumes a file after its mark, so a
-- row minted mid-conversation holds only what followed, and neither row need be
-- complete. The members are therefore united: a turn or message only one has is
-- moved, and of two copies of the same one the further along is kept.
--
-- The surviving row is the one linked into a tree or a run, so that a run keeps
-- its transcript child, then the one with most messages.
--
-- References are read from the catalog, so a table added later is not missed.
-- Rows that collide without being the same turn, call or message are not
-- guessed at: the unique index they violate, or a check below, rolls everything
-- back. Idempotent: with no duplicates it does nothing.

DO $$
DECLARE
  ref record;
  stranded bigint;
  pairs bigint;
BEGIN
  IF to_regclass('captain_sessions') IS NULL THEN
    RETURN;
  END IF;

  -- No writer may add to a row between its being read here and deleted.
  LOCK TABLE captain_sessions, captain_turns, captain_messages, captain_model_calls,
    captain_session_sources, captain_session_processes, captain_prompt_runs
    IN SHARE ROW EXCLUSIVE MODE;

  -- to_jsonb reads parent_relation on a database that predates the column.
  CREATE TEMPORARY TABLE captain_host_merge ON COMMIT DROP AS
  WITH ranked AS (
    SELECT s.id, first_value(s.id) OVER (
      PARTITION BY s.source, s.provider_session_id
      ORDER BY (to_jsonb(s) ->> 'parent_relation') IS NOT DISTINCT FROM 'transcript' DESC,
               s.parent_session_id IS NOT NULL DESC,
               EXISTS (SELECT 1 FROM captain_prompt_runs r WHERE r.session_id = s.id) DESC,
               (SELECT count(*) FROM captain_messages m WHERE m.session_id = s.id) DESC,
               s.created_at, s.id
    ) AS winner
    FROM captain_sessions s
    JOIN (
      SELECT source, provider_session_id FROM captain_sessions
      WHERE provider_session_id IS NOT NULL
      GROUP BY source, provider_session_id HAVING count(*) > 1
    ) d USING (source, provider_session_id)
  )
  SELECT id, winner FROM ranked;
  CREATE UNIQUE INDEX ON captain_host_merge (id);
  ANALYZE captain_host_merge;

  SELECT count(*) INTO pairs FROM captain_host_merge WHERE id <> winner;
  IF pairs = 0 THEN
    RETURN;
  END IF;

  -- Turns: the copy that got further survives whole, with its calls.
  CREATE TEMPORARY TABLE captain_host_merge_turns ON COMMIT DROP AS
  SELECT t.id, g.winner AS session_id, first_value(t.id) OVER (
    PARTITION BY g.winner, t.turn_index
    ORDER BY t.ended_at DESC NULLS LAST,
             (SELECT count(*) FROM captain_model_calls c WHERE c.turn_id = t.id) DESC,
             (t.session_id = g.winner) DESC, t.id
  ) AS survivor
  FROM captain_turns t JOIN captain_host_merge g ON g.id = t.session_id;
  CREATE UNIQUE INDEX ON captain_host_merge_turns (id);
  ANALYZE captain_host_merge_turns;

  CREATE TEMPORARY TABLE captain_host_merge_calls ON COMMIT DROP AS
  SELECT c.id, k.id AS survivor
  FROM captain_model_calls c
  JOIN captain_host_merge_turns t ON t.id = c.turn_id AND t.id <> t.survivor
  JOIN captain_model_calls k ON k.turn_id = t.survivor AND k.call_index = c.call_index;

  -- Messages: a row stored before its tool result arrived is the shorter copy.
  -- Negative sequences are Captain's own rows, numbered per session, so two of
  -- them are the same message only when they share an ID.
  CREATE TEMPORARY TABLE captain_host_merge_messages ON COMMIT DROP AS
  SELECT m.id FROM (
    SELECT m.id, row_number() OVER (
      PARTITION BY g.winner,
        CASE WHEN m.sequence >= 0 THEN 'line ' || m.sequence
             ELSE 'own ' || COALESCE(m.provider_message_id, m.id::text) END
      ORDER BY length(m.parts::text) DESC, (m.session_id = g.winner) DESC, m.id
    ) AS position
    FROM captain_messages m JOIN captain_host_merge g ON g.id = m.session_id
  ) m WHERE m.position > 1;

  IF EXISTS (
    SELECT 1 FROM captain_messages d
    JOIN captain_host_merge_messages x ON x.id = d.id
    JOIN captain_host_merge g ON g.id = d.session_id
    JOIN captain_host_merge h ON h.winner = g.winner AND h.id <> g.id
    JOIN captain_messages k ON k.session_id = h.id AND k.sequence = d.sequence
    WHERE d.sequence >= 0 AND k.provider_message_id <> d.provider_message_id
  ) THEN
    RAISE EXCEPTION 'captain sessions with one provider session ID hold diverged transcripts; refusing to merge them';
  END IF;

  DELETE FROM captain_messages m USING captain_host_merge_messages x WHERE m.id = x.id;

  -- Re-point what referenced a superseded turn or call, before deleting it.
  -- A superseded turn's calls and the turns themselves are handled after.
  FOR ref IN
    SELECT c.conrelid::regclass AS tbl, a.attname AS col,
           CASE c.confrelid WHEN 'captain_turns'::regclass THEN 'captain_host_merge_turns'
                            ELSE 'captain_host_merge_calls' END AS map
    FROM pg_constraint c
    JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
    WHERE c.contype = 'f'
      AND c.confrelid IN ('captain_turns'::regclass, 'captain_model_calls'::regclass)
      AND NOT (c.conrelid = 'captain_model_calls'::regclass AND a.attname = 'turn_id')
  LOOP
    EXECUTE format('UPDATE %s t SET %I = m.survivor FROM %I m WHERE t.%I = m.id AND m.id <> m.survivor',
      ref.tbl, ref.col, ref.map, ref.col);
  END LOOP;
  DELETE FROM captain_model_calls c USING captain_host_merge_calls m WHERE c.id = m.id;
  UPDATE captain_model_calls c SET turn_id = m.survivor
  FROM captain_host_merge_turns m WHERE c.turn_id = m.id AND m.id <> m.survivor;
  DELETE FROM captain_turns t USING captain_host_merge_turns m WHERE t.id = m.id AND m.id <> m.survivor;

  -- One turn of a session is open: the last. An earlier one was left open by the
  -- row the conversation moved on from.
  UPDATE captain_turns t SET status = 'interrupted'
  FROM captain_host_merge_turns m
  WHERE t.id = m.id AND t.status = 'open' AND EXISTS (
    SELECT 1 FROM captain_turns l JOIN captain_host_merge_turns n ON n.id = l.id
    WHERE n.session_id = m.session_id AND l.turn_index > t.turn_index
  );

  -- Captain's own messages keep their order, below those the survivor has.
  UPDATE captain_messages m SET sequence = n.sequence
  FROM (
    SELECT m.id, LEAST(0, (SELECT min(w.sequence) FROM captain_messages w WHERE w.session_id = g.winner))
             - row_number() OVER (PARTITION BY g.winner ORDER BY m.sequence DESC, m.id)
             - (SELECT COALESCE(-min(o.sequence), 0) FROM captain_messages o
                JOIN captain_host_merge h ON h.id = o.session_id
                WHERE h.winner = g.winner AND o.sequence < 0) AS sequence
    FROM captain_messages m JOIN captain_host_merge g ON g.id = m.session_id
    WHERE g.id <> g.winner AND m.sequence < 0
  ) n WHERE m.id = n.id;

  -- One process of a session is running: the last seen.
  UPDATE captain_session_processes p SET ended_at = GREATEST(p.process_started_at, now())
  FROM (
    SELECT p.id, row_number() OVER (
      PARTITION BY g.winner ORDER BY COALESCE(p.last_heartbeat_at, p.process_started_at) DESC, p.id
    ) AS position
    FROM captain_session_processes p JOIN captain_host_merge g ON g.id = p.session_id
    WHERE p.ended_at IS NULL
  ) o WHERE p.id = o.id AND o.position > 1;

  -- Read every merged log again from its start: the mark described one row.
  UPDATE captain_session_sources s SET last_event_key = NULL, byte_offset = 0, observed_size = 0
  FROM captain_host_merge g WHERE g.id = s.session_id;

  -- A session has one transcript child, so when two owners merge the later
  -- child stays as an ordinary one, as 04 does.
  IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'captain_sessions'::regclass
             AND attname = 'parent_relation' AND NOT attisdropped) THEN
    EXECUTE $sql$
      UPDATE captain_sessions c SET parent_relation = 'agent'
      FROM (
        SELECT c.id, row_number() OVER (PARTITION BY g.winner ORDER BY c.created_at, c.id) AS position
        FROM captain_sessions c JOIN captain_host_merge g ON g.id = c.parent_session_id
        WHERE c.parent_relation = 'transcript'
          AND NOT EXISTS (SELECT 1 FROM captain_host_merge l WHERE l.id = c.id AND l.id <> l.winner)
      ) o WHERE c.id = o.id AND o.position > 1
    $sql$;
  END IF;

  -- Everything else that names a merged row, whichever table it is in. The
  -- overview row is derived; the session's own delete takes it.
  FOR ref IN
    SELECT c.conrelid::regclass AS tbl, a.attname AS col
    FROM pg_constraint c
    JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
    WHERE c.contype = 'f' AND c.confrelid = 'captain_sessions'::regclass
      AND NOT (a.attname = 'id')
      AND c.conrelid <> 'captain_sessions'::regclass
  LOOP
    EXECUTE format('UPDATE %s t SET %I = m.winner FROM captain_host_merge m WHERE t.%I = m.id AND m.id <> m.winner',
      ref.tbl, ref.col, ref.col);
  END LOOP;

  -- The rows about to go are left as they are: moving a transcript child under a
  -- parent whose surviving child is already there would collide.
  UPDATE captain_sessions c SET parent_session_id = NULLIF(m.winner, c.id)
  FROM captain_host_merge m
  WHERE c.parent_session_id = m.id AND m.id <> m.winner
    AND NOT EXISTS (SELECT 1 FROM captain_host_merge l WHERE l.id = c.id AND l.id <> l.winner);
  UPDATE captain_sessions c SET root_session_id = NULLIF(m.winner, c.id)
  FROM captain_host_merge m
  WHERE c.root_session_id = m.id AND m.id <> m.winner
    AND NOT EXISTS (SELECT 1 FROM captain_host_merge l WHERE l.id = c.id AND l.id <> l.winner);

  -- A log filed on its own was its sub-agents' root. Under a run it is not.
  WITH RECURSIVE below AS (
    SELECT s.id, COALESCE(s.root_session_id, s.id) AS root
    FROM captain_sessions s JOIN captain_host_merge g ON g.winner = s.id
    WHERE g.id = g.winner AND s.parent_session_id IS NULL
    UNION
    SELECT s.id, COALESCE(p.root_session_id, p.id)
    FROM captain_sessions s
    JOIN captain_host_merge g ON g.id = s.id AND g.id = g.winner
    JOIN captain_sessions p ON p.id = s.parent_session_id
    UNION
    SELECT c.id, b.root FROM captain_sessions c JOIN below b ON c.parent_session_id = b.id
  ), rooted AS (
    -- A row reached twice takes the root nothing else sits above.
    SELECT DISTINCT ON (b.id) b.id, b.root
    FROM below b JOIN captain_sessions r ON r.id = b.root
    ORDER BY b.id, r.parent_session_id IS NULL DESC, b.root
  )
  UPDATE captain_sessions s SET root_session_id = NULLIF(r.root, s.id)
  FROM rooted r
  WHERE s.id = r.id AND s.root_session_id IS DISTINCT FROM NULLIF(r.root, s.id)
    AND NOT EXISTS (SELECT 1 FROM captain_host_merge l WHERE l.id = s.id AND l.id <> l.winner);
  UPDATE captain_prompt_runs r SET root_session_id = COALESCE(s.root_session_id, s.id)
  FROM captain_sessions s
  WHERE s.id = r.root_session_id AND s.root_session_id IS NOT NULL
    AND s.id IN (SELECT winner FROM captain_host_merge);

  -- What only a merged row knew. The first row's host is the session's.
  CREATE TEMPORARY TABLE captain_host_merge_fields ON COMMIT DROP AS
  SELECT g.winner,
         (array_agg(s.host_id ORDER BY s.created_at, s.id))[1] AS host_id,
         (array_agg(s.path ORDER BY s.created_at, s.id) FILTER (WHERE s.path IS NOT NULL))[1] AS path,
         (array_agg(s.provider ORDER BY s.created_at, s.id) FILTER (WHERE s.provider <> ''))[1] AS provider,
         (array_agg(s.project ORDER BY s.created_at, s.id) FILTER (WHERE s.project IS NOT NULL))[1] AS project,
         (array_agg(s.cwd ORDER BY s.created_at, s.id) FILTER (WHERE s.cwd IS NOT NULL))[1] AS cwd,
         (array_agg(s.title ORDER BY s.created_at, s.id) FILTER (WHERE s.title IS NOT NULL))[1] AS title,
         (array_agg(s.initial_prompt ORDER BY s.created_at, s.id) FILTER (WHERE s.initial_prompt IS NOT NULL))[1] AS initial_prompt,
         (array_agg(s.slug ORDER BY s.created_at, s.id) FILTER (WHERE s.slug IS NOT NULL))[1] AS slug,
         (array_agg(s.agent_type ORDER BY s.created_at, s.id) FILTER (WHERE s.agent_type IS NOT NULL))[1] AS agent_type,
         (array_agg(s.description ORDER BY s.created_at, s.id) FILTER (WHERE s.description IS NOT NULL))[1] AS description,
         (array_agg(s.cli_version ORDER BY s.created_at DESC, s.id) FILTER (WHERE s.cli_version IS NOT NULL))[1] AS cli_version,
         min(s.started_at) AS started_at, max(s.ended_at) AS ended_at, max(s.last_activity_at) AS last_activity_at,
         min(s.created_at) AS created_at
  FROM captain_sessions s JOIN captain_host_merge g ON g.id = s.id
  GROUP BY g.winner;

  CREATE TEMPORARY TABLE captain_host_merge_metadata ON COMMIT DROP AS
  SELECT g.winner, jsonb_object_agg(e.key, e.value ORDER BY (s.id = g.winner), s.created_at) AS metadata
  FROM captain_sessions s JOIN captain_host_merge g ON g.id = s.id, jsonb_each(s.metadata) e
  GROUP BY g.winner;

  -- Nothing may still name a row its delete would cascade to.
  FOR ref IN
    SELECT c.conrelid::regclass AS tbl, a.attname AS col
    FROM pg_constraint c
    JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
    WHERE c.contype = 'f' AND c.confrelid = 'captain_sessions'::regclass AND a.attname <> 'id'
  LOOP
    EXECUTE format('SELECT count(*) FROM %s t JOIN captain_host_merge m ON m.id = t.%I AND m.id <> m.winner
      WHERE NOT EXISTS (SELECT 1 FROM captain_host_merge l WHERE l.id = t.id AND l.id <> l.winner)', ref.tbl, ref.col)
      INTO stranded;
    IF stranded > 0 THEN
      RAISE EXCEPTION 'merging captain sessions would delete % rows of % through %', stranded, ref.tbl, ref.col;
    END IF;
  END LOOP;

  DELETE FROM captain_sessions s USING captain_host_merge m WHERE s.id = m.id AND m.id <> m.winner;

  -- After the delete: the old key would refuse the survivor a merged row's host.
  UPDATE captain_sessions s SET
    host_id = f.host_id, path = COALESCE(s.path, f.path),
    provider = COALESCE(NULLIF(s.provider, ''), f.provider, ''),
    project = COALESCE(s.project, f.project), cwd = COALESCE(s.cwd, f.cwd),
    title = COALESCE(s.title, f.title), initial_prompt = COALESCE(s.initial_prompt, f.initial_prompt),
    slug = COALESCE(s.slug, f.slug), agent_type = COALESCE(s.agent_type, f.agent_type),
    description = COALESCE(s.description, f.description), cli_version = COALESCE(s.cli_version, f.cli_version),
    started_at = f.started_at, ended_at = f.ended_at, last_activity_at = f.last_activity_at,
    created_at = f.created_at
  FROM captain_host_merge_fields f WHERE s.id = f.winner;
  UPDATE captain_sessions s SET metadata = m.metadata
  FROM captain_host_merge_metadata m WHERE s.id = m.winner AND s.metadata IS DISTINCT FROM m.metadata;

  RAISE NOTICE 'merged % captain sessions recorded under another host name', pairs;
END
$$;

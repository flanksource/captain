table "captain_prompt_run_overview_rows" {
  schema  = schema.public
  comment = "Trigger-maintained, crash-truncated prompt-run overview rows; read through captain_prompt_run_overview and rebuilt by captain_prompt_run_overview_ensure()."
  column "id" {
    null = false
    type = uuid
  }
  column "session_id" {
    null = false
    type = uuid
  }
  column "root_session_id" {
    null = false
    type = uuid
  }
  column "batch_id" {
    null = true
    type = uuid
  }
  column "parent_run_id" {
    null = true
    type = uuid
  }
  column "input_plan_id" {
    null = true
    type = uuid
  }
  column "input_plan_revision_id" {
    null = true
    type = uuid
  }
  column "origin" {
    null = true
    type = text
  }
  column "spec_profile" {
    null = true
    type = text
  }
  column "admission_key" {
    null = true
    type = text
  }
  column "rendered_spec" {
    null = false
    type = jsonb
  }
  column "prompt_markdown" {
    null = true
    type = text
  }
  column "verification_markdown" {
    null = true
    type = text
  }
  column "phase" {
    null = false
    type = enum.captain_prompt_run_phase
  }
  column "state" {
    null = false
    type = enum.captain_prompt_run_state
  }
  column "current_iteration" {
    null = false
    type = integer
  }
  column "result_text" {
    null = true
    type = text
  }
  column "result_json" {
    null = true
    type = jsonb
  }
  column "error" {
    null = true
    type = text
  }
  column "version" {
    null = false
    type = bigint
  }
  column "queued_at" {
    null = false
    type = timestamptz
  }
  column "started_at" {
    null = true
    type = timestamptz
  }
  column "finished_at" {
    null = true
    type = timestamptz
  }
  column "created_at" {
    null = false
    type = timestamptz
  }
  column "updated_at" {
    null = false
    type = timestamptz
  }
  column "iteration_count" {
    null = false
    type = bigint
  }
  column "succeeded_iteration_count" {
    null = false
    type = bigint
  }
  column "failed_iteration_count" {
    null = false
    type = bigint
  }
  column "latest_iteration_id" {
    null = true
    type = uuid
  }
  column "latest_iteration" {
    null = true
    type = integer
  }
  column "latest_iteration_state" {
    null = true
    type = enum.captain_prompt_run_iteration_state
  }
  column "latest_iteration_feedback" {
    null = true
    type = text
  }
  column "latest_verification_result" {
    null = true
    type = jsonb
  }
  column "latest_iteration_error" {
    null = true
    type = text
  }
  column "latest_iteration_started_at" {
    null = true
    type = timestamptz
  }
  column "latest_iteration_finished_at" {
    null = true
    type = timestamptz
  }
  column "model_call_count" {
    null = false
    type = bigint
  }
  column "input_tokens" {
    null = false
    type = bigint
  }
  column "output_tokens" {
    null = false
    type = bigint
  }
  column "reasoning_tokens" {
    null = false
    type = bigint
  }
  column "cache_read_tokens" {
    null = false
    type = bigint
  }
  column "cache_write_tokens" {
    null = false
    type = bigint
  }
  column "total_tokens" {
    null = false
    type = bigint
  }
  column "cost_usd" {
    null = false
    type = numeric
  }
  column "plan_count" {
    null = false
    type = bigint
  }
  column "latest_plan_id" {
    null = true
    type = uuid
  }
  column "latest_plan_approval_state" {
    null = true
    type = enum.captain_plan_approval_state
  }
  column "latest_plan_revision" {
    null = true
    type = integer
  }
  column "execution_session_id" {
    null = true
    type = uuid
  }
  column "turn_id" {
    null = true
    type = uuid
  }
  column "runtime" {
    null = false
    type = jsonb
  }
  column "provider_checkpoint_codec" {
    null = true
    type = text
  }
  column "provider_checkpoint_version" {
    null = true
    type = integer
  }
  column "provider_cost_usd" {
    null = false
    type = numeric
  }
  column "input_cost" {
    null = false
    type = numeric
  }
  column "output_cost" {
    null = false
    type = numeric
  }
  column "reasoning_cost" {
    null = false
    type = numeric
  }
  column "cache_read_cost" {
    null = false
    type = numeric
  }
  column "cache_write_cost" {
    null = false
    type = numeric
  }
  column "workspace" {
    null = true
    type = jsonb
  }
  # A verify-only run re-checks a workflow without prompting the agent.
  column "verify_only" {
    null = false
    type = boolean
  }
  column "plan_mode" {
    null = false
    type = boolean
  }
  column "pending_turn_request_count" {
    null = false
    type = bigint
  }

  primary_key {
    columns = [column.id]
  }

  foreign_key "captain_prompt_run_overview_rows_id_fkey" {
    columns     = [column.id]
    ref_columns = [table.captain_prompt_runs.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
}

# ids NULL computes every run. The query is the former body of
# captain_prompt_run_overview minus duration_seconds, plus the trailing
# derived columns. It carries no SET clause so the planner can inline it into
# refresh, and it filters with a plain = ANY so a generic plan still probes the
# primary key instead of scanning every run.
function "captain_prompt_run_overview_rebuild" {
  schema = schema.public
  lang   = SQL
  arg "ids" {
    type    = sql("uuid[]")
    default = sql("NULL::uuid[]")
  }
  return_set = sql("public.captain_prompt_run_overview_rows")
  volatility = STABLE
  body       = <<-SQL
    SELECT
      r.id,
      r.session_id,
      r.root_session_id,
      r.batch_id,
      r.parent_run_id,
      r.input_plan_id,
      r.input_plan_revision_id,
      r.origin,
      r.spec_profile,
      r.admission_key,
      r.rendered_spec,
      r.prompt_markdown,
      r.verification_markdown,
      r.phase,
      r.state,
      r.current_iteration,
      r.result_text,
      r.result_json,
      r.error,
      r.version,
      r.queued_at,
      r.started_at,
      r.finished_at,
      r.created_at,
      r.updated_at,
      COALESCE(iteration_stats.iteration_count, 0),
      COALESCE(iteration_stats.succeeded_iteration_count, 0),
      COALESCE(iteration_stats.failed_iteration_count, 0),
      latest_iteration.id,
      latest_iteration.iteration,
      latest_iteration.state,
      latest_iteration.feedback,
      latest_iteration.verification_result,
      latest_iteration.error,
      latest_iteration.started_at,
      latest_iteration.finished_at,
      COALESCE(call_stats.model_call_count, 0),
      COALESCE(call_stats.input_tokens, 0),
      COALESCE(call_stats.output_tokens, 0),
      COALESCE(call_stats.reasoning_tokens, 0),
      COALESCE(call_stats.cache_read_tokens, 0),
      COALESCE(call_stats.cache_write_tokens, 0),
      COALESCE(call_stats.input_tokens, 0)
        + COALESCE(call_stats.output_tokens, 0)
        + COALESCE(call_stats.reasoning_tokens, 0)
        + COALESCE(call_stats.cache_read_tokens, 0)
        + COALESCE(call_stats.cache_write_tokens, 0),
      COALESCE(call_stats.cost_usd, 0::numeric),
      COALESCE(plan_stats.plan_count, 0),
      plan_stats.latest_plan_id,
      plan_stats.latest_plan_approval_state,
      plan_stats.latest_plan_revision,
      r.execution_session_id,
      r.turn_id,
      r.runtime,
      r.provider_checkpoint_codec,
      r.provider_checkpoint_version,
      COALESCE(call_stats.provider_cost_usd, 0::numeric),
      COALESCE(call_stats.input_cost, 0::numeric),
      COALESCE(call_stats.output_cost, 0::numeric),
      COALESCE(call_stats.reasoning_cost, 0::numeric),
      COALESCE(call_stats.cache_read_cost, 0::numeric),
      COALESCE(call_stats.cache_write_cost, 0::numeric),
      r.workspace,
      r.rendered_spec #> '{workflow,verify}' IS NOT NULL
        AND COALESCE(r.rendered_spec #>> '{prompt,user}', '') = '',
      COALESCE(r.rendered_spec #>> '{permissions,mode}' = 'plan', false),
      (
        SELECT count(*)
        FROM public.captain_turn_requests request
        WHERE request.prompt_run_id = r.id AND request.state = 'pending'
      )
    FROM public.captain_prompt_runs r
    LEFT JOIN LATERAL (
      SELECT
        count(*)::bigint AS iteration_count,
        count(*) FILTER (WHERE i.state = 'succeeded')::bigint AS succeeded_iteration_count,
        count(*) FILTER (WHERE i.state = 'failed')::bigint AS failed_iteration_count
      FROM public.captain_prompt_run_iterations i
      WHERE i.prompt_run_id = r.id
    ) iteration_stats ON true
    LEFT JOIN LATERAL (
      SELECT i.*
      FROM public.captain_prompt_run_iterations i
      WHERE i.prompt_run_id = r.id
      ORDER BY i.iteration DESC, i.created_at DESC, i.id DESC
      LIMIT 1
    ) latest_iteration ON true
    LEFT JOIN LATERAL (
      SELECT
        count(*)::bigint AS model_call_count,
        COALESCE(sum(c.input_tokens), 0)::bigint AS input_tokens,
        COALESCE(sum(c.output_tokens), 0)::bigint AS output_tokens,
        COALESCE(sum(c.reasoning_tokens), 0)::bigint AS reasoning_tokens,
        COALESCE(sum(c.cache_read_tokens), 0)::bigint AS cache_read_tokens,
        COALESCE(sum(c.cache_write_tokens), 0)::bigint AS cache_write_tokens,
        COALESCE(sum(
          CASE
            WHEN c.provider_cost_usd > 0 THEN c.provider_cost_usd
            ELSE c.input_cost
              + c.output_cost
              + c.reasoning_cost
              + c.cache_read_cost
              + c.cache_write_cost
          END
        ) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cost_usd,
        COALESCE(sum(c.provider_cost_usd)
          FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS provider_cost_usd,
        COALESCE(sum(c.input_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS input_cost,
        COALESCE(sum(c.output_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS output_cost,
        COALESCE(sum(c.reasoning_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS reasoning_cost,
        COALESCE(sum(c.cache_read_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_read_cost,
        COALESCE(sum(c.cache_write_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_write_cost
      FROM public.captain_model_calls c
      WHERE c.prompt_run_id = r.id
    ) call_stats ON true
    LEFT JOIN LATERAL (
      SELECT
        count(*)::bigint AS plan_count,
        (array_agg(p.id ORDER BY p.created_at DESC, p.id DESC))[1] AS latest_plan_id,
        (array_agg(p.approval_state ORDER BY p.created_at DESC, p.id DESC))[1] AS latest_plan_approval_state,
        (array_agg(pr.revision ORDER BY p.created_at DESC, p.id DESC))[1] AS latest_plan_revision
      FROM public.captain_plans p
      LEFT JOIN LATERAL (
        SELECT revision.revision
        FROM public.captain_plan_revisions revision
        WHERE revision.plan_id = p.id
        ORDER BY revision.revision DESC, revision.created_at DESC, revision.id DESC
        LIMIT 1
      ) pr ON true
      WHERE p.source_prompt_run_id = r.id
    ) plan_stats ON true
    WHERE r.id = ANY(COALESCE(ids, ARRAY(SELECT run.id FROM public.captain_prompt_runs run)))
  SQL
}

# refresh recomputes the given runs' rows from rebuild, and skips the write
# (and so the change notification) for a row that is already current. A run
# that no longer exists has no row: the foreign key's cascade removed it.
#
# Locks like captain_session_overview_rebuild (88): a run without a row (new,
# or truncated by a crash) gets one first, then every row is locked in id
# order, and only then recomputed, so under READ COMMITTED the recompute's
# snapshot is taken after any concurrent refresh holding a row lock has
# committed and the last refresh to commit saw every committed write. The
# locks are on overview rows, not run rows, so a writer holding a run row
# never waits on a refresh; and a row lock lives on its tuple, so refreshing
# every run in one transaction takes no shared lock-table entry per run.
function "captain_prompt_run_overview_refresh" {
  schema = schema.public
  lang   = PLpgSQL
  arg "p_ids" {
    type = sql("uuid[]")
  }
  return   = void
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      ids uuid[];
    BEGIN
      ids := ARRAY(SELECT DISTINCT id FROM unnest(p_ids) AS id WHERE id IS NOT NULL ORDER BY id);
      IF cardinality(ids) = 0 THEN
        RETURN;
      END IF;
      -- The rows are NOT NULL throughout, so the row to lock is a computed one;
      -- the upsert below recomputes it under the lock.
      INSERT INTO public.captain_prompt_run_overview_rows
      SELECT * FROM public.captain_prompt_run_overview_rebuild(ARRAY(
        SELECT m.run_id FROM unnest(ids) AS m(run_id)
        WHERE NOT EXISTS (SELECT 1 FROM public.captain_prompt_run_overview_rows o WHERE o.id = m.run_id)
      )) ORDER BY id
      ON CONFLICT (id) DO NOTHING;
      PERFORM 1 FROM public.captain_prompt_run_overview_rows o
      WHERE o.id = ANY (ids) ORDER BY o.id FOR UPDATE;
      INSERT INTO public.captain_prompt_run_overview_rows AS o
      SELECT * FROM public.captain_prompt_run_overview_rebuild(ids) ORDER BY id
      ON CONFLICT (id) DO UPDATE SET (
        session_id, root_session_id, batch_id, parent_run_id, input_plan_id,
        input_plan_revision_id, origin, spec_profile, admission_key, rendered_spec,
        prompt_markdown, verification_markdown, phase, state, current_iteration,
        result_text, result_json, error, version, queued_at, started_at, finished_at,
        created_at, updated_at, iteration_count, succeeded_iteration_count,
        failed_iteration_count, latest_iteration_id, latest_iteration,
        latest_iteration_state, latest_iteration_feedback, latest_verification_result,
        latest_iteration_error, latest_iteration_started_at, latest_iteration_finished_at,
        model_call_count, input_tokens, output_tokens, reasoning_tokens,
        cache_read_tokens, cache_write_tokens, total_tokens, cost_usd, plan_count,
        latest_plan_id, latest_plan_approval_state, latest_plan_revision,
        execution_session_id, turn_id, runtime, provider_checkpoint_codec,
        provider_checkpoint_version, provider_cost_usd, input_cost, output_cost,
        reasoning_cost, cache_read_cost, cache_write_cost, workspace, verify_only,
        plan_mode, pending_turn_request_count
      ) = (
        EXCLUDED.session_id, EXCLUDED.root_session_id, EXCLUDED.batch_id, EXCLUDED.parent_run_id, EXCLUDED.input_plan_id,
        EXCLUDED.input_plan_revision_id, EXCLUDED.origin, EXCLUDED.spec_profile, EXCLUDED.admission_key, EXCLUDED.rendered_spec,
        EXCLUDED.prompt_markdown, EXCLUDED.verification_markdown, EXCLUDED.phase, EXCLUDED.state, EXCLUDED.current_iteration,
        EXCLUDED.result_text, EXCLUDED.result_json, EXCLUDED.error, EXCLUDED.version, EXCLUDED.queued_at, EXCLUDED.started_at, EXCLUDED.finished_at,
        EXCLUDED.created_at, EXCLUDED.updated_at, EXCLUDED.iteration_count, EXCLUDED.succeeded_iteration_count,
        EXCLUDED.failed_iteration_count, EXCLUDED.latest_iteration_id, EXCLUDED.latest_iteration,
        EXCLUDED.latest_iteration_state, EXCLUDED.latest_iteration_feedback, EXCLUDED.latest_verification_result,
        EXCLUDED.latest_iteration_error, EXCLUDED.latest_iteration_started_at, EXCLUDED.latest_iteration_finished_at,
        EXCLUDED.model_call_count, EXCLUDED.input_tokens, EXCLUDED.output_tokens, EXCLUDED.reasoning_tokens,
        EXCLUDED.cache_read_tokens, EXCLUDED.cache_write_tokens, EXCLUDED.total_tokens, EXCLUDED.cost_usd, EXCLUDED.plan_count,
        EXCLUDED.latest_plan_id, EXCLUDED.latest_plan_approval_state, EXCLUDED.latest_plan_revision,
        EXCLUDED.execution_session_id, EXCLUDED.turn_id, EXCLUDED.runtime, EXCLUDED.provider_checkpoint_codec,
        EXCLUDED.provider_checkpoint_version, EXCLUDED.provider_cost_usd, EXCLUDED.input_cost, EXCLUDED.output_cost,
        EXCLUDED.reasoning_cost, EXCLUDED.cache_read_cost, EXCLUDED.cache_write_cost, EXCLUDED.workspace, EXCLUDED.verify_only,
        EXCLUDED.plan_mode, EXCLUDED.pending_turn_request_count
      )
      WHERE ROW(o.*) IS DISTINCT FROM ROW(EXCLUDED.*);
    END;
  SQL
}

# Listeners re-read the run they are told about; the payload is the run id
# alone, so PostgreSQL folds one transaction's repeated changes to a run into
# one notification. refresh never rewrites an unchanged row, and the guard
# keeps any other identical rewrite silent too.
function "captain_prompt_run_overview_notify" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    BEGIN
      -- Row hooks registered on this table (90) see the run once its overview row
      -- has settled at commit (91), which a hook on captain_prompt_runs (a row
      -- trigger, fired during the statement) does not.
      PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP,
        ARRAY[NEW.id, NEW.session_id, NEW.root_session_id, NEW.id]);
      PERFORM pg_notify('captain_prompt_run_overview_change', NEW.id::text);
      RETURN NULL;
    END;
  SQL
}

# Crash recovery truncates UNLOGGED tables, and a commit only recomputes the
# runs it touched. Rebuilds up to batch_limit runs (all when NULL) that have
# no overview row, most recent first, and reports whether it rebuilt any.
# Callers repeat until it returns false so no single transaction holds row
# locks for the whole backfill; writers keep committing meanwhile, since
# refresh serializes per run.
function "captain_prompt_run_overview_ensure" {
  schema = schema.public
  lang   = PLpgSQL
  arg "batch_limit" {
    type    = integer
    default = sql("NULL::integer")
  }
  return   = boolean
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      missing uuid[];
    BEGIN
      IF batch_limit IS NOT NULL AND batch_limit < 1 THEN
        RAISE EXCEPTION 'captain_prompt_run_overview_ensure batch_limit must be positive, got %', batch_limit;
      END IF;
      missing := ARRAY(
        SELECT r.id FROM public.captain_prompt_runs r
        WHERE NOT EXISTS (SELECT 1 FROM public.captain_prompt_run_overview_rows o WHERE o.id = r.id)
        ORDER BY r.created_at DESC, r.id DESC
        LIMIT batch_limit
      );
      IF cardinality(missing) = 0 THEN
        RETURN false;
      END IF;
      PERFORM public.captain_prompt_run_overview_refresh(missing);
      RETURN true;
    END;
  SQL
}

# Only duration_seconds reads the clock; the rest are stored columns.
view "captain_prompt_run_overview" {
  schema  = schema.public
  comment = "Prompt-run control-plane state with iteration, plan, usage, provider-reported/list-price cost, and verification summaries, and the finished run's workspace record, read from the trigger-maintained captain_prompt_run_overview_rows."
  security {
    barrier = true
  }
  body = <<-SQL
    SELECT
      o.id,
      o.session_id,
      o.root_session_id,
      o.batch_id,
      o.parent_run_id,
      o.input_plan_id,
      o.input_plan_revision_id,
      o.origin,
      o.spec_profile,
      o.admission_key,
      o.rendered_spec,
      o.prompt_markdown,
      o.verification_markdown,
      o.phase,
      o.state,
      o.current_iteration,
      o.result_text,
      o.result_json,
      o.error,
      o.version,
      o.queued_at,
      o.started_at,
      o.finished_at,
      o.created_at,
      o.updated_at,
      CASE
        WHEN o.started_at IS NULL THEN NULL
        ELSE EXTRACT(EPOCH FROM COALESCE(o.finished_at, clock_timestamp()) - o.started_at)
      END AS duration_seconds,
      o.iteration_count,
      o.succeeded_iteration_count,
      o.failed_iteration_count,
      o.latest_iteration_id,
      o.latest_iteration,
      o.latest_iteration_state,
      o.latest_iteration_feedback,
      o.latest_verification_result,
      o.latest_iteration_error,
      o.latest_iteration_started_at,
      o.latest_iteration_finished_at,
      o.model_call_count,
      o.input_tokens,
      o.output_tokens,
      o.reasoning_tokens,
      o.cache_read_tokens,
      o.cache_write_tokens,
      o.total_tokens,
      o.cost_usd,
      o.plan_count,
      o.latest_plan_id,
      o.latest_plan_approval_state,
      o.latest_plan_revision,
      o.execution_session_id,
      o.turn_id,
      o.runtime,
      o.provider_checkpoint_codec,
      o.provider_checkpoint_version,
      o.provider_cost_usd,
      o.input_cost,
      o.output_cost,
      o.reasoning_cost,
      o.cache_read_cost,
      o.cache_write_cost,
      o.workspace
    FROM public.captain_prompt_run_overview_rows o
  SQL
}

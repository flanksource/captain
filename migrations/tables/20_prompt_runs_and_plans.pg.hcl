table "captain_prompt_runs" {
  schema = schema.public

  column "id" {
    null    = false
    type    = uuid
    default = sql("gen_random_uuid()")
  }
  column "session_id" {
    null = false
    type = uuid
  }
  column "turn_id" {
    null = true
    type = uuid
  }
  column "root_session_id" {
    null = false
    type = uuid
  }
  column "execution_session_id" {
    null = true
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
    null    = false
    type    = jsonb
    default = sql("'{}'::jsonb")
  }
  column "runtime" {
    null    = false
    type    = jsonb
    default = sql("'{}'::jsonb")
  }
  column "metadata" {
    null    = false
    type    = jsonb
    default = sql("'{}'::jsonb")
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
    null    = false
    type    = enum.captain_prompt_run_phase
    default = "queued"
  }
  column "state" {
    null    = false
    type    = enum.captain_prompt_run_state
    default = "pending"
  }
  column "current_iteration" {
    null    = false
    type    = integer
    default = 0
  }
  column "result_text" {
    null = true
    type = text
  }
  column "result_json" {
    null = true
    type = jsonb
  }
  column "approval_state" {
    null = true
    type = jsonb
  }
  # The run's durable workspace record (api.WorkspaceRecord): where it ran, the
  # worktree it was isolated in and what became of it, and what it committed.
  # Null until the run finishes, and for a run that reported no workspace.
  column "workspace" {
    null = true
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
  column "provider_checkpoint" {
    null = true
    type = bytea
  }
  column "error" {
    null = true
    type = text
  }
  # The process driving the run to completion: host, PID and the PID's start
  # time identify it (PIDs are recycled, start times are not), the token tells
  # two claims apart, and the heartbeat lets another host judge it. A run is
  # settled only by its driver, so these are what prove a run whose driver
  # exited first is orphaned rather than slow. Null for a run admitted before
  # ownership was recorded.
  column "owner_host_id" {
    null = true
    type = text
  }
  column "owner_pid" {
    null = true
    type = bigint
  }
  column "owner_started_at" {
    null = true
    type = timestamptz
  }
  column "owner_token" {
    null = true
    type = uuid
  }
  column "owner_heartbeat_at" {
    null = true
    type = timestamptz
  }
  column "version" {
    null    = false
    type    = bigint
    default = 0
  }
  column "queued_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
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
    null    = false
    type    = timestamptz
    default = sql("now()")
  }
  column "updated_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }

  primary_key {
    columns = [column.id]
  }

  foreign_key "captain_prompt_runs_session_id_fkey" {
    columns     = [column.session_id]
    ref_columns = [table.captain_sessions.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "captain_prompt_runs_turn_id_fkey" {
    columns     = [column.turn_id]
    ref_columns = [table.captain_turns.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "captain_prompt_runs_root_session_id_fkey" {
    columns     = [column.root_session_id]
    ref_columns = [table.captain_sessions.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }
  foreign_key "captain_prompt_runs_execution_session_id_fkey" {
    columns     = [column.execution_session_id]
    ref_columns = [table.captain_sessions.column.id]
    on_update   = NO_ACTION
    on_delete   = SET_NULL
  }
  foreign_key "captain_prompt_runs_parent_run_id_fkey" {
    columns     = [column.parent_run_id]
    ref_columns = [table.captain_prompt_runs.column.id]
    on_update   = NO_ACTION
    on_delete   = SET_NULL
  }
  foreign_key "captain_prompt_runs_input_plan_id_fkey" {
    deferrable  = INITIALLY_DEFERRED
    columns     = [column.input_plan_id]
    ref_columns = [table.captain_plans.column.id]
    on_update   = NO_ACTION
    on_delete   = NO_ACTION
  }
  foreign_key "captain_prompt_runs_input_plan_revision_id_fkey" {
    deferrable  = INITIALLY_DEFERRED
    columns = [
      column.input_plan_id,
      column.input_plan_revision_id,
    ]
    ref_columns = [
      table.captain_plan_revisions.column.plan_id,
      table.captain_plan_revisions.column.id,
    ]
    on_update = NO_ACTION
    on_delete = NO_ACTION
  }

  # One conversation cannot have two runs in flight — a second run against the
  # same session would interleave turns into one transcript. A session
  # aggregate root can: two runs against one root are two separate operations
  # on the same subject, which a dispatcher may deliberately run in parallel.
  index "captain_prompt_runs_active_session_key" {
    unique  = true
    columns = [column.session_id]
    where   = "state = ANY (ARRAY['pending'::captain_prompt_run_state, 'running'::captain_prompt_run_state, 'waiting'::captain_prompt_run_state])"
  }
  index "captain_prompt_runs_admission_key" {
    unique  = true
    columns = [column.admission_key]
    where   = "admission_key IS NOT NULL"
  }
  # The partial active key above covers only live runs; the session overview's
  # per-session run count and the lifecycle projection's latest-run lookup scan
  # every run of a session.
  index "captain_prompt_runs_session_created_idx" {
    columns = [column.session_id, column.created_at]
  }
  # Hosts resolve a session write to its aggregate's runs through
  # root_session_id (gavel's todo-session lookup runs on every captain_sessions
  # write); unindexed, each of those was a sequential scan of every run.
  index "captain_prompt_runs_root_session_id_idx" {
    columns = [column.root_session_id]
  }
  index "captain_prompt_runs_batch_id_idx" {
    columns = [column.batch_id]
  }
  index "captain_prompt_runs_execution_session_id_idx" {
    columns = [column.execution_session_id]
  }
  index "captain_prompt_runs_parent_run_id_idx" {
    columns = [column.parent_run_id]
  }
  index "captain_prompt_runs_input_plan_id_idx" {
    columns = [column.input_plan_id]
  }
  index "captain_prompt_runs_state_idx" {
    columns = [column.state, column.phase, column.updated_at]
  }
  # The orphan sweep reads only runs a driver is still meant to be settling.
  index "captain_prompt_runs_driven_idx" {
    columns = [column.queued_at]
    where   = "state = ANY (ARRAY['pending'::captain_prompt_run_state, 'running'::captain_prompt_run_state])"
  }
  index "captain_prompt_runs_turn_id_idx" {
    columns = [column.turn_id]
  }

  check "captain_prompt_runs_iteration_nonnegative" {
    expr = "current_iteration >= 0"
  }
  check "captain_prompt_runs_version_nonnegative" {
    expr = "version >= 0"
  }
  check "captain_prompt_runs_parent_not_self" {
    expr = "parent_run_id IS NULL OR parent_run_id <> id"
  }
  check "captain_prompt_runs_input_plan_revision_has_plan" {
    expr = "input_plan_revision_id IS NULL OR input_plan_id IS NOT NULL"
  }
  check "captain_prompt_runs_time_order" {
    expr = "(started_at IS NULL OR started_at >= queued_at) AND (finished_at IS NULL OR (started_at IS NOT NULL AND finished_at >= started_at))"
  }
  check "captain_prompt_runs_provider_checkpoint" {
    expr = "(provider_checkpoint IS NULL AND provider_checkpoint_codec IS NULL AND provider_checkpoint_version IS NULL) OR (provider_checkpoint IS NOT NULL AND length(btrim(provider_checkpoint_codec)) > 0 AND provider_checkpoint_version > 0)"
  }
}

table "captain_prompt_run_iterations" {
  schema = schema.public

  column "id" {
    null    = false
    type    = uuid
    default = sql("gen_random_uuid()")
  }
  column "prompt_run_id" {
    null = false
    type = uuid
  }
  column "iteration" {
    null = false
    type = integer
  }
  column "state" {
    null    = false
    type    = enum.captain_prompt_run_iteration_state
    default = "pending"
  }
  column "request" {
    null    = false
    type    = jsonb
    default = sql("'{}'::jsonb")
  }
  column "feedback" {
    null = true
    type = text
  }
  column "verification_result" {
    null = true
    type = jsonb
  }
  column "error" {
    null = true
    type = text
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
    null    = false
    type    = timestamptz
    default = sql("now()")
  }
  column "updated_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }

  primary_key {
    columns = [column.id]
  }

  foreign_key "captain_prompt_run_iterations_prompt_run_id_fkey" {
    columns     = [column.prompt_run_id]
    ref_columns = [table.captain_prompt_runs.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }

  index "captain_prompt_run_iterations_run_iteration_key" {
    unique  = true
    columns = [column.prompt_run_id, column.iteration]
  }
  index "captain_prompt_run_iterations_run_id_key" {
    unique  = true
    columns = [column.prompt_run_id, column.id]
  }
  index "captain_prompt_run_iterations_state_idx" {
    columns = [column.state, column.updated_at]
  }

  check "captain_prompt_run_iterations_iteration_nonnegative" {
    expr = "iteration >= 0"
  }
  check "captain_prompt_run_iterations_time_order" {
    expr = "finished_at IS NULL OR (started_at IS NOT NULL AND finished_at >= started_at)"
  }
}

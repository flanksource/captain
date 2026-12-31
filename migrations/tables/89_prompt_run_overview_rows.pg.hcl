table "captain_prompt_run_overview_rows" {
  schema   = schema.public
  unlogged = true
  comment  = "Trigger-maintained, crash-truncated prompt-run overview rows; read through captain_prompt_run_overview and rebuilt by captain_prompt_run_overview_ensure()."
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

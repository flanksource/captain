-- phase: post

-- Remove the retired delivery queue and every producer attached by earlier
-- Captain migrations. These statements also make upgrades reclaim existing
-- outbox storage instead of merely omitting the table from fresh installs.
DROP TABLE IF EXISTS captain_outbox;

DROP TRIGGER IF EXISTS captain_sessions_emit_after ON captain_sessions;
DROP TRIGGER IF EXISTS captain_session_processes_emit_after ON captain_session_processes;
DROP TRIGGER IF EXISTS captain_prompt_runs_emit_after ON captain_prompt_runs;
DROP TRIGGER IF EXISTS captain_prompt_run_iterations_emit_after ON captain_prompt_run_iterations;
DROP TRIGGER IF EXISTS captain_plans_emit_after ON captain_plans;
DROP TRIGGER IF EXISTS captain_plan_revisions_emit_after ON captain_plan_revisions;
DROP TRIGGER IF EXISTS captain_turns_emit_after ON captain_turns;
DROP TRIGGER IF EXISTS captain_model_calls_emit_after ON captain_model_calls;
DROP TRIGGER IF EXISTS captain_messages_emit_after ON captain_messages;
DROP TRIGGER IF EXISTS captain_events_emit_after ON captain_events;
DROP TRIGGER IF EXISTS captain_turn_requests_emit_after ON captain_turn_requests;
DROP TRIGGER IF EXISTS captain_artifacts_emit_after ON captain_artifacts;
DROP TRIGGER IF EXISTS captain_session_sources_emit_after ON captain_session_sources;

DROP FUNCTION IF EXISTS captain_emit_session_change();
DROP FUNCTION IF EXISTS captain_notify_outbox();

-- phase: post

-- Maintenance is deferred to commit: source tables only queue the runs
-- they touched. A re-run of this script must not resurrect the immediate,
-- in-transaction maintenance it used to install, which held a run's row and
-- overview row locks until commit and deadlocked writers that never waited on
-- each other before.
DROP TRIGGER IF EXISTS captain_prompt_runs_overview_insert_after ON public.captain_prompt_runs;
DROP TRIGGER IF EXISTS captain_prompt_runs_overview_update_after ON public.captain_prompt_runs;
DROP TRIGGER IF EXISTS captain_prompt_run_iterations_overview_insert_after ON public.captain_prompt_run_iterations;
DROP TRIGGER IF EXISTS captain_prompt_run_iterations_overview_update_after ON public.captain_prompt_run_iterations;
DROP TRIGGER IF EXISTS captain_prompt_run_iterations_overview_delete_after ON public.captain_prompt_run_iterations;
DROP TRIGGER IF EXISTS captain_model_calls_overview_insert_after ON public.captain_model_calls;
DROP TRIGGER IF EXISTS captain_model_calls_overview_update_after ON public.captain_model_calls;
DROP TRIGGER IF EXISTS captain_model_calls_overview_delete_after ON public.captain_model_calls;
DROP TRIGGER IF EXISTS captain_plans_overview_insert_after ON public.captain_plans;
DROP TRIGGER IF EXISTS captain_plans_overview_update_after ON public.captain_plans;
DROP TRIGGER IF EXISTS captain_plans_overview_delete_after ON public.captain_plans;
DROP TRIGGER IF EXISTS captain_plan_revisions_overview_insert_after ON public.captain_plan_revisions;
DROP TRIGGER IF EXISTS captain_plan_revisions_overview_update_after ON public.captain_plan_revisions;
DROP TRIGGER IF EXISTS captain_plan_revisions_overview_delete_after ON public.captain_plan_revisions;
DROP TRIGGER IF EXISTS captain_turn_requests_overview_insert_after ON public.captain_turn_requests;
DROP TRIGGER IF EXISTS captain_turn_requests_overview_update_after ON public.captain_turn_requests;
DROP TRIGGER IF EXISTS captain_turn_requests_overview_delete_after ON public.captain_turn_requests;

-- CASCADE: only triggers reference these, possibly under names an earlier
-- draft of this script used.
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_runs() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_iterations() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_plans() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_plan_revisions() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_turn_requests() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_track_model_calls() CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_apply_call_deltas(public.captain_model_calls[], public.captain_model_calls[]) CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_call_deltas(public.captain_model_calls[], public.captain_model_calls[]) CASCADE;
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_lock(uuid[]) CASCADE;

-- Superseded by the overload that takes a batch limit.
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_ensure();

-- Only backfill missing rows on upgrade. Changes to the meaning of a column
-- must ship their own rebuild migration.
SELECT public.captain_prompt_run_overview_ensure(NULL);

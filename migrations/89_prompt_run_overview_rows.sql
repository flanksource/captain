-- phase: post
-- dependsOn: 90_row_hooks.sql

-- captain_prompt_run_overview used to evaluate four correlated LATERAL
-- aggregates per run (iterations, the latest iteration, model-call usage and
-- plans) behind a security barrier, so every reader paid for them on every run
-- it touched. The aggregates now live in captain_prompt_run_overview_rows, one
-- row per run recomputed at commit for every run a transaction touched (91
-- queues and flushes them), and the view only adds the values that depend on
-- the clock.
--
-- captain_prompt_run_overview_rebuild() is the single definition of a row:
-- refresh upserts what it returns. The table, functions and view are declared in
-- 89_prompt_run_overview_rows.pg.hcl.
--
-- The table is UNLOGGED: it is derived state and a crash truncates it. Until
-- captain_prompt_run_overview_ensure() rebuilds it, every commit that touches
-- a run recomputes that run's missing row from source, so writers keep working
-- and each row they leave behind is exact.

-- UNLOGGED is not expressible in HCL. A no-op once the table is unlogged.
ALTER TABLE public.captain_prompt_run_overview_rows SET UNLOGGED;

-- Maintenance is deferred to commit (91): source tables only queue the runs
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

DROP TRIGGER IF EXISTS captain_prompt_run_overview_rows_notify_insert_after ON public.captain_prompt_run_overview_rows;
CREATE TRIGGER captain_prompt_run_overview_rows_notify_insert_after
AFTER INSERT ON public.captain_prompt_run_overview_rows
FOR EACH ROW EXECUTE FUNCTION public.captain_prompt_run_overview_notify();

DROP TRIGGER IF EXISTS captain_prompt_run_overview_rows_notify_update_after ON public.captain_prompt_run_overview_rows;
CREATE TRIGGER captain_prompt_run_overview_rows_notify_update_after
AFTER UPDATE ON public.captain_prompt_run_overview_rows
FOR EACH ROW
WHEN (OLD.* IS DISTINCT FROM NEW.*)
EXECUTE FUNCTION public.captain_prompt_run_overview_notify();

-- Superseded by the overload that takes a batch limit.
DROP FUNCTION IF EXISTS public.captain_prompt_run_overview_ensure();

-- A first apply populates the table, and a re-run of this script brings every
-- row up to date with the current definition. Edit this script when the
-- definition in 89_prompt_run_overview_rows.pg.hcl changes, so that it re-runs.
SELECT public.captain_prompt_run_overview_refresh(ARRAY(SELECT id FROM public.captain_prompt_runs));

-- Internal functions are not PostgREST RPC endpoints.
REVOKE ALL ON FUNCTION public.captain_prompt_run_overview_rebuild(uuid[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_prompt_run_overview_refresh(uuid[]) FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_prompt_run_overview_notify() FROM PUBLIC;
REVOKE ALL ON FUNCTION public.captain_prompt_run_overview_ensure(integer) FROM PUBLIC;

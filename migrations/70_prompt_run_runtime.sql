-- phase: post

UPDATE public.captain_prompt_runs
SET
  runtime = CASE
    WHEN jsonb_typeof(rendered_spec -> 'runtime') = 'object' THEN rendered_spec -> 'runtime'
    ELSE jsonb_strip_nulls(jsonb_build_object(
      'mode', 'run',
      'resolved', jsonb_strip_nulls(jsonb_build_object(
        'backend', NULLIF(rendered_spec ->> 'backend', ''),
        'model', NULLIF(rendered_spec ->> 'model', ''),
        'effort', NULLIF(COALESCE(
          rendered_spec #>> '{config,effort}',
          rendered_spec #>> '{input,effort}'
        ), '')
      ))
    ))
  END,
  rendered_spec = rendered_spec - 'runtime'
WHERE runtime = '{}'::jsonb
  AND (
    jsonb_typeof(rendered_spec -> 'runtime') = 'object'
    OR NULLIF(rendered_spec ->> 'backend', '') IS NOT NULL
    OR NULLIF(rendered_spec ->> 'model', '') IS NOT NULL
  );

REVOKE ALL ON FUNCTION public.captain_set_prompt_run_state() FROM PUBLIC;

-- phase: pre

DO $$
BEGIN
  IF to_regtype('public.captain_turn_request_kind') IS NOT NULL THEN
    ALTER TYPE public.captain_turn_request_kind ADD VALUE IF NOT EXISTS 'prompt';
  END IF;
END
$$;

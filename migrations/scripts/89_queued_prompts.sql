-- Move pre-release rows out of the approval and session request projection.
WITH moved AS (
  DELETE FROM public.captain_turn_requests WHERE kind::text = 'prompt'
  RETURNING *
)
INSERT INTO public.captain_queued_prompts
  (id, session_id, turn_id, idempotency_key, request, state, version, expires_at, created_at)
SELECT id, session_id, turn_id, idempotency_key,
  -- Older workers wrote the user message before starting the provider. Only
  -- reclaim that exact input, never an unrelated message with the same ID.
  CASE WHEN state::text = 'pending' AND response->>'claim' = 'queue' AND EXISTS (
         SELECT 1 FROM public.captain_messages m
         WHERE m.session_id = moved.session_id AND m.provider_message_id = moved.request->'messages'->0->>'id'
           AND m.role = 'user' AND m.parts = moved.request->'messages'->0->'parts'
       ) THEN request || '{"alreadyRecorded":true}'::jsonb
       ELSE request END,
  -- Older workers marked delivery at admission, before provider receipt.
  CASE WHEN state::text = 'delivered' OR (state::text = 'pending' AND response->>'claim' = 'steer') THEN 'unresolved'
       ELSE state::text END,
  version, expires_at, created_at
FROM moved;

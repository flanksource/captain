view "captain_session_transcript" {
  schema  = schema.public
  comment = "Message rows for the SessionInspector transcript tab; order by sequence through PostgREST."
  security {
    barrier = true
  }
  body = <<-SQL
    SELECT
      m.id,
      m.session_id,
      m.turn_id,
      m.model_call_id,
      m.provider_message_id,
      m.sequence,
      m.role,
      m.parts,
      m.raw,
      m.schema_version,
      m.occurred_at,
      m.recorded_at,
      c.model,
      c.provider AS model_provider,
      c.mode AS model_mode,
      c.effort,
      c.status AS model_call_status,
      m.source_line
    FROM public.captain_messages m
    LEFT JOIN public.captain_model_calls c ON c.id = m.model_call_id
  SQL
}

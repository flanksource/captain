table "captain_queued_prompts" {
  schema = schema.public
  column "id" {
    null = false
    type = uuid
  }
  column "session_id" {
    null = false
    type = uuid
  }
  column "turn_id" {
    null = true
    type = uuid
  }
  column "idempotency_key" {
    null = false
    type = text
  }
  column "request" {
    null = false
    type = jsonb
  }
  column "state" {
    null = false
    type = text
  }
  column "version" {
    null = false
    type = bigint
    default = 0
  }
  column "expires_at" {
    null = false
    type = timestamptz
  }
  column "created_at" {
    null = false
    type = timestamptz
    default = sql("now()")
  }
  primary_key {
    columns = [column.id]
  }
  foreign_key "captain_queued_prompts_session_id_fkey" {
    columns     = [column.session_id]
    ref_columns = [table.captain_sessions.column.id]
    on_delete   = CASCADE
  }
  index "captain_queued_prompts_message" {
    unique  = true
    columns = [column.session_id, column.idempotency_key]
  }
  index "captain_queued_prompts_pending" {
    columns = [column.session_id, column.created_at, column.id]
    where   = "state = ANY (ARRAY['pending'::text, 'accepted'::text])"
  }
  check "captain_queued_prompts_state" {
    expr = "state IN ('pending', 'unresolved', 'accepted', 'delivered', 'expired', 'cancelled')"
  }
}

# Session transcripts live in the transcript object store, not in Postgres.
# This row is the pointer to one session's current transcript generation and
# the facts other tables and hosts query without reading the transcript.
table "captain_session_transcripts" {
  schema = schema.public

  column "session_id" {
    null = false
    type = uuid
  }
  # Empty until the first transcript write; readers then fall back to the
  # legacy captain_messages rows.
  column "generation" {
    null    = false
    type    = text
    default = ""
  }
  # Object names of the generation's chunks, in append order.
  column "chunks" {
    null    = false
    type    = jsonb
    default = sql("'[]'::jsonb")
  }
  column "message_count" {
    null    = false
    type    = bigint
    default = 0
  }
  column "tool_call_count" {
    null    = false
    type    = bigint
    default = 0
  }
  column "stored_bytes" {
    null    = false
    type    = bigint
    default = 0
  }
  column "last_message_at" {
    null = true
    type = timestamptz
  }
  # The latest asking StructuredOutput and the user replies after it, for
  # hosts that resume a run parked on an ask (see TranscriptAskState).
  column "ask_state" {
    null = true
    type = jsonb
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
    columns = [column.session_id]
  }

  foreign_key "captain_session_transcripts_session_id_fkey" {
    columns     = [column.session_id]
    ref_columns = [table.captain_sessions.column.id]
    on_update   = NO_ACTION
    on_delete   = CASCADE
  }

  check "captain_session_transcripts_counts_nonnegative" {
    expr = "message_count >= 0 AND tool_call_count >= 0 AND stored_bytes >= 0"
  }
}

# Object prefixes no transcript row points at any more: a deleted session's
# transcript, or a generation a compaction replaced. A sweep deletes them from
# the object store once readers that resolved the old pointer have finished.
table "captain_transcript_garbage" {
  schema = schema.public

  column "prefix" {
    null = false
    type = text
  }
  column "created_at" {
    null    = false
    type    = timestamptz
    default = sql("now()")
  }

  primary_key {
    columns = [column.prefix]
  }

  index "captain_transcript_garbage_created_at_idx" {
    columns = [column.created_at]
  }
}

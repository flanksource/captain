# Keying on the transaction keeps concurrent transactions from ever touching
# each other's queue rows, and ON CONFLICT DO NOTHING folds one transaction's
# repeated writes to a session or run into one entry, so a 10,000-message
# ingest recomputes its session once. Rows live only for their transaction:
# the flush deletes them, a rollback discards them, and being UNLOGGED costs
# nothing because a crash also ends every transaction that wrote one.
table "captain_overview_pending" {
  schema   = schema.public
  unlogged = true
  comment  = "Sessions and prompt runs the current transaction touched, flushed into their overview rows at commit."
  column "txid" {
    null = false
    type = sql("xid8")
  }
  column "kind" {
    null = false
    type = text
  }
  column "id" {
    null = false
    type = uuid
  }

  primary_key {
    columns = [column.txid, column.kind, column.id]
  }

  check "captain_overview_pending_kind" {
    expr = "kind IN ('session', 'prompt_run')"
  }
}

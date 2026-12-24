# The tables a hook may be registered on; keep captain_row_hooks_target_table
# in 23_row_hooks.pg.hcl in step. A source table added here gets its dispatch
# trigger below, and captain_dispatch_row_hooks() needs a branch reading its
# identity. The two overview tables (88, 89) are dispatched by their own
# notify triggers instead, which fire only when a rendered column changed and
# after the statement-level triggers have settled the row.
function "captain_row_hook_tables" {
  schema     = schema.public
  lang       = SQL
  return     = sql("text[]")
  volatility = IMMUTABLE
  body       = <<-SQL
    SELECT ARRAY['captain_sessions', 'captain_prompt_runs', 'captain_turn_requests', 'captain_prompt_run_iterations',
                 'captain_session_overview_rows', 'captain_prompt_run_overview_rows'];
  SQL
}

# The stored form of a hook: schema-qualified and quoted, so it resolves to
# the same function whatever search_path the writing session has.
function "captain_row_hook_name" {
  schema = schema.public
  lang   = SQL
  arg "p_hook" {
    type = sql("regprocedure")
  }
  return     = text
  volatility = STABLE
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    SELECT format('%I.%I(%s)', n.nspname, p.proname, oidvectortypes(p.proargtypes))
      FROM pg_catalog.pg_proc p
      JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
     WHERE p.oid = p_hook;
  SQL
}

# captain_register_row_hook is the only writer of captain_row_hooks. It
# refuses a hook it could not call: a table without hook support, a function
# of another signature or result, or no owner (a missing function already
# fails the regprocedure cast). Registering the same hook again only updates
# its owner.
function "captain_register_row_hook" {
  schema = schema.public
  lang   = PLpgSQL
  arg "p_target_table" {
    type = text
  }
  arg "p_hook" {
    type = sql("regprocedure")
  }
  arg "p_owner" {
    type = text
  }
  return = void
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      hook pg_catalog.pg_proc%ROWTYPE;
    BEGIN
      IF p_target_table IS NULL OR NOT p_target_table = ANY (public.captain_row_hook_tables()) THEN
        RAISE EXCEPTION 'unsupported row hook table "%"; supported: %', p_target_table,
          array_to_string(public.captain_row_hook_tables(), ', ')
          USING ERRCODE = 'invalid_parameter_value';
      END IF;
      IF p_owner IS NULL OR btrim(p_owner) = '' THEN
        RAISE EXCEPTION 'row hook owner is required' USING ERRCODE = 'invalid_parameter_value';
      END IF;
      IF p_hook IS NULL THEN
        RAISE EXCEPTION 'row hook function is required' USING ERRCODE = 'invalid_parameter_value';
      END IF;

      SELECT * INTO hook FROM pg_catalog.pg_proc WHERE oid = p_hook;
      IF hook.prokind <> 'f' THEN
        RAISE EXCEPTION 'row hook % is not a function', p_hook USING ERRCODE = 'wrong_object_type';
      END IF;
      IF oidvectortypes(hook.proargtypes) <> 'text, text, uuid, uuid, uuid, uuid' THEN
        RAISE EXCEPTION 'row hook % must take (text, text, uuid, uuid, uuid, uuid)', p_hook
          USING ERRCODE = 'datatype_mismatch';
      END IF;
      IF hook.prorettype <> 'void'::regtype OR hook.proretset THEN
        RAISE EXCEPTION 'row hook % must return void, not %', p_hook, format_type(hook.prorettype, NULL)
          USING ERRCODE = 'datatype_mismatch';
      END IF;

      INSERT INTO public.captain_row_hooks (target_table, hook_function, owner)
      VALUES (p_target_table, public.captain_row_hook_name(p_hook), btrim(p_owner))
      ON CONFLICT (target_table, hook_function) DO UPDATE SET owner = EXCLUDED.owner;
    END;
  SQL
}

# p_hook is text, not regprocedure, so a host can still remove a hook whose
# function it has already dropped -- the state in which every write to the
# table fails -- by naming it exactly as captain_row_hooks stores it.
function "captain_unregister_row_hook" {
  schema = schema.public
  lang   = PLpgSQL
  arg "p_target_table" {
    type = text
  }
  arg "p_hook" {
    type = text
  }
  return = void
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      hook_name text := COALESCE(public.captain_row_hook_name(to_regprocedure(p_hook)), p_hook);
    BEGIN
      DELETE FROM public.captain_row_hooks
       WHERE target_table = p_target_table
         AND hook_function = hook_name;
      IF NOT FOUND THEN
        RAISE EXCEPTION 'row hook % on % is not registered', hook_name, p_target_table
          USING ERRCODE = 'undefined_object';
      END IF;
    END;
  SQL
}

# Calls every hook registered for p_table, in hook name order, with one
# identity (id, session, root, prompt run). A hook whose function has since
# been dropped fails the write loudly rather than silently skipping the host.
function "captain_call_row_hooks" {
  schema = schema.public
  lang   = PLpgSQL
  arg "p_table" {
    type = text
  }
  arg "p_op" {
    type = text
  }
  arg "p_identity" {
    type = sql("uuid[]")
  }
  return = void
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      hook record;
    BEGIN
      FOR hook IN
        SELECT h.hook_function, h.owner, format('%I.%I', n.nspname, p.proname) AS callee
          FROM public.captain_row_hooks h
          LEFT JOIN pg_catalog.pg_proc p ON p.oid = to_regprocedure(h.hook_function)
          LEFT JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
         WHERE h.target_table = p_table
         ORDER BY h.hook_function
      LOOP
        IF hook.callee IS NULL THEN
          RAISE EXCEPTION 'row hook % on % (owner %) no longer exists', hook.hook_function, p_table, hook.owner
            USING ERRCODE = 'undefined_function',
                  HINT = format('Recreate the function or run captain_unregister_row_hook(%L, %L).', p_table, hook.hook_function);
        END IF;
        EXECUTE format('SELECT %s($1, $2, $3, $4, $5, $6)', hook.callee)
          USING p_table, p_op, p_identity[1], p_identity[2], p_identity[3], p_identity[4];
      END LOOP;
    END;
  SQL
}

# SECURITY DEFINER so hooks run as the schema owner, as a trigger a host owned
# would, whatever role issues the write. A table with no hook registered pays
# one primary-key EXISTS probe per row: a trigger WHEN clause cannot read
# another table, so the registry cannot gate the trigger itself. Each table's
# identity is read in its own branch, as 85 does, so a column reference is
# only ever planned against the row type that has it.
function "captain_dispatch_row_hooks" {
  schema   = schema.public
  lang     = PLpgSQL
  return   = trigger
  security = DEFINER
  config_params {
    search_path = "pg_catalog, public"
  }
  body = <<-SQL
    DECLARE
      old_identity uuid[];
      new_identity uuid[];
    BEGIN
      IF NOT EXISTS (SELECT 1 FROM public.captain_row_hooks WHERE target_table = TG_TABLE_NAME) THEN
        RETURN NULL;
      END IF;
      CASE TG_TABLE_NAME
        WHEN 'captain_sessions' THEN
          IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.id, COALESCE(OLD.root_session_id, OLD.id), NULL]; END IF;
          IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL]; END IF;
        WHEN 'captain_prompt_runs' THEN
          IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.session_id, OLD.root_session_id, OLD.id]; END IF;
          IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.session_id, NEW.root_session_id, NEW.id]; END IF;
        WHEN 'captain_turn_requests' THEN
          IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.session_id, NULL, OLD.prompt_run_id]; END IF;
          IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.session_id, NULL, NEW.prompt_run_id]; END IF;
        WHEN 'captain_prompt_run_iterations' THEN
          IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, NULL, NULL, OLD.prompt_run_id]; END IF;
          IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NULL, NULL, NEW.prompt_run_id]; END IF;
      END CASE;
      IF old_identity IS NOT NULL THEN
        PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP, old_identity);
      END IF;
      IF new_identity IS NOT NULL AND new_identity IS DISTINCT FROM old_identity THEN
        PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP, new_identity);
      END IF;
      RETURN NULL;
    END;
  SQL
}

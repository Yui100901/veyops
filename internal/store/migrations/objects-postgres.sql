select replace(line,quote_ident(current_schema())||'.','') from (
    select 'view:'||relname||':'||coalesce(array_to_string(reloptions,','),'')||':'||pg_get_viewdef(c.oid) as line
    from pg_class c join pg_namespace n on n.oid=c.relnamespace
    where n.nspname=current_schema() and c.relkind in ('v','m')
    union all select 'trigger:'||t.tgenabled::text||':'||pg_get_triggerdef(t.oid)
    from pg_trigger t join pg_class c on c.oid=t.tgrelid join pg_namespace n on n.oid=c.relnamespace
    where n.nspname=current_schema() and not t.tgisinternal
    union all select 'function:'||pg_get_functiondef(p.oid)
    from pg_proc p join pg_namespace n on n.oid=p.pronamespace
    where n.nspname=current_schema() and p.proname like 'node_%'
) objects order by line collate "C"

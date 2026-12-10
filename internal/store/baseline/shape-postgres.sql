SELECT line FROM (
 SELECT 'col:'||c.relname||':'||a.attname||':'||format_type(a.atttypid,a.atttypmod)||':'||a.attnotnull::text||':'||coalesce(pg_get_expr(d.adbin,d.adrelid),'') AS line
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON c.oid=a.attrelid
 LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum
 WHERE n.nspname=current_schema() AND c.relkind='r' AND c.relname<>'goose_db_version' AND a.attnum>0 AND NOT a.attisdropped
 UNION ALL SELECT 'key:'||c.relname||':'||k.conname||':'||pg_get_constraintdef(k.oid)
 FROM pg_constraint k JOIN pg_class c ON k.conrelid=c.oid JOIN pg_namespace n ON c.relnamespace=n.oid
 WHERE n.nspname=current_schema() AND c.relname<>'goose_db_version' AND k.contype IN ('c','p','u','f','x')
 UNION ALL SELECT 'idx:'||i.indexname||':'||replace(i.indexdef,quote_ident(current_schema())||'.','')
 FROM pg_indexes i WHERE i.schemaname=current_schema() AND i.tablename<>'goose_db_version'
) shape ORDER BY line COLLATE "C"

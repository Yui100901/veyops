SELECT type || ':' || name || ':' || sql FROM sqlite_schema
WHERE name NOT LIKE 'sqlite_%' AND name != 'goose_db_version' AND sql IS NOT NULL
ORDER BY type COLLATE BINARY, name COLLATE BINARY

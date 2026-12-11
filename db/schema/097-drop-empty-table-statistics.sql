-- 029 ran ANALYZE on new, empty databases too, and the planner keeps what
-- it found until the next ANALYZE: that their tables are empty, and that
-- messages_fts_data holds FTS5's 2 initial rows. FTS5 deletes each segment it
-- merges (every few writes) by a rowid range of messages_fts_data, which,
-- planned for 2 rows, scans the whole index: in a 2 GB database, a quarter
-- of a second each time. Without statistics the planner assumes big tables.
-- FTS5's shadow tables are always looked up by key, and need none.
DELETE FROM sqlite_stat1
WHERE tbl LIKE 'messages\_fts\_%' ESCAPE '\' OR stat = '0' OR stat LIKE '0 %';

-- A connection keeps the row counts it loaded for tables whose statistics
-- are gone until it reloads its schema: the others when they see the schema
-- change, this one when told to.
CREATE TABLE reload_schema (x);
DROP TABLE reload_schema;
PRAGMA writable_schema = RESET;

-- When a conversation was pinned to the top of the drawer; NULL when unpinned.
-- Archiving clears it.
ALTER TABLE conversations ADD COLUMN pinned_at DATETIME;

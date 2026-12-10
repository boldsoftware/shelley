-- Where a conversation was transferred to: the URL of its copy on another
-- Shelley. Set (with archived) by POST /api/conversation/<id>/moved, so
-- clients showing it can follow; unarchiving clears it.
ALTER TABLE conversations ADD COLUMN moved_to TEXT;

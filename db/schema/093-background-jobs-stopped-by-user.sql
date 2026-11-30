-- A job the user stopped (POST .../background-jobs/<id>/kill) says so in its
-- exit notice, so the agent doesn't restart it.
ALTER TABLE background_jobs ADD COLUMN stopped_by_user BOOLEAN NOT NULL DEFAULT FALSE;

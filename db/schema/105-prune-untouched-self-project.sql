-- Workspace mode seeded a Self project on every VM it enabled. Remove it
-- (and its profile, which cascades to profile_projects) when it was never
-- used or customized, and shift later projects' positions down by 1.
UPDATE profile_projects
SET position = position - 1
WHERE position > (SELECT position FROM profile_projects WHERE profile = 'Self')
  AND EXISTS (
      SELECT 1 FROM profiles
      WHERE name = 'Self'
        AND NOT is_default
        AND NOT EXISTS (SELECT 1 FROM builtin_profiles WHERE name = 'Self')
        AND EXISTS (
            SELECT 1 FROM profile_projects
            WHERE profile = 'Self'
              AND instructions = 'Customize, maintain, and improve Shelley, this coding agent.'
              AND actions = '[]'
              AND cwd LIKE '%/.config/shelley/shelley-customization'
        )
        AND NOT EXISTS (
            SELECT 1 FROM conversations
            WHERE json_valid(conversation_options)
              AND json_extract(conversation_options, '$.profile') = 'Self'
        )
        AND NOT EXISTS (SELECT 1 FROM profile_repos WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM profile_vms WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM profile_base_vms WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM profile_exe_tags WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM profile_pages WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM profile_commit_identities WHERE profile = 'Self')
        AND NOT EXISTS (SELECT 1 FROM action_runs WHERE profile = 'Self')
  );

DELETE FROM profiles
WHERE name = 'Self'
  AND NOT is_default
  AND NOT EXISTS (SELECT 1 FROM builtin_profiles WHERE name = 'Self')
  AND EXISTS (
      SELECT 1 FROM profile_projects
      WHERE profile = 'Self'
        AND instructions = 'Customize, maintain, and improve Shelley, this coding agent.'
        AND actions = '[]'
        AND cwd LIKE '%/.config/shelley/shelley-customization'
  )
  AND NOT EXISTS (
      SELECT 1 FROM conversations
      WHERE json_valid(conversation_options)
        AND json_extract(conversation_options, '$.profile') = 'Self'
  )
  AND NOT EXISTS (SELECT 1 FROM profile_repos WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM profile_vms WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM profile_base_vms WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM profile_exe_tags WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM profile_pages WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM profile_commit_identities WHERE profile = 'Self')
  AND NOT EXISTS (SELECT 1 FROM action_runs WHERE profile = 'Self');

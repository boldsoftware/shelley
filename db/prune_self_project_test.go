package db

import (
	"context"
	"testing"
)

// Migration 105 removes the seeded Self project (and its profile) when it was
// never used or customized, and compacts the remaining projects' positions.
// It leaves profile_pages intact so rolling back Shelley stays lossless.
func TestMigratePrunesUntouchedSelfProject(t *testing.T) {
	t.Parallel()

	const seedSelf = `
INSERT INTO profiles (name, is_default, settings) VALUES ('Self', FALSE, '{}');
INSERT INTO profile_projects (profile, instructions, cwd, actions, position)
  VALUES ('Self', 'Customize, maintain, and improve Shelley, this coding agent.', '/home/exedev/.config/shelley/shelley-customization', '[]', 0);
`
	const seedOther = `
INSERT INTO profiles (name, is_default, settings) VALUES ('App', FALSE, '{}');
INSERT INTO profile_projects (profile, instructions, cwd, actions, position)
  VALUES ('App', 'App work.', '/home/exedev/app', '[]', 2);
INSERT INTO profiles (name, is_default, settings) VALUES ('Docs', FALSE, '{}');
INSERT INTO profile_projects (profile, instructions, cwd, actions, position)
  VALUES ('Docs', 'Docs work.', '/home/exedev/docs', '[]', 1);
INSERT INTO profile_pages (profile, url) VALUES ('App', 'https://app.example/');
`

	cases := []struct {
		name     string
		setup    string
		wantSelf bool
		wantApp  bool
	}{
		{
			name:     "untouched_only",
			setup:    seedSelf,
			wantSelf: false,
		},
		{
			name:     "untouched_with_other_project",
			setup:    seedSelf + seedOther,
			wantSelf: false,
			wantApp:  true,
		},
		{
			name: "has_archived_conversation",
			setup: seedSelf + `
INSERT INTO conversations (conversation_id, archived, conversation_options)
  VALUES ('cSELF1', TRUE, '{"profile":"Self"}');
`,
			wantSelf: true,
		},
		{
			name: "edited_instructions",
			setup: seedSelf + `
UPDATE profile_projects SET instructions = 'Custom instructions.' WHERE profile = 'Self';
`,
			wantSelf: true,
		},
		{
			name: "edited_cwd",
			setup: seedSelf + `
UPDATE profile_projects SET cwd = '/home/exedev' WHERE profile = 'Self';
`,
			wantSelf: true,
		},
		{
			name: "has_action",
			setup: seedSelf + `
UPDATE profile_projects SET actions = '[{"id":"build","label":"Build","command":"make"}]' WHERE profile = 'Self';
`,
			wantSelf: true,
		},
		{
			name: "has_page",
			setup: seedSelf + `
INSERT INTO profile_pages (profile, url) VALUES ('Self', 'https://self.example/');
`,
			wantSelf: true,
		},
		{
			name: "has_repo",
			setup: seedSelf + `
INSERT INTO profile_repos (profile, position, integration, repository)
  VALUES ('Self', 0, 'github', 'org/repo');
`,
			wantSelf: true,
		},
		{
			name: "has_vm",
			setup: seedSelf + `
INSERT INTO profile_vms (profile, base_vm, integration) VALUES ('Self', 'base', 'exe');
`,
			wantSelf: true,
		},
		{
			name: "has_base_vm",
			setup: seedSelf + `
INSERT INTO profile_base_vms (integration, vm_name, profile, status, requested_at)
  VALUES ('exe', 'self-base', 'Self', 'created', '2026-12-01T00:00:00Z');
`,
			wantSelf: true,
		},
		{
			name: "has_exe_tag",
			setup: seedSelf + `
INSERT INTO profile_exe_tags (profile, tag) VALUES ('Self', 'shelley-self');
`,
			wantSelf: true,
		},
		{
			name: "has_commit_identity",
			setup: seedSelf + `
INSERT INTO profile_commit_identities (profile, name, email) VALUES ('Self', 'Ada', 'ada@example.com');
`,
			wantSelf: true,
		},
		{
			name: "has_action_run",
			setup: seedSelf + `
INSERT INTO conversations (conversation_id) VALUES ('cOTHER1');
INSERT INTO action_runs (id, conversation_id, profile, action_id, label, command, status, started_at, archive_on_success, report)
  VALUES ('r1', 'cOTHER1', 'Self', 'build', 'Build', 'make', 'succeeded', '2026-12-01T00:00:00Z', FALSE, 'sent');
`,
			wantSelf: true,
		},
		{
			name: "is_default_profile",
			setup: seedSelf + `
UPDATE profiles SET is_default = FALSE WHERE name = 'Default';
UPDATE profiles SET is_default = TRUE WHERE name = 'Self';
`,
			wantSelf: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := setupDBMigratedThrough(t, 104)
			defer database.Close()
			ctx := t.Context()

			if err := database.Pool().Tx(ctx, func(ctx context.Context, tx *Tx) error {
				_, err := tx.Conn().ExecContext(ctx, tc.setup)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}

			projects, err := database.ListProjects(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var gotSelf, gotApp, gotDocs bool
			for _, p := range projects {
				switch p.Name {
				case "Self":
					gotSelf = true
				case "Docs":
					gotDocs = true
					if !tc.wantSelf && p.Position != 0 {
						t.Errorf("Docs position = %d, want 0 after Self pruned", p.Position)
					}
				case "App":
					gotApp = true
					if !tc.wantSelf && p.Position != 1 {
						t.Errorf("App position = %d, want 1 after Self pruned", p.Position)
					}
				}
			}
			if gotSelf != tc.wantSelf {
				t.Errorf("Self project present = %v, want %v", gotSelf, tc.wantSelf)
			}
			if gotApp != tc.wantApp || gotDocs != tc.wantApp {
				t.Errorf("other projects present = (App:%v, Docs:%v), want %v", gotApp, gotDocs, tc.wantApp)
			}

			var selfProfiles int
			if err := database.Pool().Rx(ctx, func(ctx context.Context, rx *Rx) error {
				return rx.Conn().QueryRowContext(ctx, `SELECT COUNT(*) FROM profiles WHERE name = 'Self'`).Scan(&selfProfiles)
			}); err != nil {
				t.Fatal(err)
			}
			if (selfProfiles > 0) != tc.wantSelf {
				t.Errorf("Self profile rows = %d, wantSelf = %v", selfProfiles, tc.wantSelf)
			}

			// profile_pages stays intact for lossless rollback.
			var pagesTable int
			if err := database.Pool().Rx(ctx, func(ctx context.Context, rx *Rx) error {
				return rx.Conn().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'profile_pages'`).Scan(&pagesTable)
			}); err != nil {
				t.Fatal(err)
			}
			if pagesTable != 1 {
				t.Errorf("profile_pages table missing")
			}
			if tc.wantApp {
				var appPage string
				if err := database.Pool().Rx(ctx, func(ctx context.Context, rx *Rx) error {
					return rx.Conn().QueryRowContext(ctx, `SELECT url FROM profile_pages WHERE profile = 'App'`).Scan(&appPage)
				}); err != nil {
					t.Fatal(err)
				}
				if appPage != "https://app.example/" {
					t.Errorf("App page_url = %q, want preserved", appPage)
				}
			}
		})
	}
}

package models

import "testing"

func TestAssignTiers(t *testing.T) {
	t.Run("haiku 5.5 supersedes haiku 4.5", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-haiku-5.5", "claude-haiku-4.5"})
		if tiers["claude-haiku-5.5"] != Tier1 || tiers["claude-haiku-4.5"] != Tier2 {
			t.Fatalf("tiers = %v", tiers)
		}
	})
	t.Run("opus 5.5 shadows older Opus and Sonnet 5", func(t *testing.T) {
		ids := []string{"claude-opus-5.5", "claude-opus-5", "claude-opus-4.8", "claude-opus-4.7", "claude-sonnet-5"}
		tiers := AssignTiers(ids)
		if tiers["claude-opus-5.5"] != Tier1 {
			t.Errorf("opus-5.5 tier = %d, want %d", tiers["claude-opus-5.5"], Tier1)
		}
		for _, id := range ids[1:] {
			if tiers[id] != Tier2 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier2)
			}
		}
	})
	t.Run("5.6 shadows older Opus and Sonnet but not 5.5 yet", func(t *testing.T) {
		ids := []string{"claude-opus-5.6", "claude-sonnet-5.6", "claude-opus-5.5", "claude-sonnet-5.5", "claude-opus-5", "claude-opus-4.8", "claude-sonnet-5", "claude-sonnet-4.6"}
		tiers := AssignTiers(ids)
		for i, id := range ids {
			want := Tier2
			if i < 4 {
				want = Tier1
			}
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})
	t.Run("opus 4.7 shadows opus 4.5", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-opus-4.7", "claude-opus-4.5"})
		if tiers["claude-opus-4.7"] != Tier1 || tiers["claude-opus-4.5"] != Tier2 {
			t.Fatalf("tiers = %v", tiers)
		}
	})

	t.Run("sonnet 5.5 supersedes sonnet 5", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-sonnet-5.5", "claude-sonnet-5", "claude-sonnet-4.6"})
		if tiers["claude-sonnet-5.5"] != Tier1 || tiers["claude-sonnet-5"] != Tier2 || tiers["claude-sonnet-4.6"] != Tier2 {
			t.Fatalf("tiers = %v", tiers)
		}
	})

	t.Run("GPT-6.3 Astra shadows older Astra releases", func(t *testing.T) {
		ids := []string{"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6-astra"}
		tiers := AssignTiers(ids)
		for i, id := range ids {
			want := Tier2
			if i == 0 {
				want = Tier1
			}
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})

	t.Run("GPT-6.2 shadows its predecessors", func(t *testing.T) {
		ids := []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-astra", "gpt-6.1-sol", "gpt-6-sol", "gpt-5.6-sol", "gpt-5.5", "gpt-5.4"}
		tiers := AssignTiers(ids)
		for i, id := range ids {
			want := Tier2
			if i < 2 {
				want = Tier1
			}
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})

	t.Run("GPT-6.1 Sol shadows Sol 6 and older Sol releases", func(t *testing.T) {
		ids := []string{"gpt-6.1-sol", "gpt-6-sol", "gpt-5.6-sol", "gpt-5.5", "gpt-5.4"}
		tiers := AssignTiers(ids)
		if tiers["gpt-6.1-sol"] != Tier1 {
			t.Errorf("gpt-6.1-sol tier = %d, want %d", tiers["gpt-6.1-sol"], Tier1)
		}
		for _, id := range ids[1:] {
			if tiers[id] != Tier2 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier2)
			}
		}
	})

	t.Run("GPT-6 Sol shadows its superseded lineage", func(t *testing.T) {
		ids := []string{"gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra"}
		tiers := AssignTiers(ids)
		for _, id := range []string{"gpt-6-astra", "gpt-6-sol", "gpt-6-luna", "gpt-5.6-terra"} {
			if tiers[id] != Tier1 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier1)
			}
		}
		if tiers["gpt-5.6-sol"] != Tier2 {
			t.Errorf("gpt-5.6-sol tier = %d, want %d", tiers["gpt-5.6-sol"], Tier2)
		}
	})

	t.Run("Luna generations remain peers while subscription access lags", func(t *testing.T) {
		tiers := AssignTiers([]string{"gpt-6-luna", "gpt-5.6-luna"})
		for _, id := range []string{"gpt-6-luna", "gpt-5.6-luna"} {
			if tiers[id] != Tier1 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier1)
			}
		}
	})

	t.Run("GPT-6 variants directly shadow older models without intermediates", func(t *testing.T) {
		ids := []string{"gpt-6-sol", "gpt-5.5", "gpt-5.4", "gpt-6-luna", "gpt-5.4-nano", "gpt-5.3-codex", "claude-haiku-4.5"}
		tiers := AssignTiers(ids)
		for _, id := range []string{"gpt-6-sol", "gpt-6-luna"} {
			if tiers[id] != Tier1 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier1)
			}
		}
		for _, id := range []string{"gpt-5.5", "gpt-5.4", "gpt-5.4-nano", "gpt-5.3-codex", "claude-haiku-4.5"} {
			if tiers[id] != Tier2 {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], Tier2)
			}
		}
	})

	t.Run("shadowed model drops to tier 2 when both present", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-opus-4.8", "claude-opus-4.7"})
		if tiers["claude-opus-4.8"] != Tier1 {
			t.Errorf("opus-4.8 tier = %d, want %d", tiers["claude-opus-4.8"], Tier1)
		}
		if tiers["claude-opus-4.7"] != Tier2 {
			t.Errorf("opus-4.7 tier = %d, want %d", tiers["claude-opus-4.7"], Tier2)
		}
	})

	t.Run("opus 5 shadows opus 4.8", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-opus-5", "claude-opus-4.8"})
		if tiers["claude-opus-5"] != Tier1 {
			t.Errorf("opus-5 tier = %d, want %d", tiers["claude-opus-5"], Tier1)
		}
		if tiers["claude-opus-4.8"] != Tier2 {
			t.Errorf("opus-4.8 tier = %d, want %d", tiers["claude-opus-4.8"], Tier2)
		}
	})

	t.Run("fable 5.2 shadows older Fable", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-fable-5.2", "claude-fable-5.1", "claude-fable-5"})
		if tiers["claude-fable-5.2"] != Tier1 || tiers["claude-fable-5.1"] != Tier2 || tiers["claude-fable-5"] != Tier2 {
			t.Fatalf("tiers = %v", tiers)
		}
	})

	t.Run("fable 5.1 shadows fable 5", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-fable-5.1", "claude-fable-5"})
		if tiers["claude-fable-5.1"] != Tier1 {
			t.Errorf("fable-5.1 tier = %d, want %d", tiers["claude-fable-5.1"], Tier1)
		}
		if tiers["claude-fable-5"] != Tier2 {
			t.Errorf("fable-5 tier = %d, want %d", tiers["claude-fable-5"], Tier2)
		}
	})

	t.Run("worse model stays tier 1 when better absent", func(t *testing.T) {
		tiers := AssignTiers([]string{"claude-opus-4.7"})
		if tiers["claude-opus-4.7"] != Tier1 {
			t.Errorf("opus-4.7 tier = %d, want %d (no shadowing model present)", tiers["claude-opus-4.7"], Tier1)
		}
	})

	t.Run("unknown model defaults to tier 2", func(t *testing.T) {
		tiers := AssignTiers([]string{"some-brand-new-model"})
		if tiers["some-brand-new-model"] != Tier2 {
			t.Errorf("unknown tier = %d, want %d", tiers["some-brand-new-model"], Tier2)
		}
	})

	t.Run("known unshadowed model stays tier 1", func(t *testing.T) {
		tiers := AssignTiers([]string{"gpt-5.6-sol"})
		if tiers["gpt-5.6-sol"] != Tier1 {
			t.Errorf("known tier = %d, want %d", tiers["gpt-5.6-sol"], Tier1)
		}
	})

	t.Run("multiple shadows demote several models", func(t *testing.T) {
		avail := []string{"gpt-5.6-luna", "gpt-5.3-codex", "claude-haiku-4.5"}
		tiers := AssignTiers(avail)
		if tiers["gpt-5.6-luna"] != Tier1 {
			t.Errorf("luna tier = %d, want %d", tiers["gpt-5.6-luna"], Tier1)
		}
		for _, worse := range []string{"gpt-5.3-codex", "claude-haiku-4.5"} {
			if tiers[worse] != Tier2 {
				t.Errorf("%s tier = %d, want %d", worse, tiers[worse], Tier2)
			}
		}
	})

	t.Run("deepseek v4.1 flash 1017 shadows v4.1 flash", func(t *testing.T) {
		tiers := AssignTiers([]string{"deepseek-v4.1-flash-1017-fireworks", "deepseek-v4.1-flash-fireworks"})
		if tiers["deepseek-v4.1-flash-1017-fireworks"] != Tier1 {
			t.Errorf("1017 tier = %d, want %d", tiers["deepseek-v4.1-flash-1017-fireworks"], Tier1)
		}
		if tiers["deepseek-v4.1-flash-fireworks"] != Tier2 {
			t.Errorf("v4.1 flash tier = %d, want %d", tiers["deepseek-v4.1-flash-fireworks"], Tier2)
		}
	})

	t.Run("deepseek v4.1 flash 1214 shadows 1017 and v4.1 flash", func(t *testing.T) {
		tiers := AssignTiers([]string{"deepseek-v4.1-flash-1214-fireworks", "deepseek-v4.1-flash-1017-fireworks", "deepseek-v4.1-flash-fireworks"})
		for id, want := range map[string]int{
			"deepseek-v4.1-flash-1214-fireworks": Tier1,
			"deepseek-v4.1-flash-1017-fireworks": Tier2,
			"deepseek-v4.1-flash-fireworks":      Tier2,
		} {
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})

	t.Run("Gemini 4 shadows Gemini 3.x", func(t *testing.T) {
		tiers := AssignTiers([]string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.1-pro"})
		for id, want := range map[string]int{
			"gemini-4-neon": Tier1, "gemini-4-hydrogen": Tier1, "gemini-4-carbon": Tier1,
			"gemini-3.8-flash": Tier2, "gemini-3.1-pro": Tier2,
		} {
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})

	t.Run("Helium shadows Hydrogen and 3.8 Flash", func(t *testing.T) {
		tiers := AssignTiers([]string{"gemini-4-neon", "gemini-helium", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.1-pro"})
		for id, want := range map[string]int{
			"gemini-4-neon": Tier1, "gemini-helium": Tier1, "gemini-4-carbon": Tier1,
			"gemini-4-hydrogen": Tier2, "gemini-3.8-flash": Tier2, "gemini-3.1-pro": Tier2,
		} {
			if tiers[id] != want {
				t.Errorf("%s tier = %d, want %d", id, tiers[id], want)
			}
		}
	})

	t.Run("Gemini 3.x stays prominent without Gemini 4", func(t *testing.T) {
		tiers := AssignTiers([]string{"gemini-3.8-flash", "gemini-3.1-pro"})
		if tiers["gemini-3.8-flash"] != Tier1 || tiers["gemini-3.1-pro"] != Tier1 {
			t.Fatalf("tiers = %v", tiers)
		}
	})

	t.Run("every input id is assigned a tier", func(t *testing.T) {
		avail := IDs()
		tiers := AssignTiers(avail)
		for _, id := range avail {
			if tiers[id] != Tier1 && tiers[id] != Tier2 {
				t.Errorf("%s tier = %d, want 1 or 2", id, tiers[id])
			}
		}
	})
}

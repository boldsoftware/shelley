package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"shelley.exe.dev/slug"
)

// Integrations reach a project's VMs through the project's tag (projectTag):
// Shelley attaches them to the tag and tags the VMs the project's tasks run
// on.

// projectTagBase is the exe.dev tag a project gets from its name, which it
// keeps across renames once saved.
func projectTagBase(project string) string {
	name := slug.Sanitize(project)
	if len(name) > 40 {
		name = strings.TrimRight(name[:40], "-")
	}
	if name == "" {
		name = "project"
	}
	return "shelley-" + name
}

// projectTarget is what a placement resolves to.
type projectTarget struct {
	Integration string
	Project     string
	// Tag is the project's saved exe.dev tag, "" until the first change
	// saves it.
	Tag string
	// VMs the project's tasks run on now; none for VMs not copied from a
	// base yet, which gets the tag when created.
	VMs []string
}

// exeAccountIntegration is an integration of the account, from
// `integrations list --json`, and whether it reaches the project's VMs.
type exeAccountIntegration struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Team         bool     `json:"team"`
	Title        string   `json:"title"`
	Comment      string   `json:"comment"`
	Repositories []string `json:"repositories"`
	Attachments  []string `json:"attachments"`
	// Added: attached to the project's tag.
	Added bool `json:"added"`
	// Reaches every VM the project's tasks run on now (with none yet,
	// Added).
	Reaches bool `json:"reaches"`
}

// exeAccountVM is a VM the project's tasks run on.
type exeAccountVM struct {
	Name   string   `json:"vm_name"`
	Found  bool     `json:"found"`
	Tags   []string `json:"tags"`
	Tagged bool     `json:"tagged"` // has the project's tag
}

// exeDevRefusal returns exe.dev's message when it refused a command, and
// err otherwise.
func exeDevRefusal(err error) (string, error) {
	if refusal, ok := errors.AsType[*exeDevError](err); ok {
		return refusal.Message, nil
	}
	return "", err
}

func (s *Server) exeAccountIntegrations(ctx context.Context, t projectTarget, vms []exeAccountVM) ([]exeAccountIntegration, error) {
	out, err := s.exeDev(ctx, t.Integration, "integrations list --json")
	if err != nil {
		return nil, err
	}
	var items []struct {
		Name         string   `json:"name"`
		Type         string   `json:"type"`
		Team         bool     `json:"isTeam"`
		Comment      string   `json:"comment"`
		CatalogTitle string   `json:"catalogTitle"`
		WireTitle    string   `json:"wireTitle"`
		Repositories []string `json:"repositories"`
		Attachments  []string `json:"attachments"`
	}
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("exe.dev integrations list: %w", err)
	}
	list := []exeAccountIntegration{}
	for _, it := range items {
		ig := exeAccountIntegration{
			Name: it.Name, Type: it.Type, Team: it.Team, Title: it.CatalogTitle + it.WireTitle, Comment: it.Comment,
			Repositories: append([]string{}, it.Repositories...), Attachments: append([]string{}, it.Attachments...),
		}
		ig.Added = t.Tag != "" && slices.Contains(ig.Attachments, "tag:"+t.Tag)
		ig.Reaches = ig.Added || len(vms) > 0
		for _, vm := range vms {
			ig.Reaches = ig.Reaches && slices.ContainsFunc(ig.Attachments, func(a string) bool {
				return a == "auto:all" || a == "vm:"+vm.Name || strings.HasPrefix(a, "tag:") && slices.Contains(vm.Tags, a[len("tag:"):])
			})
		}
		list = append(list, ig)
	}
	return list, nil
}

// projectTagInUse returns the project's exe.dev tag if an integration is
// attached to it, so its new base needs the tag, else "". A project that
// never changed the account in Edit project, or a key that may not list
// integrations, has none.
func (s *Server) projectTagInUse(ctx context.Context, integration, project string) (string, error) {
	tag, saved, err := s.db.ProjectExeTag(ctx, project, projectTagBase(project))
	if err != nil || !saved {
		return "", err
	}
	list, err := s.exeAccountIntegrations(ctx, projectTarget{Integration: integration, Project: project, Tag: tag}, nil)
	if message, err := exeDevRefusal(err); err != nil || message != "" {
		return "", err
	}
	if !slices.ContainsFunc(list, func(ig exeAccountIntegration) bool { return ig.Added }) {
		return "", nil
	}
	return tag, nil
}

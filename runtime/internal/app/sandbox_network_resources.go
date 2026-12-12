package app

import (
	"context"

	"molr.ai/runtime/internal/business/resource"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
)

// Deployment network choices must also appear in the requestable catalog.
// Registering a resource never grants an assistant permission to use it.
func (s *shellService) ensureNetworks(ctx context.Context) error {
	if !s.config.Enabled {
		return nil
	}
	repo := resource.NewRepository(s.store)
	resources, err := catalog.Select[resource.Resource](ctx, s.store, "business.resources", persistence.Query{Where: []persistence.Filter{persistence.Eq("Provider", "sandbox-network")}})
	if err != nil {
		return err
	}
	registered := map[string]bool{}
	for _, r := range resources {
		binding, err := repo.Binding(ctx, catalog.Scope, r.ID)
		if err != nil {
			return err
		}
		registered[binding.SandboxTarget] = true
	}
	for _, network := range s.config.NetworkTargets(s.ownPort) {
		if registered[network.Name] {
			continue
		}
		id := core.ID("network_" + digestBytes([]byte(string(catalog.Scope) + "/local/" + network.Name))[:24])
		name := defaultNetworkName(network.Name)
		r := resource.Resource{ID: id, OwnerID: catalog.Scope, SandboxID: "local", Kind: resource.Network, Provider: "sandbox-network", Name: name, State: resource.Available, Actions: []string{"execute"}, Version: 1}
		if err := repo.Insert(ctx, r, resource.Binding{ResourceID: id, SandboxID: "local", SandboxTarget: network.Name}); err != nil {
			return err
		}
	}
	return nil
}

func defaultNetworkName(id string) string {
	switch id {
	case "preset:internet":
		return "Internet"
	case "preset:lan":
		return "Local network"
	case "preset:host":
		return "Host services"
	case "preset:network":
		return "Network access"
	}
	return id
}

// Run in the transaction that saves the first verified connection. An empty
// catalog later on can be intentional and must not trigger registration.
func (s *sandboxRouter) registerRemoteDefaults(ctx context.Context, node sandboxView) error {
	if !node.Info.Enabled {
		return nil
	}
	repo := resource.NewRepository(s.adapters.store)
	add := func(kind resource.Kind, source, name string) error {
		id := core.ID("sr_" + digestBytes([]byte("default/" + string(node.ID) + "/" + string(kind) + "/" + source))[:24])
		r := resource.Resource{ID: id, OwnerID: catalog.Scope, SandboxID: node.ID, Kind: kind, Provider: "remote-" + string(kind), Name: name, State: resource.Available, Actions: []string{"execute"}, Version: 1}
		return repo.Insert(ctx, r, resource.Binding{ResourceID: id, SandboxID: node.ID, SandboxResource: source})
	}
	if err := add(resource.Compute, "compute", "Remote compute"); err != nil {
		return err
	}
	for _, network := range node.Info.Networks {
		if network.ID == "" {
			return core.Invalid("network", "missing sandbox network ID")
		}
		if err := add(resource.Network, network.ID, defaultNetworkName(network.ID)); err != nil {
			return err
		}
	}
	return nil
}

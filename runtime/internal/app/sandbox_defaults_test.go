package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"molr.ai/runtime/internal/business/resource"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
	"molr.ai/runtime/internal/platform"
	"molr.ai/runtime/internal/policy"
	sm "molr.ai/runtime/internal/sandboxmanager"
)

func remoteDefaults(t *testing.T, store persistence.Store, id core.ID) map[string]resource.Resource {
	t.Helper()
	rows, err := catalog.Select[resource.Resource](t.Context(), store, "business.resources", persistence.Query{})
	need(t, err)
	result := map[string]resource.Resource{}
	for _, r := range rows {
		if r.SandboxID != id {
			continue
		}
		b, err := resource.NewRepository(store).Binding(t.Context(), catalog.Scope, r.ID)
		need(t, err)
		if b.SandboxID != id || r.Provider != "remote-"+string(r.Kind) || len(r.Actions) != 1 || r.Actions[0] != "execute" || result[b.SandboxResource].ID != "" {
			t.Fatalf("invalid or duplicate resource: %+v", r)
		}
		result[b.SandboxResource] = r
	}
	return result
}

func TestRemoteDefaultsOnFirstConnectionOnly(t *testing.T) {
	t.Parallel()
	f := newResourceAccessFixture(t, nil)
	router, err := newSandboxRouter(f.ad, nil, make([]byte, 32))
	need(t, err)
	info := sm.Info{Protocol: sm.ProtocolVersion, Enabled: true, Capabilities: platform.Capabilities{OS: "linux"}, Networks: []sm.Network{{ID: "preset:internet"}, {ID: "custom"}}, Directories: []sm.Directory{{ID: "files"}}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"Data": info})
	}))
	defer server.Close()
	sum := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	connect := func(id core.ID, key string, version core.Version) sandboxView {
		raw, _ := json.Marshal(map[string]any{"ID": id, "Name": "Remote", "Endpoint": server.URL, "ConnectionCode": sandboxConnectionCode(hex.EncodeToString(sum[:]), strings.Repeat("synthetic-token-", 4)), "Mutation": core.Mutation{IdempotencyKey: key, ExpectedVersion: version}})
		v, err := router.admin(t.Context(), f.owner, "connect", raw)
		need(t, err)
		return v.(sandboxView)
	}
	node := connect("", "create", 0)
	rows := remoteDefaults(t, f.b.store, node.ID)
	if len(rows) != 3 || rows["compute"].Kind != resource.Compute || rows["preset:internet"].Name != "Internet" || rows["custom"].Kind != resource.Network {
		t.Fatal(rows)
	}
	grants, err := persistence.Scan[policy.Grant](t.Context(), f.b.store, "security.grants")
	need(t, err)
	for _, grant := range grants {
		for _, r := range rows {
			if grant.ResourceID == r.ID {
				t.Fatal("implicit grant")
			}
		}
	}
	for _, source := range []string{"compute", "custom"} {
		r := rows[source]
		need(t, f.b.Services.Resources.Disconnect(t.Context(), f.owner, resource.DisconnectRequest{ID: r.ID, Mutation: core.Mutation{IdempotencyKey: "disconnect-" + source, ExpectedVersion: r.Version}}))
	}
	need(t, f.b.Services.Resources.Delete(t.Context(), f.owner, resource.DeleteRequest{ID: rows["custom"].ID, Mutation: core.Mutation{IdempotencyKey: "delete-custom", ExpectedVersion: 2}}))
	connect("", "create", 0)
	connect(node.ID, "update", node.Version)
	after := remoteDefaults(t, f.b.store, node.ID)
	if len(after) != 2 || after["compute"].State != resource.Disconnected || after["preset:internet"].ID != rows["preset:internet"].ID {
		t.Fatal(after)
	}
}

func TestManagedDefaultsCommitWithFirstVerifiedIdentity(t *testing.T) {
	t.Parallel()
	f := newResourceAccessFixture(t, nil)
	router, err := newSandboxRouter(f.ad, nil, make([]byte, 32))
	need(t, err)
	op := nodeOperation{ID: "install", NodeID: "managed", State: "done", Action: "install"}
	c := sandboxConnection{OwnerID: catalog.Scope, View: sandboxView{ID: op.NodeID, State: "installing", OperationID: op.ID}}
	need(t, f.b.store.Write(t.Context(), func(ctx context.Context, tx persistence.Tx) error { return saveNode(ctx, tx, c) }))
	c.View.State = "available"
	c.View.PublicKeySHA256 = "test-pin"
	c.View.Info = sm.Info{Enabled: true, Networks: []sm.Network{{ID: "preset:network"}, {ID: ""}}}
	if router.commitNodeJob(t.Context(), c, op) == nil {
		t.Fatal("invalid network accepted")
	}
	old, err := loadNode(t.Context(), f.b.store, op.NodeID)
	need(t, err)
	if old.View.State != "installing" || len(remoteDefaults(t, f.b.store, op.NodeID)) != 0 {
		t.Fatal("partial registration")
	}
	c.View.Info.Networks = c.View.Info.Networks[:1]
	need(t, router.commitNodeJob(t.Context(), c, op))
	c.View.Info.Networks = append(c.View.Info.Networks, sm.Network{ID: "added"})
	need(t, router.commitNodeJob(t.Context(), c, op))
	rows := remoteDefaults(t, f.b.store, op.NodeID)
	if len(rows) != 2 || rows["compute"].Kind != resource.Compute || rows["preset:network"].Name != "Network access" {
		t.Fatal(rows)
	}
}

func TestRemoteDefaultsRespectNodePolicy(t *testing.T) {
	t.Parallel()
	f := newResourceAccessFixture(t, nil)
	router, err := newSandboxRouter(f.ad, nil, make([]byte, 32))
	need(t, err)
	for _, node := range []sandboxView{
		{ID: "disabled", Info: sm.Info{Networks: []sm.Network{{ID: "preset:internet"}}}},
		{ID: "isolated", Info: sm.Info{Enabled: true}},
	} {
		need(t, f.b.store.Write(t.Context(), func(ctx context.Context, _ persistence.Tx) error { return router.registerRemoteDefaults(ctx, node) }))
		rows := remoteDefaults(t, f.b.store, node.ID)
		if node.Info.Enabled {
			if len(rows) != 1 || rows["compute"].Kind != resource.Compute {
				t.Fatal(rows)
			}
		} else if len(rows) != 0 {
			t.Fatal(rows)
		}
	}
}

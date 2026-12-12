package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/sandboxruntime"
	"molr.ai/runtime/internal/textfiles"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"molr.ai/runtime/internal/agent/tools"
	"molr.ai/runtime/internal/audit"
	"molr.ai/runtime/internal/auth"
	"molr.ai/runtime/internal/business/resource"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
	"molr.ai/runtime/internal/platform"
	"molr.ai/runtime/internal/platform/hostprograms"
	"molr.ai/runtime/internal/policy"
	"molr.ai/runtime/internal/sandboxidentity"
	sm "molr.ai/runtime/internal/sandboxmanager"
)

type sandboxView struct {
	Method                                 string  `json:",omitempty"`
	OperationID                            core.ID `json:",omitempty"`
	Maintenance                            string  `json:",omitempty"`
	ConnectionReason                       string  `json:",omitempty"`
	CheckedAt                              time.Time
	ID                                     core.ID
	Name, Endpoint, PublicKeySHA256, State string
	Local                                  bool
	Version                                core.Version
	Info                                   sm.Info
}
type sandboxConnection struct {
	Management *nodeTarget `json:",omitempty"`
	OwnerID    core.ID
	View       sandboxView
	Secret     []byte
	Digest     string
}
type sandboxRouter struct {
	managed       *sandboxManagement
	programs      *hostprograms.Catalog
	remoteRuntime *sandboxruntime.Remote
	adapters      adapters
	shell         *shellService
	files         *resourceFileTools
	catalog       tools.Catalog
	cipher        cipher.AEAD
	resources     resource.Service
	verify        func(context.Context, core.Principal, auth.Verification, string) error
}

func newSandboxRouter(a adapters, shell *shellService, key []byte) (*sandboxRouter, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &sandboxRouter{adapters: a, shell: shell, cipher: box, programs: hostprograms.New([]string{a.dataDir, a.storageConfig.WorkRoot})}
	s.remoteRuntime = sandboxruntime.New(a.store, remoteSandboxHost{s})
	return s, nil
}
func (s *sandboxRouter) connection(ctx context.Context, p core.Principal, id core.ID) (sandboxConnection, error) {
	c, err := catalog.Load[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", id)
	if err != nil {
		return c, err
	}
	if c.OwnerID != catalog.Scope || c.View.ID != id || c.View.State == "disconnected" || c.Management != nil && c.View.State != "available" {
		return c, denied()
	}
	return c, nil
}
func (s *sandboxRouter) nodeToken(c sandboxConnection) (core.Secret, error) {
	if len(c.Secret) < s.cipher.NonceSize() {
		return core.Secret{}, denied()
	}
	nonce := c.Secret[:s.cipher.NonceSize()]
	data, err := s.cipher.Open(nil, nonce, c.Secret[s.cipher.NonceSize():], []byte(persistence.Key(c.OwnerID, c.View.ID)))
	if err != nil {
		return core.Secret{}, denied()
	}
	defer clear(data)
	return core.NewSecret(string(data)), nil
}
func (s *sandboxRouter) client(ctx context.Context, p core.Principal, c sandboxConnection) (*sm.Client, error) {
	token, err := s.nodeToken(c)
	if err != nil {
		return nil, err
	}
	if c.Management != nil {
		return s.managedClient(c, c.View.PublicKeySHA256, token)
	}
	return s.newClient(p, c.View.Endpoint, c.View.PublicKeySHA256, token)
}
func (s *sandboxRouter) newClient(p core.Principal, endpoint, fingerprint string, token core.Secret) (*sm.Client, error) {
	guard := platform.NewNetworkGuard(platform.NetworkOptions{AllowPrivate: true, OwnerBinding: func(context.Context, core.Principal, core.ID) (platform.NetworkBinding, error) {
		return platform.NetworkBinding{Origin: endpoint}, nil
	}, Binding: func(context.Context, core.Execution, core.ID) (platform.NetworkBinding, error) {
		return platform.NetworkBinding{Origin: endpoint}, nil
	}})
	var client *http.Client
	if p == (core.Principal{}) {
		// Startup checks read persisted administrator-approved connections only.
		client = platform.ServiceHTTPClient(endpoint)
	} else if p.Kind == core.ActorOwner {
		client = guard.OwnerHTTPClient(p, "sandbox", endpoint)
	} else {
		client = guard.HTTPClient(core.Execution{Principal: p, AssistantID: p.SubjectID, OperationID: "sandbox-transport"}, "sandbox", endpoint)
	}
	return sm.NewClient(endpoint, fingerprint, token, client)
}
func (s *sandboxRouter) localInfo(ctx context.Context) sm.Info {
	cfg := s.adapters.storageConfig
	info := sm.Info{AllowDirectoryPaths: !cfg.RestrictDirectories, WorkspaceProjectQuotas: cfg.WorkspaceProjectQuotas, ResourceQuotas: true, UserGroupQuotas: true, AuthorizationCeilings: cfg.ComputeCeilings(), ShellSessions: true, Protocol: sm.ProtocolVersion, Enabled: true, Storage: textfiles.Supported(), Capabilities: platform.Capabilities{OS: runtime.GOOS, Reason: "sandbox_disabled"}, Directories: []sm.Directory{}, Networks: []sm.Network{}, Limits: platform.Limits{MemoryBytes: cfg.MemoryBytes, Processes: cfg.Processes, CPUPercent: cfg.CPUPercent, TempBytes: cfg.TempBytes, MaxFileBytes: cfg.MaxFileBytes, NetworkBytes: cfg.NetworkBytes, NetworkConnections: cfg.NetworkConnections}, TimeoutSeconds: 0}
	info.HostCapacity = platform.MachineCapacity()
	if platform.NativeSandbox() {
		info.Capabilities.NetworkBackend = platform.NativeNetworkBackend()
	}
	if s.shell != nil {
		info.Capabilities, _ = s.shell.runner.Capabilities(ctx)
		info.GPUs = s.shell.runner.GPUSnapshot(ctx)
		if cfg.GPU.AllDevices {
			for _, g := range info.GPUs {
				info.AuthorizationCeilings.GPUDeviceIDs = append(info.AuthorizationCeilings.GPUDeviceIDs, g.ID)
			}
		}
	}
	info.AuthorizationCeilings.AllGPUDevices = false
	for _, d := range cfg.Directories {
		info.Directories = append(info.Directories, sm.Directory{ID: directoryID(d.Path), Name: filepath.Base(d.Path), ReadOnly: d.ReadOnly})
	}
	for _, n := range cfg.NetworkTargets(s.adapters.ownPort) {
		info.Networks = append(info.Networks, sm.Network{ID: n.Name, Name: n.Name, Target: n.Target()})
	}
	return info
}
func (s *sandboxRouter) admin(ctx context.Context, p core.Principal, action string, raw json.RawMessage) (any, error) {
	catalogOwner := catalog.Scope
	if err := p.RequireOwner(); err != nil {
		return nil, err
	}
	accessAction := policy.Manage
	if action == "list" || action == "tools" || action == "quota_usage" || action == "programs" {
		accessAction = policy.Read
	}
	if err := s.adapters.policy.Require(ctx, p, policy.CheckRequest{Target: core.Object{Kind: "resource"}, Action: accessAction}); err != nil {
		return nil, err
	}
	if action == "check_resources" {
		var q struct{ ID core.ID }
		if err := decodeSandboxArgs(raw, &q); err != nil {
			return nil, err
		}
		if q.ID.Validate() != nil {
			return nil, core.Invalid("sandbox_id", "required")
		}
		return nil, refreshSandboxResources(ctx, s.adapters.store, s.resources, p, q.ID)
	}
	switch action {
	case "maintenance_wait":
		return s.waitForNodeOperation(ctx, p, raw)
	case "management":
		return s.manageNode(ctx, p, raw)
	case "programs":
		return s.hostPrograms(ctx, p, raw)
	case "quota_usage":
		var q struct{ AssistantID, ResourceID core.ID }
		if err := decodeSandboxArgs(raw, &q); err != nil {
			return nil, err
		}
		return s.quotaUsage(ctx, p, q.AssistantID, q.ResourceID)
	case "test":
		return s.testConnection(ctx, p, raw)
	case "rename":
		return s.renameSandbox(ctx, p, raw)
	case "details":
		return s.sandboxResourceDetails(ctx, p, raw)
	case "tools":
		return s.catalog.Catalog(ctx, p)
	case "list":
		out, err := s.listSandboxes(ctx, p)
		if err != nil {
			return nil, err
		}
		visible := out[:0]
		for _, v := range out {
			ref, e := groupReference(ctx, s.adapters.store, p.OwnerID, "sandbox", v.ID)
			if e != nil {
				if core.CodeOf(e) == core.Forbidden {
					continue
				}
				return nil, e
			}
			if ref != nil {
				v.Info = groupGPUInfo(v.Info, ref)
				v.Info.Capabilities.FullAccess = v.Info.Capabilities.FullAccess && ref.AllowFullAccess
				v.Endpoint = ""
				v.PublicKeySHA256 = ""
				v.Maintenance = ""
				v.OperationID = ""
				if storage := ref.Quota.Storage; storage != nil {
					v.Info.StorageCeilingBytes = storage.CapacityBytes
				}
				if c := ref.Quota.Compute; c != nil {
					v.Info.AuthorizationCeilings.CPUPercent = min(v.Info.AuthorizationCeilings.CPUPercent, c.CPUPercent)
					v.Info.AuthorizationCeilings.MemoryBytes = min(v.Info.AuthorizationCeilings.MemoryBytes, c.MemoryBytes)
					v.Info.AuthorizationCeilings.Processes = min(v.Info.AuthorizationCeilings.Processes, c.Processes)
					v.Info.AuthorizationCeilings.TempBytes = min(v.Info.AuthorizationCeilings.TempBytes, c.TempBytes)
				}
				if n := ref.Quota.Network; n != nil {
					v.Info.AuthorizationCeilings.NetworkBytes = min(v.Info.AuthorizationCeilings.NetworkBytes, n.Bytes)
					v.Info.AuthorizationCeilings.NetworkConnections = min(v.Info.AuthorizationCeilings.NetworkConnections, n.Connections)
				}
			}
			visible = append(visible, v)
		}
		return visible, nil
	case "connect":
		var q struct {
			ID                             core.ID
			Name, Endpoint, ConnectionCode string
			Mutation                       core.Mutation
			Verification                   string
		}
		if err := decodeSandboxArgs(raw, &q); err != nil {
			return nil, err
		}
		if err := q.Mutation.Validate(q.ID != ""); err != nil {
			return nil, err
		}
		if strings.TrimSpace(q.Name) == "" || len(q.Name) > 256 {
			return nil, core.Invalid("name", "sandbox name required")
		}
		if p.SessionID == "" {
			return nil, denied()
		}
		if s.verify != nil {
			if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
				return nil, err
			}
		}
		q.Endpoint = strings.TrimSuffix(q.Endpoint, "/")
		publicKey, token, err := sandboxidentity.Decode(q.ConnectionCode)
		if err != nil {
			return nil, err
		}
		client, err := s.newClient(p, q.Endpoint, publicKey, token)
		if err != nil {
			return nil, err
		}
		info, err := client.Info(ctx)
		if err != nil {
			return nil, err
		}
		if info.Capabilities.OS != "linux" && info.Capabilities.OS != "darwin" && info.Capabilities.OS != "windows" {
			return nil, core.Invalid("platform", "only Linux, macOS and Windows sandboxes are supported")
		}
		if q.ID != "" {
			if err = s.invalidate(ctx, p); err != nil {
				return nil, err
			}
		}
		id := q.ID
		if id == "" {
			id = core.ID("sb_" + digestBytes([]byte(string(p.OwnerID) + "/" + q.Mutation.IdempotencyKey))[:24])
		}
		if id == "local" || id.Validate() != nil {
			return nil, core.Invalid("id", "invalid sandbox ID")
		}
		digest := digestBytes([]byte(q.Name + "\x00" + q.Endpoint + "\x00" + publicKey + "\x00" + token.Reveal()))
		nonce := make([]byte, s.cipher.NonceSize())
		if _, err = rand.Read(nonce); err != nil {
			return nil, err
		}
		secret := s.cipher.Seal(nonce, nonce, []byte(token.Reveal()), []byte(persistence.Key(catalogOwner, id)))
		v := sandboxView{ID: id, Method: "https", Name: q.Name, Endpoint: q.Endpoint, PublicKeySHA256: publicKey, State: "available", Version: 1, Info: info}
		err = s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
			rows, err := persistence.Select[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", persistence.Query{Where: []persistence.Filter{persistence.Eq("OwnerID", p.OwnerID), persistence.Eq("View.Endpoint", q.Endpoint)}})
			if err != nil {
				return err
			}
			for _, c := range rows {
				if c.OwnerID == p.OwnerID && c.View.ID != id && c.View.Endpoint == q.Endpoint {
					return core.NewError(core.Conflict, "sandbox endpoint already connected; update its existing connection")
				}
			}
			var old sandboxConnection
			err = tx.Get(ctx, "sandbox.connections", persistence.Key(catalogOwner, id), &old)
			if err == nil {
				if q.ID == "" {
					if old.Digest != digest {
						return core.NewError(core.Conflict, "mutation reused")
					}
					v = old.View
					return nil
				}
				if old.Management != nil || old.View.Version != q.Mutation.ExpectedVersion || old.View.Endpoint != q.Endpoint {
					return core.NewError(core.Conflict, "sandbox changed; endpoint cannot be replaced")
				}
				v.Version = old.View.Version + 1
			} else if !persistence.Missing(err) {
				return err
			} else if q.ID != "" {
				return err
			}
			if q.ID == "" {
				if err := s.registerRemoteDefaults(ctx, v); err != nil {
					return err
				}
			}
			if err := s.audit(ctx, p, "sandbox.connect", id); err != nil {
				return err
			}
			return tx.Put(ctx, "sandbox.connections", persistence.Key(catalogOwner, id), sandboxConnection{OwnerID: catalogOwner, View: v, Secret: secret, Digest: digest})
		})
		return v, err
	case "disconnect", "delete":
		var q struct {
			ID       core.ID
			Mutation core.Mutation
		}
		if err := decodeSandboxArgs(raw, &q); err != nil {
			return nil, err
		}
		if err := q.Mutation.Validate(true); err != nil {
			return nil, err
		}
		if q.ID.Validate() != nil || q.ID == "local" {
			return nil, core.Invalid("sandbox_id", "remote sandbox required")
		}
		if action == "delete" {
			return nil, s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
				key := persistence.Key(catalogOwner, q.ID)
				var current sandboxConnection
				if err := tx.Get(ctx, "sandbox.connections", key, &current); err != nil {
					return err
				}
				v := current.View
				if current.OwnerID != catalogOwner || v.ID != q.ID || v.Local {
					return denied()
				}
				if v.State != "disconnected" || v.Maintenance != "" || v.Version != q.Mutation.ExpectedVersion {
					return core.NewError(core.Conflict, "sandbox changed")
				}
				if err := s.audit(ctx, p, "sandbox.delete", q.ID); err != nil {
					return err
				}
				return tx.Delete(ctx, "sandbox.connections", key)
			})
		}
		c, err := loadNode(ctx, s.adapters.store, q.ID)
		if err != nil {
			return nil, err
		}
		validateDisconnect := func(node sandboxConnection) error {
			v := node.View
			if node.OwnerID != catalogOwner || v.ID != q.ID || v.Local || v.State == "disconnected" {
				return denied()
			}
			if v.Version != q.Mutation.ExpectedVersion || v.Maintenance != "" {
				return core.NewError(core.Conflict, "sandbox changed")
			}
			if node.Management != nil && v.State != "available" && v.State != "repair" {
				return denied()
			}
			return nil
		}
		if err := validateDisconnect(c); err != nil {
			return nil, err
		}
		if err = s.invalidate(ctx, p); err != nil {
			return nil, err
		}
		err = s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
			var current sandboxConnection
			if err := tx.Get(ctx, "sandbox.connections", persistence.Key(catalogOwner, q.ID), &current); err != nil {
				return err
			}
			if err := validateDisconnect(current); err != nil {
				return err
			}
			current.View.State = "disconnected"
			current.View.Version++
			if err := s.audit(ctx, p, "sandbox.disconnect", q.ID); err != nil {
				return err
			}
			return tx.Put(ctx, "sandbox.connections", persistence.Key(catalogOwner, q.ID), current)
		})
		return nil, err
	case "resource":
		return s.connectResource(ctx, p, raw)
	}
	return nil, core.NewError(core.NotFound, "sandbox action unavailable")
}
func (s *sandboxRouter) connectResource(ctx context.Context, p core.Principal, raw json.RawMessage) (any, error) {
	var q struct {
		SandboxID            core.ID
		Kind                 resource.Kind
		SourceID, Name, Path string
		Mutation             core.Mutation
	}
	if err := decodeSandboxArgs(raw, &q); err != nil {
		return nil, err
	}
	if err := q.Mutation.Validate(false); err != nil {
		return nil, err
	}
	if q.Name == "" || len(q.Name) > 256 {
		return nil, core.Invalid("name", "required")
	}
	var info sm.Info
	if q.SandboxID == "local" {
		info = s.localInfo(ctx)
	} else {
		c, err := s.connection(ctx, p, q.SandboxID)
		if err != nil {
			return nil, err
		}
		client, err := s.client(ctx, p, c)
		if err != nil {
			return nil, err
		}
		info, err = client.Info(ctx)
		if err != nil {
			return nil, err
		}
	}
	if !info.Enabled {
		return nil, core.NewError(core.Unavailable, "sandbox disabled")
	}
	binding := resource.Binding{SandboxID: q.SandboxID, SandboxResource: q.SourceID}
	actions := []string{}
	provider := "remote-" + string(q.Kind)
	switch q.Kind {
	case resource.Storage:
		request := sm.DirectoryRequest{SourceID: q.SourceID, Path: q.Path}
		var dir sm.Directory
		var err error
		if q.SandboxID == "local" {
			dir, err = resolveSandboxDirectory(ctx, s.adapters, request)
			provider = "local-directory"
			binding.RootPath = dir.Path
		} else {
			var c sandboxConnection
			c, err = s.connection(ctx, p, q.SandboxID)
			if err == nil {
				var client *sm.Client
				client, err = s.client(ctx, p, c)
				if err == nil {
					dir, err = client.Directory(ctx, request)
				}
			}
			binding.SandboxResource = dir.ID
		}
		if err != nil {
			return nil, err
		}
		actions = []string{"read"}
		if !dir.ReadOnly {
			actions = append(actions, "write")
		}
	case resource.Compute:
		if q.SandboxID == "local" && !s.adapters.storageConfig.Enabled {
			return nil, core.NewError(core.Unavailable, "command execution disabled by deployment")
		}
		if q.SourceID != "compute" {
			return nil, core.Invalid("source", "compute required")
		}
		actions = []string{"execute"}
		if q.SandboxID == "local" {
			provider = "local-sandbox"
		}
	case resource.Network:
		for _, n := range info.Networks {
			if n.ID == q.SourceID {
				actions = []string{"execute"}
			}
		}
		if q.SandboxID == "local" {
			provider = "sandbox-network"
			binding.SandboxTarget = q.SourceID
		}
	default:
		return nil, core.Invalid("kind", "sandbox resources are storage, compute or network")
	}
	if len(actions) == 0 {
		return nil, denied()
	}
	id := core.ID("sr_" + digestBytes([]byte(string(p.OwnerID) + "/" + string(q.SandboxID) + "/" + string(q.Kind) + "/" + q.Mutation.IdempotencyKey))[:24])
	if q.SandboxID == "local" {
		binding.SandboxResource = ""
	}
	binding.ResourceID = id
	v := resource.Resource{ID: id, OwnerID: p.OwnerID, SandboxID: q.SandboxID, Kind: q.Kind, Name: q.Name, Provider: provider, Actions: actions, State: resource.Available, Version: 1}
	err := s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		old, err := resource.NewRepository(s.adapters.store).Get(ctx, p.OwnerID, id)
		if err == nil {
			saved, err := resource.NewRepository(s.adapters.store).Binding(ctx, p.OwnerID, id)
			if err != nil {
				return err
			}
			if old.Name != q.Name || old.Kind != q.Kind || saved.SandboxResource != binding.SandboxResource || saved.RootPath != binding.RootPath || saved.SandboxTarget != binding.SandboxTarget {
				return core.NewError(core.Conflict, "resource mutation reused")
			}
			if old.State == resource.Disconnected {
				return core.NewError(core.Conflict, "resource disconnected")
			}
			v = old
			return nil
		}
		if !persistence.Missing(err) {
			return err
		}
		if err := s.audit(ctx, p, "sandbox.resource.connect", id); err != nil {
			return err
		}
		return resource.NewRepository(s.adapters.store).Insert(ctx, v, binding)
	})
	return v, err
}
func (s *sandboxRouter) epoch(ctx context.Context, owner core.ID) (uint64, error) {
	v, err := persistence.Load[uint64](ctx, s.adapters.store, "sandbox.authorization", string(owner))
	if persistence.Missing(err) {
		return 0, nil
	}
	return v, err
}
func (s *sandboxRouter) invalidate(ctx context.Context, p core.Principal) error {
	var epoch uint64
	err := s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		old, err := s.epoch(ctx, p.OwnerID)
		if err != nil {
			return err
		}
		epoch = old + 1
		return tx.Put(ctx, "sandbox.authorization", string(p.OwnerID), epoch)
	})
	if err != nil {
		return err
	}
	rows, err := catalog.Select[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", persistence.Query{})
	if err != nil {
		return err
	}
	for _, c := range rows {
		if c.OwnerID != catalog.Scope || c.View.State == "disconnected" || c.Management != nil && c.View.State != "available" {
			continue
		}
		client, err := s.client(ctx, p, c)
		if err == nil {
			revoke, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = client.Revoke(revoke, p.OwnerID, epoch)
			cancel()
		}
	}
	return nil
}

func (s *sandboxRouter) audit(ctx context.Context, p core.Principal, action string, id core.ID) error {
	return audit.NewRepository(s.adapters.store).Append(ctx, audit.Record{ID: randomOperation(), OwnerID: p.OwnerID, SubjectID: p.SubjectID, ActorKind: p.Kind, Action: action, Target: core.Object{Kind: "sandbox", ID: id}, Outcome: audit.Succeeded, At: time.Now()})
}

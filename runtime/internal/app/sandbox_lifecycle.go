package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"molr.ai/runtime/internal/auth"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
	"molr.ai/runtime/internal/sandboxidentity"
	sm "molr.ai/runtime/internal/sandboxmanager"
	"molr.ai/runtime/internal/updates"
)

const nodeJobs = "sandbox.maintenance"
const nodeReceipts = "sandbox.maintenance-requests"

type nodeReceipt struct {
	Operation core.ID
	Digest    string
}

type nodeOperation struct {
	PreviousContainer, PreviousImage         string
	BackupReady                              bool
	ID, NodeID                               core.ID
	Action, State, Stage, Error, RequestHash string
	ErrorReason                              core.Reason `json:",omitempty"`
	Release                                  nodeRelease
	Purge, Force, InstallDependencies        bool
	Active                                   int
	Sequence                                 int64
}

func loadNode(ctx context.Context, store persistence.Store, id core.ID) (sandboxConnection, error) {
	return catalog.Load[sandboxConnection](ctx, store, "sandbox.connections", id)
}
func saveNode(ctx context.Context, tx persistence.Tx, c sandboxConnection) error {
	return tx.Put(ctx, "sandbox.connections", persistence.Key(catalog.Scope, c.View.ID), c)
}
func (s *sandboxRouter) nodeStatus(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	c, err := loadNode(ctx, s.adapters.store, q.ID)
	if err != nil {
		return nil, err
	}
	if q.Action == "inspect" {
		var op nodeOperation
		if c.View.OperationID != "" {
			op, err = persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(c.View.OperationID))
			if err != nil {
				return nil, err
			}
		}
		return map[string]any{"Target": c.Management, "Operation": op, "Node": c.View}, nil
	}
	if !nodeVersion.MatchString(s.managed.version) {
		return nil, manualInstallRequired()
	}
	if c.Management == nil {
		return s.managed.releaseFor(ctx, c.View.Info.Build.OS, c.View.Info.Build.Arch)
	}
	r, err := s.runner(ctx, c)
	if err != nil {
		return nil, err
	}
	defer r.close()
	return s.planRelease(ctx, r)
}
func (s *sandboxRouter) bindNodeProfile(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	c, err := loadNode(ctx, s.adapters.store, q.ID)
	if err != nil {
		return nil, err
	}
	if c.Management == nil || c.Management.Method != "ssh" {
		return nil, nodeProblem("SSH node required")
	}
	if err = s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
		return nil, err
	}
	var profile savedSSHProfile
	err = s.adapters.store.Read(ctx, func(ctx context.Context, tx persistence.Tx) error {
		return tx.Get(ctx, sshProfiles, string(q.ProfileID), &profile)
	})
	if err != nil {
		return nil, err
	}
	n := *c.Management
	n.CredentialID = profile.CredentialID
	if n.CredentialID == "" {
		return nil, nodeProblem("SSH credential required")
	}
	err = s.managed.vault.TestSandboxSSH(ctx, p, n.CredentialID, func(secret core.Secret) error {
		conn, err := s.loginSSH(ctx, n, secret)
		if err != nil {
			return err
		}
		return conn.Close()
	})
	if err != nil {
		return nil, err
	}
	err = s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		cur, err := loadNode(ctx, s.adapters.store, q.ID)
		if err != nil {
			return err
		}
		if cur.View.Version != q.Mutation.ExpectedVersion || cur.View.Version != c.View.Version || cur.View.Maintenance != "" {
			return persistence.Conflict("sandbox changed")
		}
		meta, err := s.managed.vault.Get(ctx, p, n.CredentialID)
		if err != nil || meta.Provider != "sandbox-ssh" {
			return denied()
		}
		cur.Management = &n
		cur.View.Version++
		if err = s.audit(ctx, p, "sandbox.ssh.replace", q.ID); err != nil {
			return err
		}
		return saveNode(ctx, tx, cur)
	})
	return nil, err
}
func (s *sandboxRouter) validateTarget(ctx context.Context, n nodeTarget) (nodeTarget, error) {
	if n.Instance != "" {
		return n, core.Invalid("instance", "instance is assigned by Runtime")
	}
	switch n.Method {
	case "ssh":
		if err := validateSSH(n); err != nil {
			return n, err
		}
		if n.HostKey == "" || n.CredentialID.Validate() != nil {
			return n, core.Invalid("target", "verified SSH credential required")
		}
		probe, err := s.probeSSH(ctx, n)
		if err != nil {
			return n, err
		}
		if probe.Fingerprint != n.HostKey {
			return n, core.WithReason(nodeProblem("SSH host key changed"), "sandbox_ssh_host_changed")
		}
		n = nodeTarget{Method: "ssh", Host: n.Host, Port: n.Port, User: n.User, HostKey: probe.Fingerprint, CredentialID: n.CredentialID}
	case "docker", "wsl":
		targets, err := localNodeTargets(ctx, n.Method)
		if err != nil {
			return n, err
		}
		if n.Method == "docker" && n.Dedicated {
			n = nodeTarget{Method: "docker", Dedicated: true}
			break
		}
		id := n.Distribution
		if n.Method == "docker" {
			id = n.Container
		}
		if !slices.ContainsFunc(targets, func(x localNodeChoice) bool { return x.ID == id }) {
			return n, nodeProblem("select an available local target")
		}
		if n.Method == "docker" {
			n = nodeTarget{Method: "docker", Container: id}
			if err = checkContainerVolume(ctx, id); err != nil {
				return n, err
			}
		} else {
			n = nodeTarget{Method: "wsl", Distribution: id}
		}
	default:
		return n, core.Invalid("method", "select SSH, local Docker or WSL")
	}
	n.Instance = newNodeInstance()
	return n, nil
}

func (s *sandboxRouter) changeNode(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	if err := q.Mutation.Validate(q.Action != "install"); err != nil {
		return nil, err
	}
	if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
		return nil, err
	}
	bare := q
	bare.Verification = ""
	raw, _ := json.Marshal(bare)
	operation := nodeOperation{ID: core.ID("nm_" + digestBytes([]byte(string(p.OwnerID) + "/" + q.Mutation.IdempotencyKey))[:24]), NodeID: q.ID, Action: q.Action, State: "running", Stage: "checking", Sequence: 1, RequestHash: digestBytes(raw), Force: q.Force, Purge: q.Purge, InstallDependencies: q.InstallDependencies, Release: nodeRelease{Version: q.Version, Digest: q.Digest}}
	if q.Action == "install" {
		operation.NodeID = core.ID("sb_" + string(operation.ID)[3:])
	}
	m := s.managed
	requestID, requestDigest := string(operation.ID), operation.RequestHash
	lookup := func(ctx context.Context) (nodeOperation, error) {
		receipt, err := persistence.Load[nodeReceipt](ctx, s.adapters.store, nodeReceipts, requestID)
		if err != nil {
			return nodeOperation{}, err
		}
		if receipt.Digest != requestDigest {
			return nodeOperation{}, persistence.Conflict("maintenance request changed")
		}
		return persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(receipt.Operation))
	}
	old, err := lookup(ctx)
	if err == nil {
		return old, nil
	}
	if !persistence.Missing(err) {
		return nil, err
	}
	if (q.Action == "install" || q.Action == "reinstall" || q.Action == "update") && !nodeVersion.MatchString(m.version) {
		return nil, manualInstallRequired()
	}
	reused := false
	var n nodeTarget
	if q.Action == "install" {
		if q.ID != "" || strings.TrimSpace(q.Name) == "" || len(q.Name) > 256 {
			return nil, core.Invalid("name", "sandbox name required")
		}
		n, err = s.validateTarget(ctx, q.Target)
		if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return nil, nodeProblem("Runtime stopping")
	}
	if len(m.running) >= 8 {
		return nil, nodeProblem("too many maintenance operations")
	}
	err = s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		existing, e := lookup(ctx)
		if e == nil {
			reused = true
			operation = existing
			return nil
		}
		if !persistence.Missing(e) {
			return e
		}
		c, e := loadNode(ctx, s.adapters.store, operation.NodeID)
		if q.Action == "install" {
			if e == nil {
				return persistence.Conflict("sandbox ID already used")
			}
			if !n.Dedicated {
				rows, err := catalog.Select[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", persistence.Query{Where: []persistence.Filter{persistence.Eq("View.Method", n.Method)}})
				if err != nil {
					return err
				}
				for _, row := range rows {
					other := row.Management
					if other == nil || row.View.State == "purged" || other.Dedicated {
						continue
					}
					same := n.Method == "docker" && other.Container == n.Container || n.Method == "wsl" && other.Distribution == n.Distribution || n.Method == "ssh" && n.Host == other.Host && n.User == other.User && n.Port == other.Port
					if !same {
						continue
					}
					if n.Method == "ssh" && n.HostKey != other.HostKey {
						return core.WithReason(nodeProblem("SSH host identity differs from the saved node"), "sandbox_ssh_host_changed")
					}
					previous, e := persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(row.View.OperationID))
					if e != nil {
						return e
					}
					operation = previous
					reused = true
					return tx.Put(ctx, nodeReceipts, requestID, nodeReceipt{operation.ID, requestDigest})
				}
			}
			if !persistence.Missing(e) {
				return e
			}
			if n.Method == "ssh" {
				v, err := m.vault.Get(ctx, p, n.CredentialID)
				if err != nil || v.Provider != "sandbox-ssh" {
					return denied()
				}
			}
			endpoint := n.Method + "://" + n.Distribution
			switch n.Method {
			case "ssh":
				endpoint = "ssh://" + n.User + "@" + net.JoinHostPort(n.Host, fmt.Sprint(n.Port))
			case "docker":
				endpoint = "docker://" + n.Container
				if n.Dedicated {
					endpoint = "docker://" + dockerNodeName(n)
				}
			}
			c = sandboxConnection{OwnerID: catalog.Scope, Management: &n, View: sandboxView{ID: operation.NodeID, Name: strings.TrimSpace(q.Name), Endpoint: endpoint, Method: n.Method, State: "installing"}}
		} else {
			if e != nil {
				return e
			}
			if c.Management == nil || c.View.Version != q.Mutation.ExpectedVersion {
				return persistence.Conflict("sandbox changed")
			}
			if c.View.OperationID != "" {
				if _, ok := m.running[c.View.OperationID]; ok {
					return persistence.Conflict("sandbox maintenance already active")
				}
			}
			if q.Action == "update" && c.View.State == "uninstalled" {
				return nodeProblem("use reinstall for an uninstalled node")
			}
			if c.View.State == "purged" {
				return nodeProblem("create a new connection after purging the node identity")
			}
			if q.Purge && (q.Action != "uninstall" || q.Confirm != c.View.Name) {
				return core.Invalid("confirmation", "confirm the sandbox name to purge its private data")
			}
			if q.Action == "update" && (q.Version == "" || q.Digest == "") {
				return core.Invalid("release", "check and confirm a target release")
			}
			if q.Action == "reinstall" && c.View.State != "uninstalled" && c.View.State != "repair" {
				return nodeProblem("node is already installed")
			}
			if q.Action == "resume" {
				prior, e := persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(c.View.OperationID))
				if e != nil {
					return e
				}
				if prior.State == "done" {
					return nodeProblem("maintenance already finished")
				}
				// Resume the original node operation and its checkpoint, never a new installation.
				operation = prior
				operation.InstallDependencies = prior.InstallDependencies || q.InstallDependencies
				operation.State = "running"
				operation.Error = ""
				operation.ErrorReason = ""
				operation.Sequence++
			}
		}
		c.View.OperationID = operation.ID
		c.View.Maintenance = operation.Stage
		c.View.Version++
		if e = saveNode(ctx, tx, c); e != nil {
			return e
		}
		if e = s.audit(ctx, p, "sandbox."+operation.Action, operation.NodeID); e != nil {
			return e
		}
		if e = tx.Put(ctx, nodeReceipts, requestID, nodeReceipt{operation.ID, requestDigest}); e != nil {
			return e
		}
		return tx.Put(ctx, nodeJobs, string(operation.ID), operation)
	})
	if err != nil {
		return nil, err
	}
	if _, ok := m.running[operation.ID]; !reused && !ok && operation.State == "running" {
		jobctx, cancel := context.WithCancel(m.ctx)
		m.running[operation.ID] = cancel
		m.wg.Go(func() {
			defer cancel()
			defer func() { m.mu.Lock(); delete(m.running, operation.ID); m.mu.Unlock() }()
			s.runNodeJob(jobctx, operation)
		})
	}
	return operation, nil
}
func (s *sandboxRouter) waitForNodeOperation(ctx context.Context, p core.Principal, raw json.RawMessage) (any, error) {
	if s.managed == nil || p.SessionID == "" {
		return nil, denied()
	}
	var q nodeRequest
	if err := decodeSandboxArgs(raw, &q); err != nil {
		return nil, err
	}
	if q.ID.Validate() != nil {
		return nil, core.Invalid("id", "operation required")
	}
	w, err := s.adapters.store.Watch(persistence.RecordSignal(nodeJobs, string(q.ID)), persistence.BucketSignal("auth.sessions"), persistence.BucketSignal("auth.accounts"))
	if err != nil {
		return nil, err
	}
	defer w.Close()
	for {
		if err := s.managed.admin.ValidatePrincipal(ctx, p); err != nil {
			return nil, err
		}
		if err := s.managed.admin.RequireAdministrator(ctx, p); err != nil {
			return nil, err
		}
		row, err := persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(q.ID))
		if err != nil {
			return nil, err
		}
		if row.Sequence != q.Sequence || row.State != "running" {
			return row, nil
		}
		s.managed.mu.Lock()
		_, running := s.managed.running[row.ID]
		s.managed.mu.Unlock()
		if !running {
			row.State = "interrupted"
			return row, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w.Done():
			return nil, nodeProblem("store closed")
		case <-w.Changes():
		}
	}
}
func (s *sandboxRouter) controlNodeJob(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
		return nil, err
	}
	m := s.managed
	m.mu.Lock()
	op, err := persistence.Load[nodeOperation](ctx, s.adapters.store, nodeJobs, string(q.ID))
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	cancel := m.running[op.ID]
	if cancel != nil && op.State == "running" && op.Stage == "waiting" && q.Action == "cancel" {
		cancel()
		m.mu.Unlock()
		return nil, nil
	}
	m.mu.Unlock()
	if cancel == nil || op.State != "running" {
		return nil, nodeProblem("maintenance is not running")
	}
	if op.Stage != "waiting" {
		return nil, nodeProblem("maintenance is not waiting for tasks")
	}
	if q.Action == "cancel" {
		return nil, nodeProblem("maintenance is no longer waiting")
	}
	c, err := loadNode(ctx, s.adapters.store, op.NodeID)
	if err != nil {
		return nil, err
	}
	client, err := s.client(ctx, p, c)
	if err != nil {
		return nil, err
	}
	_, err = client.Maintain(ctx, op.ID, "stop")
	return nil, err
}
func (s *sandboxRouter) checkpoint(ctx context.Context, c *sandboxConnection, op *nodeOperation, stage string) error {
	if stage == "switching" {
		s.managed.mu.Lock()
		defer s.managed.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	op.Stage = stage
	op.Sequence++
	c.View.Maintenance = stage
	return s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		current, err := loadNode(ctx, s.adapters.store, c.View.ID)
		if err != nil {
			return err
		}
		if current.View.OperationID != op.ID {
			return persistence.Conflict("maintenance superseded")
		}
		c.View.Name = current.View.Name
		c.View.Version = current.View.Version + 1
		if err = saveNode(ctx, tx, *c); err != nil {
			return err
		}
		return tx.Put(ctx, nodeJobs, string(op.ID), *op)
	})
}
func (s *sandboxRouter) runNodeJob(ctx context.Context, op nodeOperation) {
	c, err := loadNode(ctx, s.adapters.store, op.NodeID)
	if err != nil {
		return
	}
	err = s.executeNodeJob(ctx, &c, &op)
	op.State = "done"
	if err != nil {
		op.State = "failed"
		op.Error = "Node maintenance failed"
		var detail *core.Error
		if errors.As(err, &detail) {
			op.Error = detail.Message
			op.ErrorReason = detail.Reason
		} else if errors.Is(err, context.Canceled) {
			op.Error = "Maintenance interrupted"
		}
		if c.View.State == "installing" || c.View.State == "maintaining" {
			c.View.State = "repair"
		}
	}
	op.Sequence++
	c.View.Maintenance = ""
	// Commit terminal state even after an operator cancels or the Runtime shuts down.
	ctx = context.WithoutCancel(ctx)
	if err := s.commitNodeJob(ctx, c, op); err != nil && op.State == "done" {
		// Keep the last checkpoint so a failed registration can be retried.
		op.State, op.Error = "failed", "Could not save sandbox and resources"
		_ = s.commitNodeJob(ctx, c, op)
	}
}
func (s *sandboxRouter) commitNodeJob(ctx context.Context, c sandboxConnection, op nodeOperation) error {
	return s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		current, err := loadNode(ctx, s.adapters.store, c.View.ID)
		if err != nil {
			return err
		}
		if current.View.OperationID != op.ID {
			return persistence.Conflict("maintenance superseded")
		}
		if current.View.PublicKeySHA256 == "" && c.View.PublicKeySHA256 != "" {
			if op.State == "done" {
				if err := s.registerRemoteDefaults(ctx, c.View); err != nil {
					return err
				}
			} else {
				c = current
				c.View.State, c.View.Maintenance = "repair", ""
			}
		}
		c.View.Version = current.View.Version + 1
		c.View.Name = current.View.Name
		if err = saveNode(ctx, tx, c); err != nil {
			return err
		}
		return tx.Put(ctx, nodeJobs, string(op.ID), op)
	})
}
func (s *sandboxRouter) verifyNode(ctx context.Context, r nodeRunner, c *sandboxConnection, release nodeRelease) error {
	output, err := r.run(ctx, nil, r.nodeArgs("connection-code")...)
	if err != nil {
		return core.WithReason(nodeProblem("node connection code unavailable"), "sandbox_starting")
	}
	pin, token, err := sandboxidentity.Decode(strings.TrimSpace(string(output)))
	clear(output)
	if err != nil {
		return nodeProblem("invalid installed node identity")
	}
	if len(c.Secret) > 0 {
		previous, err := s.nodeToken(*c)
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(previous.Reveal()), []byte(token.Reveal())) != 1 {
			return nodeProblem("installed node credential changed")
		}
	}
	if c.View.PublicKeySHA256 != "" && c.View.PublicKeySHA256 != pin {
		return nodeProblem("installed node identity changed")
	}
	client, err := s.managedClient(*c, pin, token)
	if err != nil {
		return err
	}
	info, err := client.Info(ctx)
	if err != nil {
		return err
	}
	if info.Build.Version != release.Version || info.Build.Commit != release.Commit || info.Build.OS != release.OS || info.Build.Arch != release.Arch {
		return nodeProblem("running node differs from the selected release")
	}
	before := c.View.Info
	if (before.Enabled && !info.Enabled) || (before.Storage && !info.Storage) || (before.Capabilities.Shell && !info.Capabilities.Shell) || (before.Capabilities.FullAccess && !info.Capabilities.FullAccess) {
		return nodeProblem("previously enabled capabilities unavailable after update")
	}
	nonce := make([]byte, s.cipher.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	c.Secret = s.cipher.Seal(nonce, nonce, []byte(token.Reveal()), []byte(persistence.Key(catalog.Scope, c.View.ID)))
	c.View.PublicKeySHA256 = pin
	c.View.Info = info
	return nil
}
func (s *sandboxRouter) executeNodeJob(ctx context.Context, c *sandboxConnection, op *nodeOperation) error {
	r, err := s.runner(ctx, *c)
	if err != nil {
		return err
	}
	defer r.close()
	original := *c.Management
	if original.Method == "docker" && !original.Dedicated {
		if err := checkContainerVolume(ctx, original.Container); err != nil {
			return err
		}
	}
	prev := c.View.Info.Build
	resuming := op.Sequence > 1 && (op.Stage == "switching" || op.Stage == "applying" || op.Stage == "verifying" || op.Stage == "restoring")
	if resuming && op.PreviousContainer != "" {
		original.Container = op.PreviousContainer
		original.ImageID = op.PreviousImage
	}
	if resuming && op.Action != "uninstall" {
		if original.Dedicated {
			id, e := lookupNodeContainer(ctx, original, dockerNodeName(original))
			if e != nil {
				return e
			}
			if id != "" {
				c.Management.Container = id
				r.node = *c.Management
			}
		}
		if err = s.verifyNode(ctx, r, c, op.Release); err == nil {
			c.View.State = "available"
			return nil
		}
		if op.Action == "update" && op.BackupReady {
			if e := s.rollbackNode(ctx, r, original, *c.Management, op); e != nil {
				return nodeProblem("cannot verify interrupted update or restore its backup")
			}
			c.Management = &original
			r.node = original
			old := nodeRelease{Version: prev.Version, Commit: prev.Commit, OS: prev.OS, Arch: prev.Arch}
			if e := s.verifyNode(ctx, r, c, old); e != nil {
				return nodeProblem("previous version needs verification")
			}
			c.View.State = "available"
			return nodeProblem("interrupted update restored to the previous version")
		}
		if c.View.PublicKeySHA256 != "" {
			if b, e := r.run(ctx, nil, r.nodeArgs("connection-code")...); e == nil {
				pin, _, e := sandboxidentity.Decode(strings.TrimSpace(string(b)))
				clear(b)
				if e != nil || pin != c.View.PublicKeySHA256 {
					return nodeProblem("node identity changed while maintenance was interrupted")
				}
			}
		}
	}
	if op.Action != "uninstall" {
		rel, e := s.planRelease(ctx, r)
		if e != nil {
			return e
		}
		if op.Release.Digest != "" && (op.Release.Version != rel.Version || op.Release.Digest != rel.Digest) {
			return nodeProblem("target release changed; check again")
		}
		if op.Action == "update" {
			n, ok := updates.Compare(rel.Version, prev.Version)
			if !ok || n < 0 {
				return nodeProblem("cannot update to an older or incomparable release")
			}
			if rel.Version == prev.Version && rel.Commit == prev.Commit && c.View.State == "available" {
				return s.verifyNode(ctx, r, c, rel)
			}
		}
		op.Release = rel
		if err = s.checkpoint(ctx, c, op, "staging"); err != nil {
			return err
		}
		if err = s.stageNode(ctx, r, rel); err != nil {
			return err
		}
		if err = s.prepareSSHDependencies(ctx, r, rel, op.InstallDependencies); err != nil {
			return err
		}
	}
	if op.Action == "uninstall" && op.Purge && c.View.State == "uninstalled" && original.Method != "docker" {
		osName, arch, e := targetPlatform(ctx, r)
		if e != nil {
			return e
		}
		rel, e := s.managed.versionRelease(ctx, prev.Version, osName, arch)
		if e != nil {
			return e
		}
		if e = s.stageNode(ctx, r, rel); e != nil {
			return e
		}
		op.Release = rel
	}
	var client *sm.Client
	if len(c.Secret) > 0 && c.View.State != "uninstalled" && !resuming {
		client, err = s.client(ctx, core.Principal{}, *c)
		if err != nil {
			return err
		}
		count, e := client.Maintain(ctx, op.ID, "drain")
		if e != nil {
			return e
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = client.Maintain(cleanup, op.ID, "release")
		}()
		op.Active = count
		if err = s.checkpoint(ctx, c, op, "waiting"); err != nil {
			return err
		}
		if op.Force {
			if _, err = client.Maintain(ctx, op.ID, "stop"); err != nil {
				return err
			}
		}
		client.HTTP.Timeout = 0
		if _, err = client.Maintain(ctx, op.ID, "wait"); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

	}
	c.View.State = "maintaining"
	if err = s.checkpoint(ctx, c, op, "switching"); err != nil {
		return err
	}
	if op.Action == "uninstall" {
		if original.Dedicated {
			err = removeDedicated(ctx, original, op.Purge)
		} else {
			kind := "retain"
			if op.Purge {
				kind = "purge"
			}
			err = r.action(ctx, nil, "uninstall", kind, op.Release.Digest)
		}
		if err != nil {
			return err
		}
		c.View.State = "uninstalled"
		if op.Purge {
			c.View.State = "purged"
			c.Secret = nil
			c.View.PublicKeySHA256 = ""
			c.Management.CredentialID = ""
		}
		return nil
	}
	if op.Action == "update" {
		if original.Dedicated {
			if _, err = retireNodeContainer(ctx, original); err != nil {
				return err
			}
			if err = privateVolumeAction(ctx, original, "backup", string(op.ID)); err != nil {
				_, renameErr := dockerRun(ctx, "rename", original.Container, dockerNodeName(original))
				if renameErr == nil {
					_, renameErr = dockerRun(ctx, "start", original.Container)
				}
				return errors.Join(err, renameErr)
			}
		} else if err = r.action(ctx, nil, "backup", string(op.ID)); err != nil {
			return err
		}
	}
	if op.Action == "update" {
		op.BackupReady = true
		op.PreviousContainer = original.Container
		op.PreviousImage = original.ImageID
	}
	if err = s.checkpoint(ctx, c, op, "applying"); err != nil {
		return err
	}
	updated, err := r.apply(ctx, op.Release)
	if err == nil {
		c.Management = &updated
		r.node = updated
		if err = s.checkpoint(ctx, c, op, "verifying"); err != nil {
			return err
		}
		if updated.Method == "docker" {
			err = waitContainerReady(ctx, func() error { return s.verifyNode(ctx, r, c, op.Release) })
		} else {
			err = s.verifyNode(ctx, r, c, op.Release)
		}
	}
	if err != nil {
		if op.Action != "update" {
			return err
		}
		if e := s.checkpoint(ctx, c, op, "restoring"); e != nil {
			return e
		}
		if e := s.rollbackNode(ctx, r, original, updated, op); e != nil {
			return nodeProblem("update failed and rollback needs repair")
		}
		c.Management = &original
		r.node = original
		if e := s.verifyNode(ctx, r, c, nodeRelease{Version: prev.Version, Commit: prev.Commit, OS: prev.OS, Arch: prev.Arch}); e != nil {
			return nodeProblem("previous version restored; capability verification failed")
		}
		c.View.State = "available"
		return nodeProblem("update failed; previous version verified and restored")
	}
	c.View.State = "available"
	if op.Action == "update" {
		if original.Dedicated {
			if err = privateVolumeAction(ctx, original, "clean", string(op.ID)); err == nil {
				_, err = dockerRun(ctx, "rm", original.Container)
			}
		} else {
			err = r.action(ctx, nil, "cleanup", string(op.ID))
		}
	}
	return err
}
func (s *sandboxRouter) rollbackNode(ctx context.Context, r nodeRunner, old, new nodeTarget, op *nodeOperation) error {
	if old.Dedicated {
		name := dockerNodeName(old)
		id, err := lookupNodeContainer(ctx, old, name)
		if err != nil {
			return err
		}
		if id != "" && id != old.Container {
			if _, err = dockerRun(ctx, "stop", id); err != nil {
				return err
			}
			if _, err = dockerRun(ctx, "rm", id); err != nil {
				return err
			}
		}
		if err = privateVolumeAction(ctx, old, "restore", string(op.ID)); err != nil {
			return err
		}
		if id != old.Container {
			_, err = dockerRun(ctx, "rename", old.Container, name)
		}
		if err != nil {
			return err
		}
		_, err = dockerRun(ctx, "start", old.Container)
		return err
	}
	if err := r.action(ctx, nil, "restore", string(op.ID), op.Release.Digest); err != nil {
		return err
	}
	if old.Method == "docker" {
		return r.startContainerNode(ctx)
	}
	return nil
}

func waitContainerReady(ctx context.Context, verify func() error) error {
	// docker start/exec acknowledges the process before it has opened its TLS socket.
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := verify()
		if err == nil || attempt == 30 || (core.ReasonOf(err) != "sandbox_starting" && core.ReasonOf(err) != "sandbox_unreachable") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *sandboxRouter) reconnectNode(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	if err := q.Mutation.Validate(true); err != nil {
		return nil, err
	}
	if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
		return nil, err
	}
	c, err := loadNode(ctx, s.adapters.store, q.ID)
	if err != nil {
		return nil, err
	}
	if c.Management == nil || c.View.State != "disconnected" || c.View.Version != q.Mutation.ExpectedVersion {
		return nil, persistence.Conflict("select a disconnected managed node")
	}
	client, err := s.client(ctx, p, c)
	if err != nil {
		return nil, err
	}
	info, err := client.Info(ctx)
	if err != nil {
		return nil, err
	}
	err = s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		current, e := loadNode(ctx, s.adapters.store, c.View.ID)
		if e != nil {
			return e
		}
		if current.View.Version != c.View.Version || current.View.Maintenance != "" {
			return persistence.Conflict("sandbox changed")
		}
		current.View.State = "available"
		current.View.Info = info
		current.View.Version++
		if e = s.audit(ctx, p, "sandbox.reconnect", q.ID); e != nil {
			return e
		}
		return saveNode(ctx, tx, current)
	})
	return nil, err
}

package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"molr.ai/runtime/internal/auth"
	"molr.ai/runtime/internal/buildinfo"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/config"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/credential"
	"molr.ai/runtime/internal/persistence"
	"molr.ai/runtime/internal/updates"
)

const sshProfiles = "sandbox.ssh-profiles"

type nodeTarget struct {
	Method, Host, User, HostKey, Container, Distribution string
	ImageID                                              string
	Port                                                 int
	CredentialID                                         core.ID
	Instance                                             string
	Dedicated                                            bool
}

func (n nodeTarget) binding() string {
	return strings.Join([]string{n.User, net.JoinHostPort(n.Host, strconv.Itoa(n.Port)), n.HostKey}, "\n")
}

type savedSSHProfile struct {
	ID, CredentialID               core.ID
	Label, Host, User, Fingerprint string
	Port                           int
}
type temporarySSHLogin struct {
	signer   ssh.Signer
	password string
	owner    core.Principal
}
type sshSecret struct{ Key, Password, Passphrase, Binding string }
type nodeClientCache struct {
	key       string
	transport *http.Transport
}
type sandboxManagement struct {
	clients         map[core.ID]nodeClientCache
	admin           *auth.Manager
	vault           *credential.Vault
	source, version string
	sshDir, account string
	mu              sync.Mutex
	unlocked        map[core.ID]temporarySSHLogin
	stop            context.CancelFunc
	ctx             context.Context
	wg              sync.WaitGroup
	running         map[core.ID]context.CancelFunc
}

func newSandboxManagement(cfg config.Config, identity *auth.Manager, vault *credential.Vault) *sandboxManagement {
	m := &sandboxManagement{admin: identity, vault: vault, version: buildinfo.Version, source: cfg.Updates.Source, unlocked: map[core.ID]temporarySSHLogin{}}
	if installation := updates.ReadInstallation(cfg.ConfigPath, cfg.Updates.Source); installation != nil && m.source == "" {
		m.source = installation.Source
	}
	m.ctx, m.stop = context.WithCancel(context.Background())
	m.running = map[core.ID]context.CancelFunc{}
	m.clients = map[core.ID]nodeClientCache{}
	if a, err := user.Current(); err == nil {
		m.account = a.Username
		m.sshDir = filepath.Join(a.HomeDir, ".ssh")
		if home, e := os.UserHomeDir(); e == nil && filepath.IsAbs(home) {
			m.sshDir = filepath.Join(home, ".ssh")
		}
	}
	return m
}

type nodeRequest struct {
	Action, Name, File, Revision, Passphrase, Password, Verification, Confirm, Version, Digest string
	Remember, Force, Purge, InstallDependencies                                                bool
	Sequence                                                                                   int64
	ID, ProfileID                                                                              core.ID
	Target                                                                                     nodeTarget
	Mutation                                                                                   core.Mutation
}

var machineName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)
var linuxUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@-]{0,127}$`)
var instanceID = regexp.MustCompile(`^[a-f0-9]{24}$`)

func validateSSH(n nodeTarget) error {
	if (net.ParseIP(n.Host) == nil && !machineName.MatchString(n.Host)) || !linuxUser.MatchString(n.User) || n.Port < 1 || n.Port > 65535 {
		return core.Invalid("target", "valid SSH host, port and user required")
	}
	return nil
}
func (s *sandboxRouter) checkSSHBinding(ctx context.Context, node, id core.ID, binding string) error {
	c, err := catalog.Load[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", node)
	if err != nil {
		return err
	}
	if c.Management == nil || c.Management.Method != "ssh" || c.Management.CredentialID != id || c.Management.binding() != binding || c.OwnerID != catalog.Scope || c.View.ID != node {
		return denied()
	}
	return nil
}
func checkSSHCredentialDelete(ctx context.Context, store persistence.Store, id core.ID) error {
	for _, b := range []struct{ bucket, field string }{{sshProfiles, "CredentialID"}, {"sandbox.connections", "Management.CredentialID"}} {
		rows, err := persistence.Select[json.RawMessage](ctx, store, b.bucket, persistence.Query{Where: []persistence.Filter{persistence.Eq(b.field, id)}, Limit: 1})
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			return core.NewError(core.Conflict, "SSH credential is still referenced")
		}
	}
	return nil
}
func (s *sandboxRouter) nodeOptions(ctx context.Context) (any, error) {
	profiles, err := persistence.Select[savedSSHProfile](ctx, s.adapters.store, sshProfiles, persistence.Query{})
	if err != nil {
		return nil, err
	}
	name, _ := os.Hostname()
	return map[string]any{"Machine": name, "OS": runtime.GOOS, "Profiles": profiles, "ManualInstallOnly": !nodeVersion.MatchString(s.managed.version)}, nil
}

func (s *sandboxRouter) manageNode(ctx context.Context, p core.Principal, raw json.RawMessage) (any, error) {
	m := s.managed
	if m == nil || p.SessionID == "" || p.TokenID != "" {
		return nil, denied()
	}
	if err := m.admin.RequireAdministrator(ctx, p); err != nil {
		return nil, err
	}
	var q nodeRequest
	if err := decodeSandboxArgs(raw, &q); err != nil {
		return nil, err
	}
	switch q.Action {
	case "options":
		return s.nodeOptions(ctx)
	case "ssh-references":
		return s.sshReferences(ctx, q.ProfileID)
	case "ssh-preview":
		preview, e := inspectSSHDirectory(m.sshDir, m.account)
		if e != nil {
			return nil, core.WithReason(nodeProblem("cannot read SSH import candidates"), "sandbox_ssh_directory")
		}
		return preview, nil
	case "ssh-probe":
		return s.probeSSH(ctx, q.Target)
	case "targets":
		return localNodeTargets(ctx, q.Target.Method)
	case "ssh-save":
		return s.saveSSH(ctx, p, q)
	case "ssh-unlock":
		return nil, s.unlockSSH(ctx, p, q)
	case "ssh-forget":
		return nil, s.forgetSSH(ctx, p, q)
	case "ssh-rename":
		return nil, s.renameSSHProfile(ctx, p, q)
	case "uninstall-plan":
		return s.uninstallPlan(ctx, q.ID)
	case "reconnect":
		return s.reconnectNode(ctx, p, q)
	case "check", "inspect":
		return s.nodeStatus(ctx, p, q)
	case "cancel", "stop-tasks":
		return s.controlNodeJob(ctx, p, q)
	case "ssh-unbind":
		return nil, s.unbindSSH(ctx, p, q)
	case "ssh-bind":
		return s.bindNodeProfile(ctx, p, q)
	case "install", "update", "uninstall", "reinstall", "resume":
		return s.changeNode(ctx, p, q)
	default:
		return nil, core.Invalid("action", "unknown sandbox management action")
	}
}

func (s *sandboxRouter) saveSSH(ctx context.Context, p core.Principal, q nodeRequest) (any, error) {
	if err := q.Mutation.Validate(false); err != nil {
		return nil, err
	}
	m := s.managed
	if len(q.Name) > 256 || strings.TrimSpace(q.Name) == "" {
		return nil, core.Invalid("name", "credential name required")
	}
	if q.Target.Host != "" {
		if err := validateSSH(q.Target); err != nil {
			return nil, err
		}
	}
	var value sshSecret
	fingerprint := ""
	var signer ssh.Signer
	if q.File != "" {
		preview, err := inspectSSHDirectory(m.sshDir, m.account)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(preview.Keys, func(k sshCandidate) bool { return k.File == q.File && k.Revision == q.Revision })
		if i < 0 {
			return nil, core.NewError(core.Conflict, "SSH candidate changed; preview again")
		}
		root, err := os.OpenRoot(m.sshDir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		key, info, err := sshRead(root, q.File, true, 48<<10)
		if err != nil {
			return nil, err
		}
		defer clear(key)
		if sshKeyRevision(info)+":"+preview.Keys[i].Fingerprint != q.Revision {
			return nil, core.NewError(core.Conflict, "SSH key changed")
		}
		signer, err = parseNodeSigner(key, q.Passphrase)
		if err != nil {
			return nil, err
		}
		fingerprint = ssh.FingerprintSHA256(signer.PublicKey())
		if preview.Keys[i].Fingerprint != "" && preview.Keys[i].Fingerprint != fingerprint {
			return nil, core.Invalid("key", "private and public key mismatch")
		}
		value.Key = string(key)
		if q.Remember {
			value.Passphrase = q.Passphrase
		}
	} else if q.Password != "" {
		if err := validateSSH(q.Target); err != nil {
			return nil, err
		}
		if q.Target.HostKey == "" {
			return nil, core.Invalid("host_key", "verify host before storing a password")
		}
		if q.Remember {
			value.Password = q.Password
		}
		value.Binding = q.Target.binding()
	} else if q.Target.CredentialID == "" && q.Target.Host == "" {
		return nil, core.Invalid("credential", "select a key or host configuration")
	}
	var out savedSSHProfile
	err := s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		id := q.Target.CredentialID
		var matched *savedSSHProfile
		if fingerprint != "" {
			profiles, e := persistence.Select[savedSSHProfile](ctx, s.adapters.store, sshProfiles, persistence.Query{Where: []persistence.Filter{persistence.Eq("Fingerprint", fingerprint)}})
			if e != nil {
				return e
			}
			for _, profile := range profiles {
				id = profile.CredentialID
				if profile.Label == q.Name && profile.Host == q.Target.Host && profile.Port == q.Target.Port && profile.User == q.Target.User {
					matched = &profile
					break
				}
			}
		}
		if (value.Key != "" && id == "") || value.Binding != "" {
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			defer clear(data)
			v, err := m.vault.Put(ctx, p, credential.PutRequest{Mutation: q.Mutation, Provider: "sandbox-ssh", Label: q.Name, Value: core.NewSecret(string(data)), Verification: auth.Verification{Token: core.NewSecret(q.Verification)}})
			if err != nil {
				return err
			}
			id = v.ID
		} else {
			if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
				return err
			}
			if id != "" {
				v, err := m.vault.Get(ctx, p, id)
				if err != nil || v.Provider != "sandbox-ssh" {
					return denied()
				}
			}
		}
		out = savedSSHProfile{ID: core.ID("sp_" + digestBytes([]byte(string(p.OwnerID) + "/" + q.Mutation.IdempotencyKey))[:24]), CredentialID: id, Label: q.Name, Host: q.Target.Host, User: q.Target.User, Port: q.Target.Port, Fingerprint: fingerprint}
		if matched != nil {
			out = *matched
			return nil
		}
		var old savedSSHProfile
		err := tx.Get(ctx, sshProfiles, string(out.ID), &old)
		if err == nil && old != out {
			return core.NewError(core.Conflict, "SSH profile changed")
		}
		if err != nil && !persistence.Missing(err) {
			return err
		}
		return tx.Put(ctx, sshProfiles, string(out.ID), out)
	})
	if err == nil && !q.Remember && (q.Password != "" || signer != nil && q.Passphrase != "") {
		m.mu.Lock()
		m.unlocked[out.CredentialID] = temporarySSHLogin{owner: p, signer: signer, password: q.Password}
		m.mu.Unlock()
	}
	return out, err
}
func parseNodeSigner(key []byte, pass string) (ssh.Signer, error) {
	signer, err := ssh.ParsePrivateKey(key)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if pass == "" {
			return nil, core.WithReason(core.Invalid("passphrase", "SSH key needs a passphrase"), "sandbox_ssh_passphrase")
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(pass))
	}
	if err != nil {
		return nil, core.WithReason(core.Invalid("key", "invalid private key or passphrase"), "sandbox_ssh_key_invalid")
	}
	return signer, nil
}
func (s *sandboxRouter) unlockSSH(ctx context.Context, p core.Principal, q nodeRequest) error {
	if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
		return err
	}
	c, err := catalog.Load[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", q.ID)
	if err != nil {
		return err
	}
	n := c.Management
	if n == nil || n.Method != "ssh" {
		return denied()
	}
	return s.managed.vault.WithSandboxSSH(ctx, q.ID, n.CredentialID, n.binding(), func(raw core.Secret) error {
		var v sshSecret
		if err := json.Unmarshal([]byte(raw.Reveal()), &v); err != nil {
			return err
		}
		if v.Key == "" && v.Binding == n.binding() && q.Passphrase != "" {
			s.managed.mu.Lock()
			s.managed.unlocked[n.CredentialID] = temporarySSHLogin{owner: p, password: q.Passphrase}
			s.managed.mu.Unlock()
			return nil
		}
		signer, err := parseNodeSigner([]byte(v.Key), q.Passphrase)
		if err != nil {
			return err
		}
		s.managed.mu.Lock()
		s.managed.unlocked[n.CredentialID] = temporarySSHLogin{signer: signer, owner: p}
		s.managed.mu.Unlock()
		return nil
	})
}
func (s *sandboxRouter) forgetSSH(ctx context.Context, p core.Principal, q nodeRequest) error {
	return s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		var profile savedSSHProfile
		if err := tx.Get(ctx, sshProfiles, string(q.ProfileID), &profile); err != nil {
			return err
		}
		if err := tx.Delete(ctx, sshProfiles, string(q.ProfileID)); err != nil {
			return err
		}
		if profile.CredentialID != "" {
			others, e := persistence.Select[savedSSHProfile](ctx, s.adapters.store, sshProfiles, persistence.Query{Where: []persistence.Filter{persistence.Eq("CredentialID", profile.CredentialID)}, Limit: 1})
			if e != nil {
				return e
			}
			if len(others) > 0 {
				if e = s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.delete"); e != nil {
					return e
				}
				return s.audit(ctx, p, "sandbox.ssh.forget-profile", q.ProfileID)
			}
			if err := checkSSHCredentialDelete(ctx, s.adapters.store, profile.CredentialID); err != nil {
				return err
			}
			c, err := s.managed.vault.Get(ctx, p, profile.CredentialID)
			if err != nil {
				return err
			}
			q.Mutation.ExpectedVersion = c.Version
			if err = s.managed.vault.Delete(ctx, p, credential.DeleteRequest{ID: c.ID, Mutation: q.Mutation, Verification: auth.Verification{Token: core.NewSecret(q.Verification)}}); err != nil {
				return err
			}
			s.managed.mu.Lock()
			delete(s.managed.unlocked, c.ID)
			s.managed.mu.Unlock()
		} else if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.delete"); err != nil {
			return err
		}
		return s.audit(ctx, p, "sandbox.ssh.forget", q.ProfileID)
	})
}
func (s *sandboxRouter) renameSSHProfile(ctx context.Context, p core.Principal, q nodeRequest) error {
	if len(q.Name) > 256 || q.Name == "" {
		return core.Invalid("name", "label required")
	}
	return s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.put"); err != nil {
			return err
		}
		var profile savedSSHProfile
		if err := tx.Get(ctx, sshProfiles, string(q.ProfileID), &profile); err != nil {
			return err
		}
		profile.Label = q.Name
		if err := s.audit(ctx, p, "sandbox.ssh.rename", q.ProfileID); err != nil {
			return err
		}
		return tx.Put(ctx, sshProfiles, string(q.ProfileID), profile)
	})
}
func newNodeInstance() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func nodeProblem(message string) error {
	return core.NewError(core.FailedPrecondition, fmt.Sprintf("sandbox: %s", message))
}

func (s *sandboxRouter) sshReferences(ctx context.Context, id core.ID) ([]string, error) {
	profile, err := persistence.Load[savedSSHProfile](ctx, s.adapters.store, sshProfiles, string(id))
	if err != nil {
		return nil, err
	}
	names := []string{}
	if profile.CredentialID == "" {
		return names, nil
	}
	rows, err := persistence.Select[sandboxConnection](ctx, s.adapters.store, "sandbox.connections", persistence.Query{Where: []persistence.Filter{persistence.Eq("Management.CredentialID", profile.CredentialID)}})
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		names = append(names, c.View.Name)
	}
	return names, nil
}

func (s *sandboxRouter) temporarySSHLogin(ctx context.Context, id core.ID) temporarySSHLogin {
	m := s.managed
	m.mu.Lock()
	entry := m.unlocked[id]
	m.mu.Unlock()
	if entry.owner.SessionID == "" || m.admin.ValidatePrincipal(ctx, entry.owner) != nil || m.admin.RequireAdministrator(ctx, entry.owner) != nil {
		m.mu.Lock()
		if m.unlocked[id].owner == entry.owner {
			delete(m.unlocked, id)
		}
		m.mu.Unlock()
		return temporarySSHLogin{}
	}
	return entry
}

func (s *sandboxRouter) unbindSSH(ctx context.Context, p core.Principal, q nodeRequest) error {
	return s.adapters.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error {
		if err := s.verify(ctx, p, auth.Verification{Token: core.NewSecret(q.Verification)}, "credential.delete"); err != nil {
			return err
		}
		c, err := loadNode(ctx, s.adapters.store, q.ID)
		if err != nil {
			return err
		}
		if c.Management == nil || c.Management.Method != "ssh" || c.View.Version != q.Mutation.ExpectedVersion || c.View.Maintenance != "" || (c.View.State != "disconnected" && c.View.State != "uninstalled" && c.View.State != "repair") {
			return nodeProblem("disconnect the node before unlinking its SSH credential")
		}
		c.Management.CredentialID = ""
		c.View.Version++
		if err = s.audit(ctx, p, "sandbox.ssh.unlink", q.ID); err != nil {
			return err
		}
		return saveNode(ctx, tx, c)
	})
}

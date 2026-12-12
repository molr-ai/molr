package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/config"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/persistence"
)

func TestSandboxSSHImportAndBoundUse(t *testing.T) {
	f := newResourceAccessFixture(t, func(c *config.Config, _ string) { c.Sandbox.Enabled = false })
	router := f.b.remote
	m := router.managed
	dir := t.TempDir()
	m.sshDir = dir
	m.account = "fixture"
	_, key, err := ed25519.GenerateKey(rand.Reader)
	need(t, err)
	block, err := ssh.MarshalPrivateKeyWithPassphrase(key, "fixture", []byte("sample passphrase"))
	need(t, err)
	want, err := ssh.NewSignerFromKey(key)
	need(t, err)
	need(t, os.WriteFile(filepath.Join(dir, "identity"), pem.EncodeToMemory(block), 0600))
	if runtime.GOOS == "windows" {
		t.Skip("synthetic private-key ACL fixture is Unix-specific")
	}
	need(t, os.Mkdir(filepath.Join(dir, "config.d"), 0700))
	need(t, os.WriteFile(filepath.Join(dir, "config"), []byte("Include config.d/*.conf\nHost *\n User default\n Port 22\n"), 0600))
	need(t, os.WriteFile(filepath.Join(dir, "config.d", "hosts.conf"), []byte("Host builder\n HostName sandbox.example.test\n User build\n Port 2222\n IdentityFile ~/.ssh/identity\nHost indirect\n ProxyJump gateway\n"), 0600))
	ctx := t.Context()
	preview, err := inspectSSHDirectory(dir, "fixture")
	need(t, err)
	if len(preview.Hosts) != 2 || preview.Hosts[0].Port != 2222 || preview.Hosts[0].User != "build" || preview.Hosts[1].Problem == "" || len(preview.Keys) != 1 {
		t.Fatalf("unexpected preview %+v", preview)
	}
	q := nodeRequest{Action: "ssh-save", File: "identity", Revision: preview.Keys[0].Revision, Name: "fixture", Passphrase: "incorrect", Mutation: core.Mutation{IdempotencyKey: "import"}}
	if _, err := router.saveSSH(ctx, f.owner, q); err == nil {
		t.Fatal("accepted invalid passphrase")
	}
	q.Passphrase = "sample passphrase"
	out, err := router.saveSSH(ctx, f.owner, q)
	need(t, err)
	p := out.(savedSSHProfile)
	q.Mutation.IdempotencyKey = "import-again"
	again, err := router.saveSSH(ctx, f.owner, q)
	need(t, err)
	if again.(savedSSHProfile).ID != p.ID {
		t.Fatal("duplicate key and profile")
	}
	if p.Fingerprint != ssh.FingerprintSHA256(want.PublicKey()) {
		t.Fatal("wrong key fingerprint")
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), q.Passphrase) {
		t.Fatal("secret in response")
	}
	n := nodeTarget{Method: "ssh", Host: "sandbox.example.test", Port: 2222, User: "build", HostKey: "fixture-pin", CredentialID: p.CredentialID, Instance: newNodeInstance()}
	c := sandboxConnection{Management: &n, OwnerID: catalog.Scope, View: sandboxView{ID: "sb_fixture", State: "available", Name: "fixture"}}
	need(t, f.b.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error { return saveNode(ctx, tx, c) }))
	used := 0
	use := func(secret core.Secret) error {
		var s sshSecret
		need(t, json.Unmarshal([]byte(secret.Reveal()), &s))
		if s.Key == "" || s.Passphrase != "" {
			t.Fatal("wrong encrypted material or persisted temporary passphrase")
		}
		used++
		return nil
	}
	need(t, m.vault.WithSandboxSSH(ctx, c.View.ID, p.CredentialID, n.binding(), use))
	if err := m.vault.WithSandboxSSH(ctx, c.View.ID, p.CredentialID, "different target", use); err == nil || used != 1 {
		t.Fatal("wrong destination allowed")
	}
	if err := m.vault.TestSandboxSSH(ctx, f.owner, p.CredentialID, use); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.TestSandboxSSH(ctx, f.execution.Principal, p.CredentialID, use); err == nil {
		t.Fatal("assistant received SSH credential")
	}
	if err := m.vault.WithOwnerSecret(ctx, f.owner, p.CredentialID, "sandbox-ssh", use); err == nil {
		t.Fatal("generic credential consumer received SSH key")
	}
	if err = router.forgetSSH(ctx, f.owner, nodeRequest{ProfileID: p.ID, Mutation: core.Mutation{IdempotencyKey: "forget"}}); err == nil {
		t.Fatal("deleted referenced credential")
	}
	if refs, e := router.sshReferences(ctx, p.ID); e != nil || len(refs) != 1 || refs[0] != "fixture" {
		t.Fatalf("references %v %v", refs, e)
	}
}
func TestSandboxSSHDirectoryRejectsEscapingIncludes(t *testing.T) {
	dir := t.TempDir()
	need(t, os.WriteFile(filepath.Join(dir, "config"), []byte("Include ../outside.conf\n"), 0600))
	if _, err := inspectSSHDirectory(dir, "test"); err == nil {
		t.Fatal("accepted include outside SSH directory")
	}
}

func TestContainerReadinessBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := time.Now()
		err := waitContainerReady(ctx, func() error { calls++; return core.WithReason(nodeProblem("starting"), "sandbox_starting") })
		if err == nil || calls != 31 || time.Since(start) != 15*time.Second {
			t.Fatal(calls, time.Since(start), err)
		}
		calls = 0
		err = waitContainerReady(ctx, func() error { calls++; return nil })
		time.Sleep(time.Hour)
		if err != nil || calls != 1 {
			t.Fatal("idle readiness checks", calls)
		}
		calls = 0
		err = waitContainerReady(ctx, func() error { calls++; cancel(); return core.WithReason(nodeProblem("starting"), "sandbox_starting") })
		if err != context.Canceled || calls != 1 {
			t.Fatal("cancellation", calls, err)
		}
	})
}

func TestManagedSandboxDevelopmentRequiresManualInstall(t *testing.T) {
	f := newResourceAccessFixture(t, func(c *config.Config, _ string) { c.Sandbox.Enabled = false })
	s := f.b.remote
	s.managed.version = "1.2.3-rc.1"
	options, err := s.nodeOptions(t.Context())
	need(t, err)
	if options.(map[string]any)["ManualInstallOnly"] != true {
		t.Fatal(options)
	}
	q := nodeRequest{Action: "install", Name: "fixture", Mutation: core.Mutation{IdempotencyKey: "unsupported-install"}}
	if _, err = s.changeNode(t.Context(), f.owner, q); core.ReasonOf(err) != manualInstallReason {
		t.Fatal(err)
	}
	s.managed.version = "1.2.3"
	options, err = s.nodeOptions(t.Context())
	need(t, err)
	if options.(map[string]any)["ManualInstallOnly"] != false {
		t.Fatal(options)
	}
}

func TestManagedSandboxRequestIsIdempotentAcrossResume(t *testing.T) {
	f := newResourceAccessFixture(t, func(c *config.Config, _ string) { c.Sandbox.Enabled = false })
	s := f.b.remote
	s.managed.version = "1.2.3"
	n := nodeTarget{Method: "wsl", Distribution: "fixture", Instance: newNodeInstance()}
	c := sandboxConnection{OwnerID: catalog.Scope, View: sandboxView{ID: "sb_fixture", Method: "wsl", State: "purged", Version: 9}, Management: &n}
	need(t, f.b.store.Write(t.Context(), func(ctx context.Context, tx persistence.Tx) error { return saveNode(ctx, tx, c) }))
	q := nodeRequest{Action: "reinstall", ID: c.View.ID, Mutation: core.Mutation{ExpectedVersion: 9, IdempotencyKey: "reinstall-purged"}}
	if _, err := s.changeNode(t.Context(), f.owner, q); err == nil {
		t.Fatal("reused a purged identity")
	}
	key := "nm_" + digestBytes([]byte(string(f.owner.OwnerID) + "/" + q.Mutation.IdempotencyKey))[:24]
	raw, _ := json.Marshal(q)
	old := nodeOperation{ID: "prior-operation", NodeID: c.View.ID, State: "done", Action: "reinstall"}
	need(t, f.b.store.Write(t.Context(), func(ctx context.Context, tx persistence.Tx) error {
		if err := tx.Put(ctx, nodeJobs, string(old.ID), old); err != nil {
			return err
		}
		return tx.Put(ctx, nodeReceipts, key, nodeReceipt{old.ID, digestBytes(raw)})
	}))
	v, err := s.changeNode(t.Context(), f.owner, q)
	need(t, err)
	if v.(nodeOperation).ID != old.ID {
		t.Fatal("maintenance replay created an operation")
	}
	q.Purge = true
	if _, err = s.changeNode(t.Context(), f.owner, q); err == nil {
		t.Fatal("different request reused receipt")
	}
}

func TestDisconnectManagedSandboxInRepair(t *testing.T) {
	f := newResourceAccessFixture(t, func(c *config.Config, _ string) { c.Sandbox.Enabled = false })
	ctx := t.Context()
	s := f.b.remote
	c := sandboxConnection{OwnerID: catalog.Scope, View: sandboxView{ID: "sb_fixture", Method: "ssh", State: "repair", Version: 2}, Management: &nodeTarget{Method: "ssh"}}
	save := func() {
		need(t, f.b.store.Write(ctx, func(ctx context.Context, tx persistence.Tx) error { return saveNode(ctx, tx, c) }))
	}
	disconnect := func(version core.Version) error {
		raw, err := json.Marshal(map[string]any{"ID": c.View.ID, "Mutation": core.Mutation{ExpectedVersion: version, IdempotencyKey: "disconnect-repair"}})
		need(t, err)
		_, err = s.admin(ctx, f.owner, "disconnect", raw)
		return err
	}
	c.View.Maintenance = "active"
	save()
	if err := disconnect(2); core.CodeOf(err) != core.Conflict {
		t.Fatal("disconnect during maintenance", err)
	}
	c.View.Maintenance = ""
	save()
	if _, err := s.connection(ctx, f.owner, c.View.ID); core.CodeOf(err) != core.Forbidden {
		t.Fatal("repair node usable", err)
	}
	if err := disconnect(1); core.CodeOf(err) != core.Conflict {
		t.Fatal("stale disconnect", err)
	}
	need(t, disconnect(2))
	got, err := loadNode(ctx, f.b.store, c.View.ID)
	need(t, err)
	if got.View.State != "disconnected" || got.View.Version != 3 || got.Management == nil {
		t.Fatal("unexpected disconnect result", got.View.State, got.View.Version)
	}
}

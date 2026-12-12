package app

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"molr.ai/runtime/internal/core"
)

func TestNodeSSHRequiresPinnedHostBeforeLogin(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	need(t, err)
	host, err := ssh.NewSignerFromKey(key)
	need(t, err)
	var logins atomic.Int32
	conf := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, _ []byte) (*ssh.Permissions, error) { logins.Add(1); return nil, nil }}
	conf.AddHostKey(host)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	need(t, err)
	other, err := ssh.NewSignerFromKey(ec)
	need(t, err)
	conf.AddHostKey(other)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	need(t, err)
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			sc, _, _, err := ssh.NewServerConn(c, conf)
			if err == nil {
				sc.Close()
			}
			c.Close()
		}
	}()
	defer func() { l.Close(); <-done }()
	dir := t.TempDir()
	s := &sandboxRouter{managed: &sandboxManagement{sshDir: dir}}
	ip, portText, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(portText)
	n := nodeTarget{Method: "ssh", Host: ip, Port: port, User: "fixture"}
	probe, err := s.probeSSH(t.Context(), n)
	need(t, err)
	if probe.Known || probe.Fingerprint != ssh.FingerprintSHA256(other.PublicKey()) || logins.Load() != 0 {
		t.Fatal("probe submitted credentials or trusted an unknown host")
	}
	need(t, os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(knownhosts.HashHostname(knownhosts.Normalize(l.Addr().String()))+" "+string(ssh.MarshalAuthorizedKey(host.PublicKey()))+"\n"), 0600))
	probe, err = s.probeSSH(t.Context(), n)
	need(t, err)
	if !probe.Known || probe.Fingerprint != ssh.FingerprintSHA256(host.PublicKey()) {
		t.Fatal("known host not matched")
	}
	n.HostKey = "different"
	if _, err = s.sshDial(t.Context(), n, []ssh.AuthMethod{ssh.Password("fixture")}, nil); core.ReasonOf(err) != "sandbox_ssh_host_changed" || logins.Load() != 0 {
		t.Fatal("incorrect pin sent password")
	}
	n.HostKey = probe.Fingerprint
	c, err := s.sshDial(t.Context(), n, []ssh.AuthMethod{ssh.Password("fixture")}, nil)
	need(t, err)
	c.Close()
	if logins.Load() != 1 {
		t.Fatal("login missing")
	}
	_, changed, err := ed25519.GenerateKey(rand.Reader)
	need(t, err)
	stale, err := ssh.NewSignerFromKey(changed)
	need(t, err)
	need(t, os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(knownhosts.Line([]string{l.Addr().String()}, stale.PublicKey())+"\n"), 0600))
	if _, err = s.probeSSH(t.Context(), n); core.ReasonOf(err) != "sandbox_ssh_host_changed" || logins.Load() != 1 {
		t.Fatalf("key change: %v", err)
	}
}
func TestDistributionPackageOrigins(t *testing.T) {
	if !distributionPackageURL("https://deb.debian.org/debian/pool/main/b/bubblewrap/bubblewrap_1_amd64.deb") {
		t.Fatal("distribution artifact rejected")
	}
	for _, u := range []string{"https://example.test/bad.deb", "https://deb.debian.org/debian/pool/../private.deb", "http://deb.debian.org/debian/pool/x.deb", "https://deb.debian.org:444/debian/pool/x.deb"} {
		if distributionPackageURL(u) {
			t.Fatal("invalid package origin accepted")
		}
	}
}

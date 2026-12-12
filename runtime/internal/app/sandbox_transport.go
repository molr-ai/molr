package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/platform"
	sm "molr.ai/runtime/internal/sandboxmanager"
)

type nodeRunner struct {
	node nodeTarget
	ssh  *ssh.Client
}
type nodeCommandOutput struct {
	buffer bytes.Buffer
	limit  int
}

func (w *nodeCommandOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buffer.Len() {
		return 0, fmt.Errorf("node response exceeds limit")
	}
	return w.buffer.Write(p)
}
func quoteNodeArg(a string) string { return "'" + strings.ReplaceAll(a, "'", "'\\''") + "'" }
func dockerHost() (string, error) {
	if runtime.GOOS == "windows" {
		return "npipe:////./pipe/docker_engine", nil
	}
	home, _ := os.UserHomeDir()
	paths := []string{"/var/run/docker.sock"}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".docker", "run", "docker.sock"), filepath.Join(home, ".docker", "desktop", "docker.sock"))
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(dir) {
		paths = append([]string{filepath.Join(dir, "docker.sock")}, paths...)
	}
	for _, p := range paths {
		if f, err := os.Stat(p); err == nil && f.Mode()&os.ModeSocket != 0 {
			return "unix://" + p, nil
		}
	}
	return "", nodeProblem("local Docker engine unavailable")
}
func dockerCmd(ctx context.Context, args ...string) (*exec.Cmd, error) {
	host, err := dockerHost()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", host}, args...)...)
	cmd.Env = []string{}
	for _, s := range os.Environ() {
		name, _, _ := strings.Cut(s, "=")
		switch strings.ToUpper(name) {
		case "DOCKER_CONTEXT", "DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_TLS", "DOCKER_CERT_PATH":
			continue
		}
		cmd.Env = append(cmd.Env, s)
	}
	return cmd, nil
}
func nodeOutput(cmd *exec.Cmd, max int) ([]byte, error) {
	buf := &nodeCommandOutput{limit: max}
	cmd.Stdout = buf
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return buf.buffer.Bytes(), nil
}

type localNodeChoice struct{ ID, Name string }

var containerID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func localNodeTargets(ctx context.Context, method string) ([]localNodeChoice, error) {
	out := []localNodeChoice{}
	switch method {
	case "docker":
		cmd, err := dockerCmd(ctx, "ps", "--no-trunc", "--format", "{{.ID}} {{.Names}}")
		if err != nil {
			return nil, err
		}
		b, err := nodeOutput(cmd, 256<<10)
		if err != nil {
			return nil, nodeProblem("cannot list local Docker containers")
		}
		for _, l := range strings.Split(string(b), "\n") {
			id, name, ok := strings.Cut(l, " ")
			if ok && containerID.MatchString(id) {
				out = append(out, localNodeChoice{id, name})
			}
		}
	case "wsl":
		if runtime.GOOS != "windows" {
			return nil, nodeProblem("WSL requires a Windows Runtime")
		}
		b, err := nodeOutput(exec.CommandContext(ctx, "wsl.exe", "--list", "--verbose"), 256<<10)
		if err != nil {
			return nil, nodeProblem("cannot list WSL distributions")
		}
		s := string(b)
		if bytes.Contains(b, []byte{0}) {
			u := make([]uint16, len(b)/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(b[2*i:])
			}
			s = string(utf16.Decode(u))
		}
		for _, l := range strings.Split(s, "\n") {
			f := strings.Fields(strings.TrimLeft(strings.TrimSpace(l), "*\ufeff "))
			if len(f) >= 3 && f[len(f)-1] == "2" {
				name := strings.Join(f[:len(f)-2], " ")
				out = append(out, localNodeChoice{name, name})
			}
		}
	default:
		return nil, core.Invalid("method", "docker or wsl required")
	}
	return out, nil
}
func (r nodeRunner) local(ctx context.Context, args []string) (*exec.Cmd, error) {
	switch r.node.Method {
	case "docker":
		if !containerID.MatchString(r.node.Container) {
			return nil, nodeProblem("missing container identity")
		}
		return dockerCmd(ctx, append([]string{"exec", "-i", r.node.Container}, args...)...)
	case "wsl":
		if runtime.GOOS != "windows" || r.node.Distribution == "" {
			return nil, nodeProblem("WSL unavailable")
		}
		return exec.CommandContext(ctx, "wsl.exe", append([]string{"--distribution", r.node.Distribution, "--exec"}, args...)...), nil
	default:
		return nil, nodeProblem("invalid local transport")
	}
}
func (r nodeRunner) run(ctx context.Context, input io.Reader, args ...string) ([]byte, error) {
	buf := &nodeCommandOutput{limit: 256 << 10}
	diag := &nodeCommandOutput{limit: 32 << 10}
	if r.ssh != nil {
		session, err := r.ssh.NewSession()
		if err != nil {
			return nil, err
		}
		defer session.Close()
		stop := context.AfterFunc(ctx, func() { r.ssh.Close() })
		defer stop()
		session.Stdin = input
		session.Stderr = diag
		session.Stdout = buf
		encoded := make([]string, len(args))
		for i, v := range args {
			encoded[i] = quoteNodeArg(v)
		}
		err = session.Run(strings.Join(encoded, " "))
		if err != nil {
			return nil, commandFailure(buf.buffer.Bytes(), diag.buffer.Bytes(), err)
		}
		return buf.buffer.Bytes(), nil
	}
	cmd, err := r.local(ctx, args)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = input
	cmd.Stderr = diag
	cmd.Stdout = buf
	err = cmd.Run()
	if err != nil {
		return nil, commandFailure(buf.buffer.Bytes(), diag.buffer.Bytes(), err)
	}
	return buf.buffer.Bytes(), nil
}
func (r nodeRunner) close() {
	if r.ssh != nil {
		r.ssh.Close()
	}
}

type hostProbe struct {
	Fingerprint string
	Known       bool
}

// Ask knownhosts to match the address (including hashes, patterns and ports)
// without parsing the file a second time. Only the real callback grants trust.
func preferredHostKeys(known ssh.HostKeyCallback, addr, pin string) []string {
	probe, _ := ssh.NewPublicKey(make(ed25519.PublicKey, ed25519.PublicKeySize))
	var mismatch *knownhosts.KeyError
	if !errors.As(known(addr, &net.TCPAddr{}, probe), &mismatch) || len(mismatch.Want) == 0 {
		return nil
	}
	preferred := map[string]bool{}
	for _, entry := range mismatch.Want {
		if pin != "" && ssh.FingerprintSHA256(entry.Key) != pin {
			continue
		}
		switch kind := entry.Key.Type(); kind {
		case ssh.KeyAlgoRSA:
			preferred[ssh.KeyAlgoRSASHA256], preferred[ssh.KeyAlgoRSASHA512] = true, true
		default:
			preferred[kind] = true
		}
	}
	if len(preferred) == 0 {
		return nil
	}
	algorithms := ssh.SupportedAlgorithms().HostKeys
	slices.SortStableFunc(algorithms, func(a, b string) int {
		if preferred[a] == preferred[b] {
			return 0
		}
		if preferred[a] {
			return -1
		}
		return 1
	})
	return algorithms
}

func (s *sandboxRouter) sshConfig(n nodeTarget, report *hostProbe, address string) (*ssh.ClientConfig, error) {
	config := &ssh.ClientConfig{User: n.User}
	var known ssh.HostKeyCallback
	file := filepath.Join(s.managed.sshDir, "known_hosts")
	if info, err := os.Lstat(file); err == nil {
		if !info.Mode().IsRegular() || info.Size() > 8<<20 {
			return nil, core.WithReason(nodeProblem("invalid known_hosts file"), "sandbox_ssh_directory")
		}
		k, err := knownhosts.New(file)
		if err != nil {
			return nil, core.WithReason(nodeProblem("invalid known_hosts file"), "sandbox_ssh_directory")
		}
		known = k
		config.HostKeyAlgorithms = preferredHostKeys(k, address, n.HostKey)
	} else if !os.IsNotExist(err) {
		return nil, core.WithReason(nodeProblem("cannot read known_hosts"), "sandbox_ssh_directory")
	}
	config.HostKeyCallback = func(h string, addr net.Addr, key ssh.PublicKey) error {
		fp := ssh.FingerprintSHA256(key)
		matched := false
		if known != nil {
			err := known(h, addr, key)
			if err == nil {
				matched = true
			} else {
				var unknown *knownhosts.KeyError
				if !errors.As(err, &unknown) || len(unknown.Want) > 0 {
					return core.WithReason(nodeProblem("SSH host key conflicts with known_hosts"), "sandbox_ssh_host_changed")
				}
			}
		}
		if report != nil {
			report.Fingerprint = fp
			report.Known = matched
			return errProbeFinished
		}
		if n.HostKey == "" || n.HostKey != fp {
			return core.WithReason(nodeProblem("SSH host key changed"), "sandbox_ssh_host_changed")
		}
		return nil
	}
	return config, nil
}

var errProbeFinished = errors.New("SSH host identity received")

func (s *sandboxRouter) sshDial(ctx context.Context, n nodeTarget, auth []ssh.AuthMethod, report *hostProbe) (*ssh.Client, error) {
	if err := validateSSH(n); err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(n.Host, strconv.Itoa(n.Port))
	config, err := s.sshConfig(n, report, addr)
	if err != nil {
		return nil, err
	}
	config.Auth = auth
	tr := platform.ServiceHTTPClient("https://" + addr).Transport.(*http.Transport)
	raw, err := tr.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	raw.SetDeadline(time.Now().Add(15 * time.Second))
	conn, ch, req, err := ssh.NewClientConn(raw, addr, config)
	if err != nil {
		raw.Close()
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	return ssh.NewClient(conn, ch, req), nil
}
func (s *sandboxRouter) probeSSH(ctx context.Context, n nodeTarget) (hostProbe, error) {
	var out hostProbe
	conn, err := s.sshDial(ctx, n, nil, &out)
	if conn != nil {
		conn.Close()
	}
	if out.Fingerprint == "" {
		if err != nil && core.ReasonOf(err) == "" {
			err = core.WithReason(nodeProblem("SSH host unreachable"), "sandbox_ssh_unreachable")
		}
		if err == nil {
			err = nodeProblem("SSH host key unavailable")
		}
		return out, err
	}
	return out, nil
}
func (s *sandboxRouter) runner(ctx context.Context, c sandboxConnection) (nodeRunner, error) {
	n := *c.Management
	r := nodeRunner{node: n}
	if n.Method != "ssh" {
		return r, nil
	}
	err := s.managed.vault.WithSandboxSSH(ctx, c.View.ID, n.CredentialID, n.binding(), func(secret core.Secret) error {
		var err error
		r.ssh, err = s.loginSSH(ctx, n, secret)
		return err
	})
	return r, err
}

const installedNodeCommand = `set -eu
base="$HOME/.local/share/molr-managed/$1"
exec "$base/program/node-$1/bin/molr" "$2" --installed`

func (r nodeRunner) nodeArgs(command string) []string {
	if r.node.Method == "docker" {
		if r.node.Dedicated {
			return []string{"/usr/local/bin/molr", command, "--config", "/data/sandbox.json"}
		}
		base := "/data/.molr-managed/" + r.node.Instance
		return []string{base + "/bin/molr", command, "--config", base + "/data/sandbox.json"}
	}
	return []string{"sh", "-c", installedNodeCommand, "molr", r.node.Instance, command}
}

type relayConn struct {
	net.Conn
	stop func()
	once sync.Once
}

func (c *relayConn) Close() error { c.once.Do(c.stop); return c.Conn.Close() }
func (s *sandboxRouter) managedClient(c sandboxConnection, pin string, token core.Secret) (*sm.Client, error) {
	if c.Management == nil || !instanceID.MatchString(c.Management.Instance) {
		return nil, denied()
	}
	origin := "https://node.invalid"
	binding, _ := json.Marshal(c.Management)
	key := digestBytes(binding) + ":" + pin + ":" + digestBytes([]byte(token.Reveal()))
	m := s.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.clients[c.View.ID]; ok {
		if old.key == key {
			return &sm.Client{Endpoint: origin, Token: token, HTTP: &http.Client{Transport: old.transport, Timeout: 30 * time.Second, CheckRedirect: rejectNodeRedirect}}, nil
		}
		old.transport.CloseIdleConnections()
		delete(m.clients, c.View.ID)
	}
	tr := &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 15 * time.Second}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "node.invalid:443" {
			return nil, denied()
		}
		r, err := s.runner(ctx, c)
		if err != nil {
			return nil, err
		}
		a, b := net.Pipe()
		lifetime, cancel := context.WithCancel(context.WithoutCancel(ctx))
		args := r.nodeArgs("sandbox-stdio")
		var wait func() error
		var input io.WriteCloser
		if r.ssh != nil {
			session, e := r.ssh.NewSession()
			if e != nil {
				err = e
			} else {
				input, err = session.StdinPipe()
				session.Stdout = b
				encoded := slices.Clone(args)
				for i, v := range encoded {
					encoded[i] = quoteNodeArg(v)
				}
				if err == nil {
					err = session.Start(strings.Join(encoded, " "))
				}
				wait = session.Wait
			}
		} else {
			cmd, e := r.local(lifetime, args)
			if e != nil {
				err = e
			} else {
				input, err = cmd.StdinPipe()
				cmd.Stdout = b
				if err == nil {
					err = cmd.Start()
				}
				wait = cmd.Wait
			}
		}
		if err != nil {
			a.Close()
			b.Close()
			r.close()
			cancel()
			return nil, err
		}
		out := &relayConn{Conn: a, stop: func() { cancel(); b.Close(); r.close() }}
		go func() { io.Copy(input, b); input.Close() }()
		go func() { wait(); out.Close() }()
		return out, nil
	}
	client, err := sm.NewClient(origin, pin, token, &http.Client{Transport: tr})
	if err != nil {
		return nil, err
	}
	m.clients[c.View.ID] = nodeClientCache{key, client.HTTP.Transport.(*http.Transport)}
	return client, nil
}

func (s *sandboxRouter) loginSSH(ctx context.Context, n nodeTarget, raw core.Secret) (*ssh.Client, error) {
	var v sshSecret
	if err := json.Unmarshal([]byte(raw.Reveal()), &v); err != nil {
		return nil, denied()
	}
	var login ssh.AuthMethod
	if v.Key != "" {
		signer, err := parseNodeSigner([]byte(v.Key), v.Passphrase)
		if err != nil {
			entry := s.temporarySSHLogin(ctx, n.CredentialID)
			signer = entry.signer
			if signer == nil {
				return nil, err
			}
		}
		login = ssh.PublicKeys(signer)
	} else {
		if v.Binding != n.binding() {
			return nil, denied()
		}
		pw := v.Password
		if pw == "" {
			pw = s.temporarySSHLogin(ctx, n.CredentialID).password
		}
		if pw == "" {
			return nil, nodeProblem("SSH password required to reconnect")
		}
		login = ssh.Password(pw)
	}
	return s.sshDial(ctx, n, []ssh.AuthMethod{login}, nil)
}

func rejectNodeRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func commandFailure(out, diagnostic []byte, cause error) error {
	// Installer output can contain private paths. Expose only actionable categories.
	for _, s := range []struct{ match, message string }{
		{"directory permissions need a choice", "installer requires protected program, configuration and data directories"},
		{"systemd 254+", "Linux sandbox requires systemd 254+ with cgroup v2 delegation"},
		{"service manager unavailable", "user service manager unavailable for the selected account"},
		{"AppArmor policy", "host AppArmor policy needs preparation"},
		{"missing dependencies", "required sandbox system dependencies are missing"},
		{"sandbox capability verification failed", "node started but the isolation probe failed"},
		{"UID 0", "select a non-root sandbox service account"},
	} {
		if bytes.Contains(out, []byte(s.match)) || bytes.Contains(diagnostic, []byte(s.match)) {
			return nodeProblem(s.message)
		}
	}
	return cause
}

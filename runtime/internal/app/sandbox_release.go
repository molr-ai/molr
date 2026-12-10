package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"molr.ai/runtime/internal/buildinfo"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/platform"
	sm "molr.ai/runtime/internal/sandboxmanager"
	"molr.ai/runtime/internal/updates"
)

type nodeRelease struct {
	Version, Commit, Digest, OS, Arch string
	URL                               string `json:"-"`
}

var nodeVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var nodeCommit = regexp.MustCompile(`^[a-f0-9]{40}$`)
var shaPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (m *sandboxManagement) download(ctx context.Context, raw string, w io.Writer, limit int64) error {
	base, _ := url.Parse(m.source)
	for hops := 0; hops < 6; hops++ {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return nodeProblem("invalid download address")
		}
		var private []netip.Addr
		if base != nil && u.Scheme == base.Scheme && u.Host == base.Host {
			if ip, e := netip.ParseAddr(u.Hostname()); e == nil && (ip.IsLoopback() || ip.IsPrivate()) {
				private = []netip.Addr{ip}
			}
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && len(private) > 0) {
			return nodeProblem("download requires a trusted release origin")
		}
		client := platform.ConfiguredHTTPClient(u.Scheme+"://"+u.Host, private)
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nodeProblem("download source unavailable")
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			next, e := resp.Location()
			resp.Body.Close()
			if e != nil {
				return nodeProblem("invalid download redirect")
			}
			raw = next.String()
			continue
		}
		if resp.StatusCode != 200 || resp.ContentLength > limit {
			resp.Body.Close()
			return nodeProblem(fmt.Sprintf("download returned HTTP %d or exceeds size limit", resp.StatusCode))
		}
		n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if n > limit {
			return nodeProblem("download exceeds size limit")
		}
		return nil
	}
	return nodeProblem("too many release redirects")
}

func (m *sandboxManagement) releaseFor(ctx context.Context, osName, arch string) (nodeRelease, error) {
	source := strings.TrimRight(m.source, "/")
	if source == "" {
		source = "https://molr.ai/releases/stable"
	}
	for _, suffix := range []string{"/preview", "/nightly"} {
		source = strings.TrimSuffix(source, suffix)
	}
	if !strings.HasSuffix(source, "/stable") {
		source += "/stable"
	}
	var data strings.Builder
	if err := m.download(ctx, source+"/manifest.json", &data, 2<<20); err != nil {
		return nodeRelease{}, err
	}
	var manifest struct {
		Schema                   int
		Protocol                 int `json:"sandbox_protocol"`
		Version, Commit, Channel string
		Platforms                []struct{ OS, Arch, File, URL, SHA256 string }
	}
	if err := json.Unmarshal([]byte(data.String()), &manifest); err != nil || manifest.Schema != 1 || manifest.Channel != "stable" || !nodeVersion.MatchString(manifest.Version) || !nodeCommit.MatchString(manifest.Commit) {
		return nodeRelease{}, nodeProblem("invalid stable release manifest")
	}
	if manifest.Protocol != sm.ProtocolVersion {
		return nodeRelease{}, nodeProblem("no compatible managed sandbox release")
	}
	for _, a := range manifest.Platforms {
		if a.OS == osName && a.Arch == arch && a.File == "molr_"+manifest.Version+"_"+osName+"_"+arch+".tar.gz" && shaPattern.MatchString(a.SHA256) {
			return nodeRelease{manifest.Version, manifest.Commit, a.SHA256, osName, arch, a.URL}, nil
		}
	}
	return nodeRelease{}, nodeProblem("no release for target platform")
}
func dockerRelease(ctx context.Context, arch string) (nodeRelease, error) {
	current := buildinfo.Info{OS: "linux", Arch: arch, Distribution: "container", ContainerImage: "ghcr.io/molr-ai/molr"}
	s := updates.New("https://ghcr.io", false, current, platform.PublicHTTPClient("https://ghcr.io"))
	snapshot := s.Check(ctx, false)
	if snapshot.Latest == nil {
		return nodeRelease{}, nodeProblem("no compatible Docker image")
	}
	r := snapshot.Latest
	return nodeRelease{Version: r.Version, Commit: r.Commit, Digest: r.Digest, OS: "linux", Arch: arch}, nil
}
func (s *sandboxRouter) stagedRelease(ctx context.Context, r nodeRelease) (*os.File, error) {
	dir := filepath.Join(s.adapters.dataDir, "maintenance", "sandbox-packages")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if !shaPattern.MatchString(r.Digest) {
		return nil, core.Invalid("digest", "invalid release digest")
	}
	path := filepath.Join(dir, r.Digest+".tar.gz")
	if f, err := os.Open(path); err == nil {
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, 512<<20+1))
		if e == nil && n <= 512<<20 && hex.EncodeToString(h.Sum(nil)) == r.Digest {
			_, err = f.Seek(0, 0)
			return f, err
		}
		f.Close()
	}
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	h := sha256.New()
	err = s.managed.download(ctx, r.URL, io.MultiWriter(f, h), 512<<20)
	if err == nil && hex.EncodeToString(h.Sum(nil)) != r.Digest {
		err = nodeProblem("release checksum mismatch")
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if err = os.Rename(tmp, path); err != nil {
		return nil, err
	}
	return os.Open(path)
}

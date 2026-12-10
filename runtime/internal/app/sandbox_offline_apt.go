package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
)

type distributionMirror struct {
	base, suite string
	components  []string
}

func nodeMirrors(distribution, arch string) []distributionMirror {
	main := []string{"main"}
	switch distribution {
	case "debian/trixie":
		return []distributionMirror{{"https://deb.debian.org/debian", "trixie", main}, {"https://deb.debian.org/debian", "trixie-updates", main}, {"https://security.debian.org/debian-security", "trixie-security", main}}
	case "ubuntu/noble":
		archive, security := "https://archive.ubuntu.com/ubuntu", "https://security.ubuntu.com/ubuntu"
		if arch == "arm64" {
			archive = "https://ports.ubuntu.com/ubuntu-ports"
			security = archive
		}
		components := []string{"main", "universe"}
		return []distributionMirror{{archive, "noble", components}, {archive, "noble-updates", components}, {security, "noble-security", components}}
	}
	return nil
}
func distributionPackageURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" || !strings.HasSuffix(u.Path, ".deb") || u.Path != path.Clean(u.Path) {
		return false
	}
	for _, d := range []string{"ubuntu/noble", "debian/trixie"} {
		for _, arch := range []string{"amd64", "arm64"} {
			for _, m := range nodeMirrors(d, arch) {
				if strings.HasPrefix(raw, m.base+"/pool/") {
					return true
				}
			}
		}
	}
	return false
}
func (s *sandboxRouter) offlineAPTPlan(ctx context.Context, r nodeRunner, arch string, missing []string) ([]string, error) {
	b, err := r.run(ctx, nil, "sh", "-c", `set -eu; . /etc/os-release; printf '%s/%s' "$ID" "$VERSION_CODENAME"`)
	if err != nil {
		return nil, nodeProblem("cannot identify Linux distribution")
	}
	dist := string(b)
	mirrors := nodeMirrors(dist, arch)
	if len(mirrors) == 0 {
		return nil, nodeProblem("no offline package indexes for this Linux distribution")
	}
	var sources []string
	keyring := "/usr/share/keyrings/debian-archive-keyring.gpg"
	if strings.HasPrefix(dist, "ubuntu/") {
		keyring = "/usr/share/keyrings/ubuntu-archive-keyring.gpg"
	}
	for i, m := range mirrors {
		files := []string{"InRelease"}
		for _, c := range m.components {
			files = append(files, c+"/binary-"+arch+"/Packages.xz")
		}
		for _, file := range files {
			rel := "dists/" + m.suite + "/" + file
			if err = s.stageIndex(ctx, r, m.base+"/"+rel, fmt.Sprint(i)+"/"+rel); err != nil {
				return nil, err
			}
		}
		sources = append(sources, fmt.Sprintf("deb [arch=%s signed-by=%s by-hash=no] file:@ROOT@/%d %s %s", arch, keyring, i, m.suite, strings.Join(m.components, " ")))
	}
	// APT verifies the signed release and package index digests using the target's
	// distribution keyring. The only sources available to this resolver are files
	// already transferred over SSH; installed package state comes from that target.
	const plan = `set -eu
umask 077
dir="$HOME/.local/share/molr-managed/$1/apt"
shift
mkdir -p "$dir/lists/partial" "$dir/archives/partial"
cd "$dir"
sed "s|@ROOT@|$dir/repo|g" >sources.list
apt_local(){
 tool=$1; shift
 "$tool" -o "Dir::Etc::sourcelist=$dir/sources.list" -o Dir::Etc::sourceparts=- -o "Dir::State::lists=$dir/lists" -o "Dir::Cache::archives=$dir/archives" -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= -o Acquire::Languages=none -o Acquire::IndexTargets::deb::DEP-11::DefaultEnabled=false -o Acquire::IndexTargets::deb::CNF::DefaultEnabled=false "$@"
}
apt_local apt-get -qq update >&2
plan=$(apt_local apt-get --no-remove --print-uris --yes --no-install-recommends install "$@")
printf '%s\n' "$plan" | while read -r uri filename size ignored; do
 case "$uri" in \'file:*) ;; *) continue;; esac
 uri=${uri#\'file:}; uri=${uri%\'}; relative=${uri#"$dir/repo/"}
 pkg=${filename%%_*}; ver=${filename#*_}; ver=${ver%_*}
 ver=$(printf '%s' "$ver" | sed 's/%3a/:/g;s/%3A/:/g')
 hash=$(apt_local apt-cache show "$pkg=$ver" | sed -n 's/^SHA256: //p' | head -1)
 printf '%s %s %s\n' "$relative" "$hash" "$size"
done`
	out, err := r.run(ctx, strings.NewReader(strings.Join(sources, "\n")+"\n"), append([]string{"sh", "-c", plan, "molr", r.node.Instance}, missing...)...)
	if err != nil {
		return nil, nodeProblem("cannot verify or resolve offline distribution indexes")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, nodeProblem("incomplete offline package plan")
		}
		found := false
		for j, m := range mirrors {
			prefix := fmt.Sprint(j) + "/pool/"
			if strings.HasPrefix(fields[0], prefix) {
				fields[0] = m.base + "/" + strings.TrimPrefix(fields[0], fmt.Sprint(j)+"/")
				found = true
				break
			}
		}
		if !found {
			return nil, nodeProblem("invalid offline package location")
		}
		lines[i] = strings.Join(fields, " ")
	}
	return lines, nil
}
func (s *sandboxRouter) stageIndex(ctx context.Context, r nodeRunner, origin, relative string) error {
	f, err := os.CreateTemp("", "molr-apt-index-*")
	if err != nil {
		return err
	}
	defer f.Close()
	defer os.Remove(f.Name())
	h := sha256.New()
	if err = s.managed.download(ctx, origin, io.MultiWriter(f, h), 96<<20); err != nil {
		return err
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	const put = `set -eu; umask 077; f="$HOME/.local/share/molr-managed/$1/apt/repo/$2"; mkdir -p "$(dirname "$f")"; t=$(mktemp "$f.XXXXXXXX"); trap 'rm -f "$t"' EXIT; cat >"$t"; h=$(sha256sum "$t"); [ "${h%% *}" = "$3" ]; mv "$t" "$f"`
	_, err = r.run(ctx, f, "sh", "-c", put, "molr", r.node.Instance, relative, hex.EncodeToString(h.Sum(nil)))
	if err != nil {
		return nodeProblem("offline package index transfer failed")
	}
	return nil
}

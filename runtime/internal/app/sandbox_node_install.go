package app

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/internal/installrecord"
	"os"
	"slices"
	"strconv"
	"strings"
)

//go:embed nodemanagement/native.sh
var nativeNodeScript string

//go:embed nodemanagement/container.sh
var containerNodeScript string

func (r nodeRunner) action(ctx context.Context, input io.Reader, op string, args ...string) error {
	if !instanceID.MatchString(r.node.Instance) {
		return denied()
	}
	script := nativeNodeScript
	if r.node.Method == "docker" {
		if r.node.Dedicated {
			return denied()
		}
		script = containerNodeScript
	}
	command := append([]string{"sh", "-c", script, "molr", op, r.node.Instance}, args...)
	_, err := r.run(ctx, input, command...)
	if err != nil {
		return nodeProblem(fmt.Sprintf("%s failed on selected node (%v)", op, err))
	}
	return nil
}
func dockerRun(ctx context.Context, args ...string) (string, error) {
	cmd, err := dockerCmd(ctx, args...)
	if err != nil {
		return "", err
	}
	b, err := nodeOutput(cmd, 256<<10)
	if err != nil {
		return "", nodeProblem("Docker " + args[0] + " failed")
	}
	return strings.TrimSpace(string(b)), nil
}
func targetPlatform(ctx context.Context, r nodeRunner) (string, string, error) {
	var output string
	if r.node.Dedicated {
		v, err := dockerRun(ctx, "version", "--format", "{{.Server.Os}} {{.Server.Arch}}")
		if err != nil {
			return "", "", err
		}
		output = v
	} else {
		b, err := r.run(ctx, nil, "uname", "-sm")
		if err != nil {
			return "", "", nodeProblem("cannot identify target system and architecture")
		}
		output = string(b)
	}
	words := strings.Fields(strings.ToLower(output))
	if len(words) != 2 {
		return "", "", nodeProblem("unsupported target platform")
	}
	osName, arch := words[0], words[1]
	switch arch {
	case "x86_64":
		arch = "amd64"
	case "aarch64":
		arch = "arm64"
	}
	if (osName != "linux" && osName != "darwin") || (arch != "amd64" && arch != "arm64") {
		return "", "", nodeProblem("unsupported target platform")
	}
	return osName, arch, nil
}

const nodeImage = "ghcr.io/molr-ai/molr"

func dockerNodeName(n nodeTarget) string   { return "molr-node-" + n.Instance }
func dockerNodeFilter(n nodeTarget) string { return "ai.molr.node=" + n.Instance }
func lookupNodeContainer(ctx context.Context, n nodeTarget, name string) (string, error) {
	out, err := dockerRun(ctx, "ps", "-aq", "--no-trunc", "--filter", "name=^/"+name+"$", "--filter", "label="+dockerNodeFilter(n))
	if err != nil {
		return "", err
	}
	if out != "" && !containerID.MatchString(out) {
		return "", nodeProblem("ambiguous Docker container identity")
	}
	return out, nil
}
func createNodeContainer(ctx context.Context, n nodeTarget, ref string) (string, error) {
	digest := ref
	if !strings.HasPrefix(digest, "sha256:") || !shaPattern.MatchString(strings.TrimPrefix(digest, "sha256:")) {
		return "", nodeProblem("invalid Docker image digest")
	}
	name := dockerNodeName(n)
	id, err := lookupNodeContainer(ctx, n, name)
	if err != nil {
		return "", err
	}
	if id != "" {
		image, e := dockerRun(ctx, "inspect", "--format", "{{.Config.Image}}", id)
		if e != nil || image != ref {
			return "", nodeProblem("existing container uses another image")
		}
	} else {
		volume := name + "-data"
		if _, err = dockerRun(ctx, "volume", "create", "--label", dockerNodeFilter(n), volume); err != nil {
			return "", err
		}
		owner, e := dockerRun(ctx, "volume", "inspect", "--format", `{{index .Labels "ai.molr.node"}}`, volume)
		if e != nil || owner != n.Instance {
			return "", nodeProblem("Docker volume belongs to a different instance")
		}
		id, err = dockerRun(ctx, "create", "--name", name, "--label", dockerNodeFilter(n), "--pull", "never", "--init", "--restart", "unless-stopped", "--env", "MOLR_MODE=sandbox", "--env", "MOLR_SANDBOX_LOOPBACK=1", "--mount", "type=volume,source="+volume+",target=/data", ref)
		if err != nil {
			return "", err
		}
	}
	_, err = dockerRun(ctx, "start", id)
	return id, err
}
func retireNodeContainer(ctx context.Context, n nodeTarget) (string, error) {
	name := dockerNodeName(n)
	id, err := lookupNodeContainer(ctx, n, name)
	if err != nil {
		return "", err
	}
	prev, err := lookupNodeContainer(ctx, n, name+"-previous")
	if err != nil {
		return "", err
	}
	if prev != "" {
		if n.Container != prev {
			return "", nodeProblem("unexpected rollback container")
		}
		return prev, nil
	}
	if id == "" || id != n.Container {
		return "", nodeProblem("container identity changed")
	}
	if _, err = dockerRun(ctx, "stop", id); err != nil {
		return "", err
	}
	_, err = dockerRun(ctx, "rename", id, name+"-previous")
	return id, err
}
func checkContainerVolume(ctx context.Context, id string) error {
	out, err := dockerRun(ctx, "inspect", "--format", "{{json .Mounts}}", id)
	if err != nil {
		return err
	}
	var mounts []struct {
		Destination, Type string
		RW                bool
	}
	if json.Unmarshal([]byte(out), &mounts) == nil {
		for _, m := range mounts {
			if m.Destination == "/data/.molr-managed" || strings.HasPrefix(m.Destination, "/data/.molr-managed/") {
				return nodeProblem("unexpected nested mount in managed container directory")
			}
		}
		for _, m := range mounts {
			if m.Destination == "/data" && m.RW && (m.Type == "volume" || m.Type == "bind") {
				return nil
			}
		}
	}
	return nodeProblem("existing container needs a writable persistent /data mount")
}
func (r nodeRunner) startContainerNode(ctx context.Context) error {
	_, err := dockerRun(ctx, "exec", "-d", r.node.Container, "sh", "-c", containerNodeScript, "molr", "start", r.node.Instance)
	return err
}
func removeDedicated(ctx context.Context, n nodeTarget, purge bool) error {
	name := dockerNodeName(n)
	id, err := lookupNodeContainer(ctx, n, name)
	if err != nil {
		return err
	}
	if id != "" {
		if id != n.Container {
			return nodeProblem("Docker container identity changed")
		}
		if _, err = dockerRun(ctx, "stop", id); err != nil {
			return err
		}
		if _, err = dockerRun(ctx, "rm", id); err != nil {
			return err
		}
	}
	if purge {
		v := name + "-data"
		exists, e := dockerRun(ctx, "volume", "ls", "-q", "--filter", "name=^"+v+"$", "--filter", "label="+dockerNodeFilter(n))
		if e != nil {
			return e
		}
		if exists == v {
			// The projects directory and unknown files on this volume survive.
			if err = privateVolumeAction(ctx, n, "purge", ""); err != nil {
				return err
			}
		}
	}
	after, err := lookupNodeContainer(ctx, n, name)
	if err != nil {
		return err
	}
	if after != "" {
		return nodeProblem("container removal not verified")
	}
	return nil
}
func (s *sandboxRouter) planRelease(ctx context.Context, r nodeRunner) (nodeRelease, error) {
	osName, arch, err := targetPlatform(ctx, r)
	if err != nil {
		return nodeRelease{}, err
	}
	if r.node.Dedicated {
		image, err := dockerRelease(ctx, arch)
		if err != nil {
			return nodeRelease{}, err
		}
		native, err := s.managed.releaseFor(ctx, osName, arch)
		if err != nil {
			return nodeRelease{}, err
		}
		if native.Version != image.Version || native.Commit != image.Commit {
			return nodeRelease{}, nodeProblem("published image and compatible node release differ")
		}
		return image, nil
	}
	return s.managed.releaseFor(ctx, osName, arch)
}
func (s *sandboxRouter) stageNode(ctx context.Context, r nodeRunner, release nodeRelease) error {
	if r.node.Dedicated {
		_, err := dockerRun(ctx, "pull", nodeImage+"@"+release.Digest)
		return err
	}
	if r.node.Method == "docker" {
		if err := checkContainerVolume(ctx, r.node.Container); err != nil {
			return err
		}
	}
	archive, err := s.stagedRelease(ctx, release)
	if err != nil {
		return err
	}
	defer archive.Close()
	return r.action(ctx, archive, "stage", release.Digest)
}
func (r nodeRunner) apply(ctx context.Context, release nodeRelease) (nodeTarget, error) {
	n := r.node
	if n.Dedicated {
		image, e := dockerRun(ctx, "image", "inspect", "--format", "{{.Id}}", nodeImage+"@"+release.Digest)
		if e != nil {
			return n, e
		}
		id, err := createNodeContainer(ctx, n, image)
		if err == nil {
			n.Container = id
			n.ImageID, err = dockerRun(ctx, "inspect", "--format", "{{.Image}}", id)
		}
		return n, err
	}
	if err := r.action(ctx, nil, "apply", release.Digest); err != nil {
		return n, err
	}
	if n.Method == "docker" {
		return n, r.startContainerNode(ctx)
	}
	return n, nil
}

// dependencyPlan is computed using the target distribution's APT resolver and
// signed package indexes. Only verified package files cross the SSH session.
const aptPlan = `set -eu
test -r /etc/debian_version || exit 40
missing=''
command -v bwrap >/dev/null || missing="$missing bubblewrap"
test -x /usr/bin/busybox && dpkg-query -W -f='${db:Status-Status}' busybox-static 2>/dev/null | grep -qx installed || missing="$missing busybox-static"
command -v nsenter >/dev/null && command -v setpriv >/dev/null || missing="$missing util-linux"
test -f /etc/ssl/certs/ca-certificates.crt || missing="$missing ca-certificates"
if [ -r /proc/sys/kernel/apparmor_restrict_unprivileged_userns ] && [ "$(cat /proc/sys/kernel/apparmor_restrict_unprivileged_userns)" = 1 ]; then
  if ! setpriv --no-new-privs /usr/bin/aa-exec -p chrome -- bwrap --unshare-all --unshare-user --cap-drop ALL --ro-bind / / --proc /proc --dev /dev -- /usr/bin/true >/dev/null 2>&1 && ! setpriv --no-new-privs bwrap --unshare-all --unshare-user --cap-drop ALL --ro-bind / / --proc /proc --dev /dev -- /usr/bin/true >/dev/null 2>&1; then
    missing="$missing apparmor apparmor-profiles"
  fi
fi
[ -n "$missing" ] || exit 0
printf 'MISSING %s\n' "$missing"
plan=$(apt-get --print-uris -qq --yes --no-remove --no-install-recommends install $missing) || { echo NEED_INDEX; exit 0; }
printf '%s\n' "$plan" | while read -r uri filename size shortsum; do
    case "$uri" in \'http*\') ;; *) continue;; esac
    uri=${uri#\'}; uri=${uri%\'}
    pkg=${filename%%_*}
    ver=${filename#*_}; ver=${ver%_*}
    ver=$(printf '%s' "$ver" | sed 's/%3a/:/g;s/%3A/:/g')
    hash=$(apt-cache show "$pkg=$ver" | sed -n 's/^SHA256: //p' | head -n 1)
    [ -n "$hash" ] || exit 41
    printf '%s %s %s\n' "$uri" "$hash" "$size"
done`

func (s *sandboxRouter) prepareSSHDependencies(ctx context.Context, r nodeRunner, release nodeRelease, approved bool) error {
	if r.node.Method != "ssh" || release.OS != "linux" {
		return nil
	}
	b, err := r.run(ctx, nil, "sh", "-c", aptPlan)
	if err != nil {
		// Non-APT systems with all tools installed are handled by the installer's own preflight.
		if _, e := r.run(ctx, nil, "sh", "-c", "command -v bwrap && command -v busybox && command -v nsenter && command -v setpriv && test -f /etc/ssl/certs/ca-certificates.crt"); e == nil {
			return nil
		}
		return nodeProblem("cannot resolve Linux dependencies with target package indexes")
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	if !approved {
		return nodeProblem("system packages are missing; authorize Linux dependency installation")
	}
	if !strings.HasPrefix(lines[0], "MISSING ") {
		return nodeProblem("invalid system dependency list")
	}
	missing := strings.Fields(strings.TrimPrefix(lines[0], "MISSING "))
	for _, pkg := range missing {
		if !slices.Contains([]string{"bubblewrap", "busybox-static", "util-linux", "ca-certificates", "apparmor", "apparmor-profiles"}, pkg) {
			return nodeProblem("invalid system dependency")
		}
	}
	lines = lines[1:]
	if slices.Contains(missing, "apparmor") {
		if _, err = r.run(ctx, nil, "sh", "-c", `set -eu; base="$HOME/.local/share/molr-managed/$1"; test -f "$base/instance"; : >"$base/prepare-policy"`, "molr", r.node.Instance); err != nil {
			return err
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if lines[0] == "NEED_INDEX" {
		var e error
		lines, e = s.offlineAPTPlan(ctx, r, release.Arch, missing)
		if e != nil {
			return e
		}
	}
	if _, err = r.run(ctx, nil, "sh", "-c", `set -eu; umask 077; d="$HOME/.local/share/molr-managed/$1/debs"; [ ! -L "$d" ]; mkdir -p "$d"; rm -f "$d"/*.deb`, "molr", r.node.Instance); err != nil {
		return err
	}
	if len(lines) > 128 {
		return nodeProblem("too many system packages")
	}
	for _, line := range lines {
		parts := strings.Fields(line)
		if len(parts) != 3 || !shaPattern.MatchString(parts[1]) {
			return nodeProblem("invalid Linux package plan")
		}
		u := strings.Replace(parts[0], "http://", "https://", 1)
		if !distributionPackageURL(u) {
			return nodeProblem("unsupported Linux package origin")
		}
		size, e := strconv.ParseInt(parts[2], 10, 64)
		if e != nil || size <= 0 || size > 128<<20 {
			return nodeProblem("invalid Linux package size")
		}
		if err = s.transferDeb(ctx, r, u, parts[1], size); err != nil {
			return err
		}
	}
	_, err = r.run(ctx, nil, "sh", "-c", offlineDebInstall, "molr", r.node.Instance)
	if err != nil {
		return nodeProblem("offline system package installation requires a complete package set and authorized sudo")
	}
	return nil
}
func (s *sandboxRouter) transferDeb(ctx context.Context, r nodeRunner, address, hash string, size int64) error {
	// Use the signed APT metadata digest for both the Runtime cache and target verification.
	f, err := os.CreateTemp("", "molr-dependency-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	if err = s.managed.download(ctx, address, io.MultiWriter(f, h), size); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != hash {
		return nodeProblem("Linux package checksum mismatch")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	_, err = r.run(ctx, f, "sh", "-c", `set -eu; umask 077; d="$HOME/.local/share/molr-managed/$1/debs"; mkdir -p "$d"; t=$(mktemp "$d/.deb.XXXXXXXX"); trap 'rm -f "$t"' EXIT; cat >"$t"; h=$(sha256sum "$t"); [ "${h%% *}" = "$2" ]; mv "$t" "$d/$2.deb"`, "molr", r.node.Instance, hash)
	if err != nil {
		return nodeProblem("dependency transfer or verification failed")
	}
	return nil
}

func privateVolumeAction(ctx context.Context, n nodeTarget, action, job string) error {
	if !instanceID.MatchString(n.Instance) || !strings.HasPrefix(n.ImageID, "sha256:") || !shaPattern.MatchString(strings.TrimPrefix(n.ImageID, "sha256:")) {
		return nodeProblem("unknown volume maintenance image")
	}
	volume := dockerNodeName(n) + "-data"
	label, err := dockerRun(ctx, "volume", "inspect", "--format", `{{index .Labels "ai.molr.node"}}`, volume)
	if err != nil || label != n.Instance {
		return nodeProblem("private volume identity changed")
	}
	// The helper sees only this instance's volume. Project and host mounts are
	// never attached. Unknown top-level files survive purging private state.
	const script = `set -eu
umask 077
cd /data
[ ! -L private ] && [ ! -L sandbox.json ]
b=".maintenance-$2"
case "$1" in
 backup)
   if [ ! -d "$b" ]; then t=$(mktemp -d .snapshot.XXXXXXXX); cp -pR private "$t/private"; cp -p sandbox.json "$t/sandbox.json"; mv "$t" "$b"; fi ;;
 restore)
   [ -d "$b/private" ] && [ -f "$b/sandbox.json" ]
   rm -rf private
   cp -pR "$b/private" private
   cp -p "$b/sandbox.json" sandbox.json ;;
 clean) rm -rf "$b" ;;
 purge) rm -rf private .maintenance-nm_*; rm -f sandbox.json;;
 *) exit 2;;
esac`
	_, err = dockerRun(ctx, "run", "--rm", "--pull", "never", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--mount", "type=volume,source="+volume+",target=/data", "--entrypoint", "/bin/sh", n.ImageID, "-c", script, "molr", action, job)
	return err
}

type uninstallPreview struct {
	Remove, Retain []string
	Active         int
}

func (s *sandboxRouter) uninstallPlan(ctx context.Context, id core.ID) (uninstallPreview, error) {
	var plan uninstallPreview
	c, err := loadNode(ctx, s.adapters.store, id)
	if err != nil {
		return plan, err
	}
	n := c.Management
	if n == nil || !instanceID.MatchString(n.Instance) {
		return plan, nodeProblem("managed sandbox required")
	}
	switch {
	case n.Dedicated:
		name := dockerNodeName(*n)
		plan.Remove = []string{name}
		plan.Retain = []string{name + "-data"}
	case n.Method == "docker":
		base := "/data/.molr-managed/" + n.Instance
		plan.Remove = []string{base + "/bin/molr"}
		plan.Retain = []string{base + "/data", n.Container}
	default:
		r, err := s.runner(ctx, c)
		if err != nil {
			return plan, err
		}
		defer r.close()
		data, err := r.run(ctx, nil, "sh", "-c", `set -eu; f="$HOME/.local/share/molr-managed/$1/program/node-$1/installation.json"; [ -f "$f" ] && cat "$f"`, "molr", n.Instance)
		if err != nil {
			return plan, nodeProblem("node installation record unavailable")
		}
		var record installrecord.Record
		if json.Unmarshal(data, &record) != nil || record.Name != "molr-node-"+n.Instance || record.Mode != "sandbox" {
			return plan, nodeProblem("node installation identity changed")
		}
		plan.Remove = []string{record.Paths.Program + "/bin", record.Paths.Unit, record.Paths.Cache}
		plan.Retain = []string{record.Paths.Config, record.DataDir}
	}
	if c.View.State == "available" {
		client, e := s.client(ctx, core.Principal{}, c)
		if e != nil {
			return plan, e
		}
		plan.Active, e = client.Maintain(ctx, "uninstall-preview", "status")
		if e != nil {
			return plan, e
		}
	}
	return plan, nil
}

const offlineDebInstall = `set -eu
umask 077
dir="$HOME/.local/share/molr-managed/$1/debs"
mkdir -p "$dir/lists/partial"
set -- env DEBIAN_FRONTEND=noninteractive apt-get -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=- -o "Dir::State::lists=$dir/lists" --no-remove --no-install-recommends -y install "$dir"/*.deb
if [ "$(id -u)" = 0 ]; then exec "$@"; else exec sudo -n "$@"; fi`

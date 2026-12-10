package app

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run with an explicitly created disposable Debian 13 container, no network
// interface, and the named test label. Only the Runtime host fetches packages.
func TestManagedNodeColdAPTIndexes(t *testing.T) {
	id := os.Getenv("MOLR_TEST_OFFLINE_APT_CONTAINER")
	if id == "" {
		t.Skip("requires disposable offline Debian container")
	}
	if !containerID.MatchString(id) {
		t.Fatal("full disposable container ID required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	check, err := dockerRun(ctx, "inspect", "--format", `{{.HostConfig.NetworkMode}} {{index .Config.Labels "ai.molr.acceptance"}}`, id)
	need(t, err)
	if check != "none offline-apt" {
		t.Fatal("isolated fixture required")
	}
	s := &sandboxRouter{managed: &sandboxManagement{}}
	r := nodeRunner{node: nodeTarget{Method: "docker", Container: id, Instance: newNodeInstance()}}
	plan, err := s.offlineAPTPlan(ctx, r, "amd64", []string{"bubblewrap"})
	need(t, err)
	if len(plan) == 0 {
		t.Fatal("missing package plan")
	}
	for _, line := range plan {
		p := strings.Fields(line)
		if len(p) != 3 || !distributionPackageURL(p[0]) || !shaPattern.MatchString(p[1]) {
			t.Fatal("invalid verified package plan")
		}
		size, err := strconv.ParseInt(p[2], 10, 64)
		need(t, err)
		need(t, s.transferDeb(ctx, r, p[0], p[1], size))
	}
	_, err = r.run(ctx, nil, "sh", "-ec", offlineDebInstall, "molr", r.node.Instance)
	need(t, err)
	b, err := r.run(ctx, nil, "bwrap", "--version")
	need(t, err)
	if !strings.Contains(string(b), "bubblewrap") {
		t.Fatal("package not installed")
	}
}

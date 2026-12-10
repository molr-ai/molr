package app

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"molr.ai/runtime/internal/catalog"
	"molr.ai/runtime/internal/config"
	"molr.ai/runtime/internal/core"
)

func TestDedicatedDockerNodeRestoresPrivateData(t *testing.T) {
	image := os.Getenv("MOLR_TEST_DEDICATED_NODE_IMAGE")
	if image == "" {
		t.Skip("requires explicitly selected local test image")
	}
	ctx := t.Context()
	label, err := dockerRun(ctx, "image", "inspect", "--format", `{{index .Config.Labels "ai.molr.acceptance"}}`, image)
	need(t, err)
	if label != "sandbox-connections" {
		t.Fatal("dedicated test image required")
	}
	f := newResourceAccessFixture(t, func(c *config.Config, _ string) { c.Sandbox.Enabled = false })
	n := nodeTarget{Method: "docker", Dedicated: true, Instance: newNodeInstance(), ImageID: image}
	name := dockerNodeName(n)
	t.Cleanup(func() {
		clean := context.Background()
		for _, nm := range []string{name, name + "-previous"} {
			if id, e := lookupNodeContainer(clean, n, nm); e == nil && id != "" {
				dockerRun(clean, "rm", "-f", id)
			}
		}
		volume := name + "-data"
		owner, e := dockerRun(clean, "volume", "inspect", "--format", `{{index .Labels "ai.molr.node"}}`, volume)
		if e == nil && owner == n.Instance {
			dockerRun(clean, "volume", "rm", volume)
		}
	})
	n.Container, err = createNodeContainer(ctx, n, image)
	need(t, err)
	c := sandboxConnection{OwnerID: catalog.Scope, View: sandboxView{ID: core.ID("sb_" + n.Instance)}, Management: &n}
	r := nodeRunner{node: n}
	// The image carries a regular release identity. Read it from the test image
	// so the same native fixture can be rebuilt at a later commit.
	data, err := r.run(ctx, nil, "/usr/local/bin/molr", "version", "--json")
	need(t, err)
	var built struct{ Version, Commit, OS, Arch string }
	need(t, json.Unmarshal(data, &built))
	identity := nodeRelease{Version: built.Version, Commit: built.Commit, OS: built.OS, Arch: built.Arch}
	need(t, waitContainerReady(ctx, func() error { return f.b.remote.verifyNode(ctx, r, &c, identity) }))
	pin := c.View.PublicKeySHA256
	_, err = r.run(ctx, nil, "sh", "-ec", "echo before >/data/private/restore-fixture; echo project >/data/projects/keep")
	need(t, err)
	_, err = retireNodeContainer(ctx, n)
	need(t, err)
	op := nodeOperation{ID: "nm_test"}
	need(t, privateVolumeAction(ctx, n, "backup", string(op.ID)))
	next := n
	next.Container, err = createNodeContainer(ctx, n, image)
	need(t, err)
	if next.Container == n.Container {
		t.Fatal("expected replacement container")
	}
	nextRunner := nodeRunner{node: next}
	c.Management = &next
	need(t, waitContainerReady(ctx, func() error { return f.b.remote.verifyNode(ctx, nextRunner, &c, identity) }))
	_, err = nextRunner.run(ctx, nil, "sh", "-ec", "echo after >/data/private/restore-fixture")
	need(t, err)
	need(t, f.b.remote.rollbackNode(ctx, nextRunner, n, next, &op))
	c.Management = &n
	need(t, waitContainerReady(ctx, func() error { return f.b.remote.verifyNode(ctx, r, &c, identity) }))
	if c.View.PublicKeySHA256 != pin {
		t.Fatal("node identity changed")
	}
	out, err := r.run(ctx, nil, "cat", "/data/private/restore-fixture", "/data/projects/keep")
	need(t, err)
	if string(out) != "before\nproject\n" {
		t.Fatal("rollback did not pair program and private data")
	}
	need(t, removeDedicated(ctx, n, true))
	_, err = dockerRun(ctx, "run", "--rm", "--pull", "never", "--network", "none", "--entrypoint", "/bin/sh", "--mount", "type=volume,source="+name+"-data,target=/data", image, "-ec", "test ! -e /data/private/sandbox-token && test -f /data/projects/keep")
	need(t, err)
}

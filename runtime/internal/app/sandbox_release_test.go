package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"molr.ai/runtime/internal/core"
	sm "molr.ai/runtime/internal/sandboxmanager"
)

func TestManagedSandboxExactVersion(t *testing.T) {
	version, protocol, channel := "1.2.3", sm.ProtocolVersion, "stable"
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if version == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"schema":1,"sandbox_protocol":%d,"channel":%q,"version":%q,"commit":%q,"platforms":[{"os":"linux","arch":"amd64","file":"molr_1.2.3_linux_amd64.tar.gz","url":"https://example.org/package","sha256":%q}]}`, protocol, channel, version, strings.Repeat("a", 40), strings.Repeat("b", 64))
	}))
	defer server.Close()
	m := sandboxManagement{source: server.URL + "/releases/stable/"}
	for _, v := range []string{"", "development", "1.2.3-local", "1.2.3-rc.1", "1.2.3-0.nightly.123", "1.2.3+build"} {
		m.version = v
		if _, err := m.releaseFor(t.Context(), "linux", "amd64"); core.ReasonOf(err) != manualInstallReason || len(paths) != 0 {
			t.Fatalf("%q: %v, paths %v", v, err, paths)
		}
	}
	m.version = "1.2.3"
	for _, suffix := range []string{"", "/stable/", "/preview", "/nightly"} {
		m.source = server.URL + "/releases" + suffix
		rel, err := m.releaseFor(t.Context(), "linux", "amd64")
		if err != nil || rel.Version != m.version || rel.Digest != strings.Repeat("b", 64) {
			t.Fatal(rel, err)
		}
	}
	for _, tc := range []struct {
		version, channel, arch string
		protocol               int
	}{
		{"", "stable", "amd64", sm.ProtocolVersion}, {"1.2.4", "stable", "amd64", sm.ProtocolVersion}, {"1.2.3", "preview", "amd64", sm.ProtocolVersion}, {"1.2.3", "stable", "arm64", sm.ProtocolVersion}, {"1.2.3", "stable", "amd64", 0},
	} {
		version, channel, protocol = tc.version, tc.channel, tc.protocol
		if _, err := m.releaseFor(t.Context(), "linux", tc.arch); core.ReasonOf(err) != manualInstallReason {
			t.Fatalf("%+v: %v", tc, err)
		}
	}
	if len(paths) != 9 {
		t.Fatal(paths)
	}
	for _, path := range paths {
		if path != "/releases/versions/1.2.3.json" {
			t.Fatal(paths)
		}
	}
}

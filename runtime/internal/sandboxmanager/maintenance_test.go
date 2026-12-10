package sandboxmanager

import (
	"crypto/sha256"
	"encoding/hex"
	"molr.ai/runtime/internal/core"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthenticatedMaintenanceWaitsForCompletion(t *testing.T) {
	b := &testBackend{started: make(chan struct{}, 1), release: make(chan struct{})}
	m := managerFixture(t, b)
	token := core.NewSecret(strings.Repeat("node", 10))
	h, err := Handler(m, token)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	sum := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	client, err := NewClient(server.URL, hex.EncodeToString(sum[:]), token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	q := testRequest()
	if _, err = m.Submit(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	<-b.started
	n, err := client.Maintain(t.Context(), "maintenance1", "drain")
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	q.Identity.OperationID = "another"
	if _, err = m.Submit(t.Context(), q); err == nil {
		t.Fatal("accepted work during maintenance")
	}
	if _, err = client.Maintain(t.Context(), "other", "release"); err == nil {
		t.Fatal("other operation released maintenance")
	}
	close(b.release)
	n, err = client.Maintain(t.Context(), "maintenance1", "wait")
	if err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if _, err = client.Maintain(t.Context(), "maintenance1", "release"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Submit(t.Context(), q); err != nil {
		t.Fatal(err)
	}
}

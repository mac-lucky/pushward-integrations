package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mac-lucky/pushward-integrations/relay/internal/client"
	"github.com/mac-lucky/pushward-integrations/relay/internal/rootroute"
	"github.com/mac-lucky/pushward-integrations/relay/internal/state"
	"github.com/mac-lucky/pushward-integrations/shared/poster"
)

// TestOpenAPIDocumentsOverrides builds the API the way main does and checks
// that /openapi.json lists the query overrides on the operations that take
// them: the common ones on every webhook, template and widget only on the
// routes that act on them.
func TestOpenAPIDocumentsOverrides(t *testing.T) {
	mux := http.NewServeMux()
	api := newAPI(mux)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := registerProviders(ctx, api, state.NewMemoryStore(), client.NewPool("http://127.0.0.1:1", nil), loadConfig(t), poster.Disabled{})
	t.Cleanup(func() {
		r.argocd.StopAll()
		for _, e := range r.enders {
			e.StopAll()
		}
	})
	rootroute.Document(api)

	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json: %d", resp.Code)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Parameters  []struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}

	common := []string{"channels", "priority", "level", "ack", "ack_repeat", "ack_expire", "retract"}
	only := map[string][]string{
		"template": {"post-gitea-webhook", "post-proxmox-webhook"},
		"widget":   {"post-uptimekuma-webhook", "post-gatus-webhook", "post-argocd-webhook"},
	}
	seen := map[string]bool{}
	for path, item := range doc.Paths {
		for method, op := range item {
			seen[op.OperationID] = true
			query := map[string]bool{}
			for _, p := range op.Parameters {
				if p.In == "query" {
					query[p.Name] = true
				}
			}
			for _, name := range common {
				if !query[name] {
					t.Errorf("%s %s does not list ?%s", method, path, name)
				}
			}
			for name, ops := range only {
				if want := slices.Contains(ops, op.OperationID); query[name] != want {
					t.Errorf("%s %s: ?%s listed %v, want %v", method, path, name, query[name], want)
				}
			}
		}
	}
	for _, id := range slices.Concat(only["template"], only["widget"], []string{"post-root-webhook", "delete-truenas-alert"}) {
		if !seen[id] {
			t.Errorf("operation %s is not in the document", id)
		}
	}
}

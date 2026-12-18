// Package fakeapi is an httptest server that imitates the IIC VPS and VRM
// APIs for unit tests. It serves the anonymised GET responses in
// internal/client/testdata and lets tests register extra handlers (for
// example a stateful in-memory store for a resource under test).
//
//	srv := fakeapi.New(t)          // read-only fixture routes registered
//	srv.HandleVPS("POST /volumes", func(w http.ResponseWriter, r *http.Request) { ... })
//	c, _ := client.New(client.Config{Endpoint: srv.Endpoint(), ProjectID: fakeapi.ProjectID, APIKey: fakeapi.APIKey})
//	hcl := srv.ProviderBlock()     // provider "iic" { ... } for tofu tests
//
// Routes use Go 1.22 ServeMux patterns relative to /project/{id}, e.g.
// "GET /servers/{id}". Later registrations of the same pattern replace
// earlier ones. Unmatched requests get 404 with an IIC-style error body.
package fakeapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const (
	// ProjectID and APIKey are what the fake expects.
	ProjectID = "fb616eb4-1266-462d-85d9-fd6597f08c46"
	APIKey    = "test-api-key"

	vpsPrefix = "/vps/api/v1/project/" + ProjectID
	vrmPrefix = "/vrm/api/v1/project/" + ProjectID
)

// Request is one recorded request.
type Request struct {
	Method string
	Path   string // project-relative, with query, e.g. /servers?name=x
	Body   []byte
}

// Server is the fake API.
type Server struct {
	*httptest.Server
	t testing.TB

	mu       sync.Mutex
	routes   map[string]map[string]http.HandlerFunc // service -> pattern -> handler
	requests []Request
}

// New starts a fake with all read-only fixture routes registered and stops it
// when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{t: t, routes: map[string]map[string]http.HandlerFunc{"vps": {}, "vrm": {}}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	s.registerFixtures()
	return s
}

// Endpoint is the VPS base URL to configure the client/provider with. The
// VRM URL is derived from it by the client ("/vps/" -> "/vrm/").
func (s *Server) Endpoint() string { return s.URL + "/vps/api/v1" }

// GuardPrefix is the managed_name_prefixes entry ProviderBlock configures.
// Fixture objects named "example-*" are owned; the rest (e.g. "prod-app")
// are not, so guard tests can target them.
const GuardPrefix = "example-"

// ProviderBlock returns an HCL provider block pointing at the fake, with a
// 10ms poll_interval so waits run fast and the ownership guard enabled with
// managed_name_prefixes = [GuardPrefix].
func (s *Server) ProviderBlock() string {
	return s.providerBlock(fmt.Sprintf("  managed_name_prefixes = [%q]\n", GuardPrefix))
}

// ProviderBlockUnguarded is ProviderBlock without managed_name_prefixes, so
// the ownership guard is disabled.
func (s *Server) ProviderBlockUnguarded() string { return s.providerBlock("") }

func (s *Server) providerBlock(extra string) string {
	return fmt.Sprintf(`
provider "iic" {
  endpoint      = %q
  project_id    = %q
  api_key       = %q
  poll_interval = "10ms"
%s}
`, s.Endpoint(), ProjectID, APIKey, extra)
}

// HandleVPS registers a handler on the VPS API, e.g. "GET /servers/{id}".
func (s *Server) HandleVPS(pattern string, h http.HandlerFunc) { s.handle("vps", pattern, h) }

// HandleVRM registers a handler on the VRM API, e.g. "GET /tags".
func (s *Server) HandleVRM(pattern string, h http.HandlerFunc) { s.handle("vrm", pattern, h) }

func (s *Server) handle(svc, pattern string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[svc][pattern] = h
}

// Requests returns a copy of every request received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// WriteRequests returns the recorded non-GET requests.
func (s *Server) WriteRequests() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+APIKey {
		JSON(w, http.StatusUnauthorized, map[string]any{"errorCode": 10000001, "message": "unauthorized"})
		return
	}
	var svc, prefix string
	switch {
	case strings.HasPrefix(r.URL.Path, vpsPrefix):
		svc, prefix = "vps", vpsPrefix
	case strings.HasPrefix(r.URL.Path, vrmPrefix):
		svc, prefix = "vrm", vrmPrefix
	default:
		NotFound(w, "Path", r.URL.Path)
		return
	}
	body, _ := io.ReadAll(r.Body)
	rel := strings.TrimPrefix(r.URL.Path, prefix)
	logged := rel
	if r.URL.RawQuery != "" {
		logged += "?" + r.URL.RawQuery
	}

	// Build a mux from the current route table so handlers can be replaced
	// mid-test.
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: logged, Body: body})
	mux := http.NewServeMux()
	for pattern, h := range s.routes[svc] {
		mux.HandleFunc(pattern, h)
	}
	s.mu.Unlock()

	r2 := r.Clone(r.Context())
	r2.URL.Path = rel
	r2.URL.RawPath = ""
	r2.Body = io.NopCloser(strings.NewReader(string(body)))
	if _, pattern := mux.Handler(r2); pattern == "" {
		NotFound(w, "Route", r.Method+" "+rel)
		return
	}
	mux.ServeHTTP(w, r2)
}

// JSON writes v as JSON with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// NotFound writes the live API's not-found response:
// 404 {"errorCode":15000001,"message":"record not found[<Kind> not found, (GET:id=<id>)]"}.
func NotFound(w http.ResponseWriter, kind, id string) {
	JSON(w, http.StatusNotFound, map[string]any{
		"errorCode": 15000001,
		"message":   fmt.Sprintf("record not found[%s not found, (GET:id=%s)]", kind, id),
	})
}

// Raw writes a pre-encoded JSON body.
func Raw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// TestdataDir is the absolute path of internal/client/testdata.
func TestdataDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "client", "testdata")
}

// Fixture returns the bytes of internal/client/testdata/<name>.json.
func Fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(TestdataDir(), name+".json"))
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	return b
}

// DecodeFixture decodes fixture name into v.
func DecodeFixture(t testing.TB, name string, v any) {
	t.Helper()
	if err := json.Unmarshal(Fixture(t, name), v); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
}

// registerFixtures serves the captured GET responses. Single-object routes
// answer for the ID in the fixture (or any member of the matching list
// fixture) and 404 otherwise.
func (s *Server) registerFixtures() {
	list := func(fixture string) http.HandlerFunc {
		b := Fixture(s.t, fixture)
		return func(w http.ResponseWriter, r *http.Request) { Raw(w, http.StatusOK, b) }
	}
	// filterable lists honour ?name= exact match like the live API.
	filterable := func(fixture, key string) http.HandlerFunc {
		var doc map[string][]map[string]any
		DecodeFixture(s.t, fixture, &doc)
		return func(w http.ResponseWriter, r *http.Request) {
			name := r.URL.Query().Get("name")
			items := doc[key]
			if name != "" {
				var f []map[string]any
				for _, it := range items {
					if it["name"] == name {
						f = append(f, it)
					}
				}
				items = f
			}
			if items == nil {
				items = []map[string]any{}
			}
			JSON(w, http.StatusOK, map[string]any{key: items})
		}
	}
	// byID serves an object from a list fixture (or a detailed single
	// fixture when the ID matches it).
	byID := func(kind, listFixture, key, detailFixture string) http.HandlerFunc {
		var doc map[string][]map[string]any
		DecodeFixture(s.t, listFixture, &doc)
		var detail map[string]any
		if detailFixture != "" {
			DecodeFixture(s.t, detailFixture, &detail)
		}
		return func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if detail != nil && detail["id"] == id {
				JSON(w, http.StatusOK, detail)
				return
			}
			for _, it := range doc[key] {
				if it["id"] == id {
					JSON(w, http.StatusOK, it)
					return
				}
			}
			NotFound(w, kind, id)
		}
	}

	s.HandleVPS("GET /servers", filterable("servers", "servers"))
	s.HandleVPS("GET /servers/{id}", byID("Server", "servers", "servers", "server"))
	s.HandleVPS("GET /servers/{id}/nics", list("server_nics"))
	s.HandleVPS("GET /servers/{id}/volumes", list("server_volumes"))
	s.HandleVPS("GET /volumes", filterable("volumes_detail", "volumes"))
	s.HandleVPS("GET /volumes/{id}", byID("Volume", "volumes_detail", "volumes", "volume"))
	s.HandleVPS("GET /security_groups", filterable("security_groups_detail", "security_groups"))
	s.HandleVPS("GET /security_groups/{id}", byID("SecurityGroup", "security_groups_detail", "security_groups", "security_group"))
	s.HandleVPS("GET /floatingips", list("floatingips"))
	s.HandleVPS("GET /floatingips/{id}", byID("FloatingIP", "floatingips", "floating_ips", "floatingip"))
	s.HandleVPS("GET /networks", filterable("networks", "networks"))
	s.HandleVPS("GET /networks/{id}", byID("Network", "networks", "networks", "network"))
	s.HandleVPS("GET /keypairs", filterable("keypairs", "keypairs"))
	s.HandleVPS("GET /keypairs/{id}", byID("Keypair", "keypairs", "keypairs", "keypair"))
	s.HandleVPS("GET /flavors", filterable("flavors", "flavors"))
	s.HandleVPS("GET /flavors/{id}", byID("Flavor", "flavors", "flavors", "flavor"))

	s.HandleVRM("GET /repositories", list("vrm_repositories"))
	s.HandleVRM("GET /tags", list("vrm_tags"))
	s.HandleVRM("GET /tag/{id}", func(w http.ResponseWriter, r *http.Request) {
		var doc struct {
			Tags []map[string]any `json:"tags"`
		}
		DecodeFixture(s.t, "vrm_tags", &doc)
		for _, t := range doc.Tags {
			if t["id"] == r.PathValue("id") {
				JSON(w, http.StatusOK, t)
				return
			}
		}
		// Live API quirk: unknown tag IDs give 403, not 404.
		JSON(w, http.StatusForbidden, map[string]any{"errorCode": 12000009,
			"message": fmt.Sprintf("tag (%s) is read only for users of other projects", r.PathValue("id"))})
	})
	s.HandleVRM("GET /repository/{id}", func(w http.ResponseWriter, r *http.Request) {
		var doc struct {
			Repositories []map[string]any `json:"repositories"`
		}
		DecodeFixture(s.t, "vrm_repositories", &doc)
		for _, it := range doc.Repositories {
			if it["id"] == r.PathValue("id") {
				JSON(w, http.StatusOK, it)
				return
			}
		}
		JSON(w, http.StatusNotFound, map[string]any{"errorCode": 12000006,
			"message": fmt.Sprintf("repository (%s) not found", r.PathValue("id"))})
	})
}

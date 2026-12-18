package fakeapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
)

// Collection is a small thread-safe in-memory object store for building
// stateful fakes in resource tests:
//
//	vols := fakeapi.NewCollection("Volume")
//	srv.HandleVPS("POST /volumes", func(w http.ResponseWriter, r *http.Request) {
//		in := fakeapi.Body(r)
//		in["id"], in["status"] = vols.NewID(), "available"
//		vols.Put(in)
//		fakeapi.JSON(w, 201, in)
//	})
//	srv.HandleVPS("GET /volumes/{id}", vols.GetHandler())
//	srv.HandleVPS("DELETE /volumes/{id}", vols.DeleteHandler(http.StatusNoContent))
type Collection struct {
	kind string
	mu   sync.Mutex
	objs map[string]map[string]any
	seq  atomic.Int64
}

// NewCollection returns an empty collection; kind is used in 404 messages
// ("Volume not found").
func NewCollection(kind string) *Collection {
	return &Collection{kind: kind, objs: map[string]map[string]any{}}
}

// NewID returns a fresh deterministic UUID-shaped ID.
func (c *Collection) NewID() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", c.seq.Add(1))
}

// Put stores (a copy of) obj under obj["id"].
func (c *Collection) Put(obj map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.objs[obj["id"].(string)] = clone(obj)
}

// Get returns a copy of the object, or nil.
func (c *Collection) Get(id string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o, ok := c.objs[id]; ok {
		return clone(o)
	}
	return nil
}

// Update applies fn to the stored object (no-op if missing). Returns false if
// the object does not exist.
func (c *Collection) Update(id string, fn func(obj map[string]any)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	o, ok := c.objs[id]
	if ok {
		fn(o)
	}
	return ok
}

// Delete removes the object; returns false if it did not exist.
func (c *Collection) Delete(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.objs[id]
	delete(c.objs, id)
	return ok
}

// List returns copies of all objects, sorted by id.
func (c *Collection) List() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]map[string]any, 0, len(c.objs))
	for _, o := range c.objs {
		out = append(out, clone(o))
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["id"].(string) < out[j]["id"].(string) })
	return out
}

// GetHandler serves GET .../{id} from the collection (404 when missing).
func (c *Collection) GetHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o := c.Get(r.PathValue("id")); o != nil {
			JSON(w, http.StatusOK, o)
			return
		}
		NotFound(w, c.kind, r.PathValue("id"))
	}
}

// ListHandler serves {key: [...]} from the collection.
func (c *Collection) ListHandler(key string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		JSON(w, http.StatusOK, map[string]any{key: c.List()})
	}
}

// DeleteHandler deletes .../{id} and answers status with no body (404 when
// missing).
func (c *Collection) DeleteHandler(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !c.Delete(r.PathValue("id")) {
			NotFound(w, c.kind, r.PathValue("id"))
			return
		}
		w.WriteHeader(status)
	}
}

// Body decodes a JSON request body into a map (empty map on no body).
func Body(r *http.Request) map[string]any {
	m := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&m)
	return m
}

func clone(o map[string]any) map[string]any {
	b, _ := json.Marshal(o)
	var c map[string]any
	_ = json.Unmarshal(b, &c)
	return c
}

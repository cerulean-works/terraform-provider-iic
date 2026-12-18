package fakeapi

import (
	"net/http"
	"testing"
)

func TestCollectionAndRouting(t *testing.T) {
	srv := New(t)
	vols := NewCollection("Volume")
	srv.HandleVPS("POST /volumes", func(w http.ResponseWriter, r *http.Request) {
		in := Body(r)
		in["id"] = vols.NewID()
		vols.Put(in)
		JSON(w, 201, in)
	})
	srv.HandleVPS("GET /volumes/{id}", vols.GetHandler())
	vols.Put(map[string]any{"id": "v1", "name": "example-v"})
	if vols.Get("v1")["name"] != "example-v" || len(vols.List()) != 1 {
		t.Fatal("collection")
	}
	vols.Update("v1", func(o map[string]any) { o["status"] = "in-use" })
	if vols.Get("v1")["status"] != "in-use" || !vols.Delete("v1") || vols.Delete("v1") {
		t.Fatal("update/delete")
	}

	req, _ := http.NewRequest("GET", srv.Endpoint()+"/project/"+ProjectID+"/volumes/missing", nil)
	req.Header.Set("Authorization", "Bearer "+APIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 404 {
		t.Fatalf("missing volume: %v %v", err, resp)
	}
	req, _ = http.NewRequest("GET", srv.Endpoint()+"/project/"+ProjectID+"/flavors", nil)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated request must be refused, got %d", resp.StatusCode)
	}
	if got := srv.Requests(); len(got) != 1 || got[0].Path != "/volumes/missing" {
		t.Fatalf("requests: %+v", got)
	}
}

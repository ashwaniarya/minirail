package caddy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"minirail/internal/apps"
)

func TestAddRouteExtraHosts(t *testing.T) {
	var written []map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET":
			w.Write([]byte("[]"))
		default:
			var raw json.RawMessage
			json.NewDecoder(r.Body).Decode(&raw)
			if err := json.Unmarshal(raw, &written); err != nil {
				var one map[string]interface{}
				json.Unmarshal(raw, &one)
				written = append(written, one)
			}
		}
	}))
	defer server.Close()

	app := apps.App{Name: "web", Type: apps.Web, Port: 3000, Hosts: []string{"angel.example.com", "smallshop.example.com"}}
	if err := NewClient(server.URL).AddRoute(context.Background(), app, "apps.example.com", "minirail-web-web", 3000); err != nil {
		t.Fatalf("AddRoute: %v", err)
	}
	if len(written) == 0 {
		t.Fatal("no routes written")
	}
	match := written[len(written)-1]["match"].([]interface{})[0].(map[string]interface{})["host"].([]interface{})
	var got []string
	for _, h := range match {
		got = append(got, h.(string))
	}
	want := []string{"web.apps.example.com", "angel.example.com", "smallshop.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hosts %v want %v", got, want)
	}
}

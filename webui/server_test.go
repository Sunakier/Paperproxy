package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/stats"
)

func TestServerUserAPI(t *testing.T) {
	store, err := LoadUserStore(filepath.Join(t.TempDir(), "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	var applied []string
	var appliedPolicy access.IPPolicy
	server, err := NewServer(ServerConfig{Token: "0123456789abcdef", ApplyIPPolicy: func(policy access.IPPolicy) error {
		appliedPolicy = policy
		return nil
	}}, store, stats.NewCollector(), func(names []string) error {
		applied = names
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.httpServer.Handler)
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/api/users")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusUnauthorized {
		response.Body.Close()
		t.Fatalf("unauthenticated status = %d", response.StatusCode)
	}
	response.Body.Close()

	request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/api/users", strings.NewReader(`{"username":"Alice"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer 0123456789abcdef")
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", response.StatusCode)
	}
	var created User
	if err = json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.Username != "Alice" || created.UUID == "" || len(applied) != 1 || applied[0] != "Alice" {
		t.Fatalf("unexpected created user or callback: %#v %#v", created, applied)
	}

	request, err = http.NewRequest(http.MethodPut, httpServer.URL+"/api/access", strings.NewReader(`{"mode":"allow","allow":["203.0.113.0/24"]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer 0123456789abcdef")
	request.Header.Set("Content-Type", "application/json")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("access policy status = %d", response.StatusCode)
	}
	if appliedPolicy.Mode != access.AllowMode || len(appliedPolicy.Allow) != 1 || appliedPolicy.Allow[0] != "203.0.113.0/24" {
		t.Fatalf("unexpected applied access policy: %#v", appliedPolicy)
	}
}

package config_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/config"
)

const registryFile = "../../server.json"

// The registry rejects a description over 100 characters.
const maxRegistryDescription = 100

// TestRegistryServer checks server.json, which release.yml publishes to the
// MCP Registry, against the host the MCP server answers on and the repository
// whose owner GitHub's sign-in grants a namespace to.
func TestRegistryServer(t *testing.T) {
	data, err := os.ReadFile(registryFile)
	if err != nil {
		t.Fatal(err)
	}
	var server struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Repository  struct {
			URL string `json:"url"`
		} `json:"repository"`
		Remotes []struct {
			URL       string                     `json:"url"`
			Variables map[string]json.RawMessage `json:"variables"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(data, &server); err != nil {
		t.Fatalf("%s: %v", registryFile, err)
	}
	// The registry compares the owner with the case GitHub gives it.
	owner, _, _ := strings.Cut(strings.TrimPrefix(server.Repository.URL, "https://github.com/"), "/")
	if want := "io.github." + owner + "/"; !strings.HasPrefix(server.Name, want) {
		t.Errorf("%s: name = %q, want it under %q, the repository owner's namespace", registryFile, server.Name, want)
	}
	if n := len(server.Description); n > maxRegistryDescription {
		t.Errorf("%s: description is %d characters, want at most %d", registryFile, n, maxRegistryDescription)
	}
	if len(server.Remotes) != 1 {
		t.Fatalf("%s: %d remotes, want 1", registryFile, len(server.Remotes))
	}
	remote := server.Remotes[0]
	if want := "https://" + config.MCPHost + ".{base_domain}/"; remote.URL != want {
		t.Errorf("%s: remote url = %q, want %q", registryFile, remote.URL, want)
	}
	if _, ok := remote.Variables["base_domain"]; !ok {
		t.Errorf("%s: remote has no base_domain variable", registryFile)
	}
}

package handlers

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"inventory-saas/internal/config"
	"inventory-saas/internal/models"
	"inventory-saas/internal/web"
)

func adminMCPIdentity(authMethod, scope string) *mcpIdentity {
	return &mcpIdentity{
		AuthMethod:        authMethod,
		Scope:             scope,
		User:              &models.User{ID: 1},
		Account:           &models.Account{ID: 1, Role: models.RoleAdmin},
		AllowedWarehouses: []models.Warehouse{{ID: 1}},
		Perms:             models.FullScannerPermissions(),
	}
}

// A read-only API key must not reach any tool that changes data. The server has
// no store, so a write tool that got past the gate would panic.
func TestMCPReadOnlyKeyCannotWrite(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	id := adminMCPIdentity("api_key", "read")
	writes := 0
	for _, tool := range mcpToolDefinitions() {
		if tool.Annotations.ReadOnlyHint {
			continue
		}
		writes++
		res := srv.executeMCPTool(context.Background(), id, tool.Name, map[string]any{})
		if !res.IsError || !strings.Contains(res.Content[0].Text, "read-only") {
			t.Errorf("%s was not rejected for a read-only key: %+v", tool.Name, res)
		}
	}
	if writes != 8 {
		t.Errorf("write tools = %d, want 8", writes)
	}
	for _, c := range []struct {
		method, scope string
		want          bool
	}{{"api_key", "read write", true}, {"api_key", "read", false}, {"api_key", "", false}, {"oauth", "mcp:tools", true}} {
		if got := adminMCPIdentity(c.method, c.scope).canWrite(); got != c.want {
			t.Errorf("canWrite(%s, %q) = %v, want %v", c.method, c.scope, got, c.want)
		}
	}
}

func TestMCPUserWithoutWarehouseIsBlocked(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	id := adminMCPIdentity("oauth", "mcp:tools")
	id.AllowedWarehouses = nil
	res := srv.executeMCPTool(context.Background(), id, "search_catalog", map[string]any{})
	if !res.IsError {
		t.Fatal("expected search_catalog to be rejected without an assigned warehouse")
	}
}

func TestMCPProtocolNegotiation(t *testing.T) {
	srv := NewServer(nil, config.Config{})
	for requested, want := range map[string]string{
		"2025-03-26": "2025-03-26",
		"2025-06-18": "2025-06-18",
		"2025-11-25": "2025-11-25",
		"2026-07-28": "2025-11-25",
		"":           "2025-11-25",
	} {
		params, _ := json.Marshal(map[string]string{"protocolVersion": requested})
		resp := srv.dispatchMCPMethod(context.Background(), adminMCPIdentity("oauth", ""), jsonRPCRequest{ID: json.RawMessage("1"), Method: "initialize", Params: params})
		if got := resp.Result.(map[string]any)["protocolVersion"]; got != want {
			t.Errorf("requested %q: got %v, want %s", requested, got, want)
		}
	}
}

func TestMCPToolMetadata(t *testing.T) {
	for _, tool := range mcpToolDefinitions() {
		if tool.Title == "" || len(tool.SecuritySchemes) != 1 {
			t.Errorf("%s: missing title or securitySchemes", tool.Name)
		}
		if tool.Annotations.ReadOnlyHint && tool.Annotations.DestructiveHint {
			t.Errorf("%s: cannot be both read-only and destructive", tool.Name)
		}
	}
}

// The public tool tables must list every tool with every parameter it accepts.
func TestMCPDocsMatchToolDefinitions(t *testing.T) {
	portal, err := web.Assets.ReadFile("templates/docs/portal.html")
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile("../../docs/MCP.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{"portal.html": string(portal), "MCP.md": string(guide)} {
		for _, tool := range mcpToolDefinitions() {
			var row string
			if name == "MCP.md" {
				for _, line := range strings.Split(doc, "\n") {
					if strings.HasPrefix(line, "| ") && strings.Contains(line, "| `"+tool.Name+"` |") {
						row = line
					}
				}
			} else if i := strings.Index(doc, `<td class="mono">`+tool.Name+`</td>`); i >= 0 {
				row = doc[i : i+strings.Index(doc[i:], "</tr>")]
			}
			if row == "" {
				t.Errorf("%s: no table row for %s", name, tool.Name)
				continue
			}
			for param := range tool.InputSchema["properties"].(map[string]any) {
				if !regexp.MustCompile(`\b` + param + `\b`).MatchString(row) {
					t.Errorf("%s: %s does not document %q", name, tool.Name, param)
				}
			}
		}
	}
}

func TestOAuthResourceIndicator(t *testing.T) {
	base := "https://stockslip.app"
	for resource, want := range map[string]bool{
		"":                         true,
		base:                       true,
		base + "/":                 true,
		base + "/mcp":              true,
		base + "/mcp/":             true,
		"https://evil.example/mcp": false,
		base + ".evil.example/mcp": false,
		base + "/other":            false,
	} {
		if got := isOwnResource(base, resource); got != want {
			t.Errorf("isOwnResource(%q) = %v, want %v", resource, got, want)
		}
	}
}

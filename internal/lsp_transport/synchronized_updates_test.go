package lsp_transport_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/codecrafters-io/claude-code-tester/internal/lsp_manager"
	"github.com/codecrafters-io/claude-code-tester/internal/lsp_transport"
	"github.com/stretchr/testify/require"
)

// Valid consecutive saves remain valid while the server is analyzing an earlier document version.
func TestTransportAcceptsQueuedSynchronizedWrites(t *testing.T) {
	// Arrange
	path, config := configuration(t, "")
	config.StaleDiagnostics = true
	encoded, err := json.Marshal(config)
	require.NoError(t, err)
	t.Setenv("CODECRAFTERS_TRANSPORT_TEST_CONFIG", string(encoded))
	transport, err := lsp_transport.Start(path)
	require.NoError(t, err)
	t.Cleanup(transport.Close)
	checkout := filepath.Join(config.Root, "checkout.py")
	uri := lsp_manager.URI(checkout)
	original := lsp_manager.Project(false)["checkout.py"]
	call(t, transport.URL, "notify", map[string]any{"method": "textDocument/didOpen", "params": map[string]any{"textDocument": map[string]any{"uri": uri, "languageId": "python", "version": 1, "text": original}}})
	cursor := 0
	analyzing := false
	for i := 0; i < 10 && !analyzing; i++ {
		batch := call(t, transport.URL, "notifications", map[string]int{"after": cursor, "timeoutMs": 1000})
		var decoded struct {
			Cursor int `json:"cursor"`
		}
		require.NoError(t, json.Unmarshal(batch, &decoded))
		cursor = decoded.Cursor
		analyzing = strings.Contains(string(batch), "Analyzing changed document")
	}
	require.True(t, analyzing)
	changed := strings.Replace(original, "from pricing", "from discounts", 1)
	// Act: each saved file exactly matches the notification at send time.
	for index, text := range []string{changed, original} {
		require.NoError(t, os.WriteFile(checkout, []byte(text), 0644))
		notification := map[string]any{"method": "textDocument/didChange", "params": map[string]any{"textDocument": map[string]any{"uri": uri, "version": index + 2}, "contentChanges": []any{map[string]any{"text": text}}}}
		encoded, _ := json.Marshal(notification)
		var message lsp_manager.Message
		require.NoError(t, json.Unmarshal(encoded, &message))
		require.NoError(t, lsp_manager.CheckSavedDocument(config.Root, message))
		call(t, transport.URL, "notify", notification)
	}
	body, _ := json.Marshal(map[string]any{"method": "textDocument/definition", "params": map[string]any{"textDocument": map[string]any{"uri": uri}, "position": map[string]int{"line": 4, "character": 11}}})
	response, err := http.Post(transport.URL+"/request", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	response.Body.Close()
	transport.Close()
	// Assert
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Empty(t, lsp_manager.ServerFailure(config.Log))
}

// Definition lookup continues to resolve the alias while it is imported from discounts.
func TestTransportResolvesAliasAfterImportChange(t *testing.T) {
	// Arrange
	path, config := configuration(t, "")
	transport, err := lsp_transport.Start(path)
	require.NoError(t, err)
	t.Cleanup(transport.Close)
	uri := lsp_manager.URI(filepath.Join(config.Root, "checkout.py"))
	text := lsp_manager.Project(false)["checkout.py"]
	call(t, transport.URL, "notify", map[string]any{"method": "textDocument/didOpen", "params": map[string]any{"textDocument": map[string]any{"uri": uri, "languageId": "python", "version": 1, "text": text}}})
	opened(t, transport.URL, uri)
	changed := strings.Replace(text, "from pricing", "from discounts", 1)
	require.NoError(t, os.WriteFile(filepath.Join(config.Root, "checkout.py"), []byte(changed), 0644))
	call(t, transport.URL, "notify", map[string]any{"method": "textDocument/didChange", "params": map[string]any{"textDocument": map[string]any{"uri": uri, "version": 2}, "contentChanges": []any{map[string]any{"text": changed}}}})
	// Act
	result := call(t, transport.URL, "request", map[string]any{"method": "textDocument/definition", "params": map[string]any{"textDocument": map[string]any{"uri": uri}, "position": map[string]int{"line": 4, "character": 11}}})
	// Assert
	require.Contains(t, string(result), "discounts.py")
}

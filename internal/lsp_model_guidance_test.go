package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/codecrafters-io/claude-code-tester/internal/lsp_manager"
	"github.com/stretchr/testify/require"
)

// Guidance uses the current definition position again after every source edit.
func TestLSPGuidanceFollowsEditedDefinition(t *testing.T) {
	// Arrange
	root := t.TempDir()
	transform := lspDefinitionGuidance(root)
	original := []byte(`{"model":"anthropic/claude-haiku-4.5","messages":[{"role":"user","content":"Migrate the API"}],"tools":[]}`)
	for _, variant := range []struct{ source, position string }{
		{lsp_manager.PriceAPI, "line 8, character 5"},
		{"# Pricing API\n" + lsp_manager.PriceAPI, "line 9, character 5"},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(root, "pricing.py"), []byte(variant.source), 0644))
		// Act
		forwarded, err := transform("/api/v1/chat/completions", original)
		// Assert
		require.NoError(t, err)
		var request struct {
			Messages []struct{ Role, Content string }
			Model    string
			Tools    []any
		}
		require.NoError(t, json.Unmarshal(forwarded, &request))
		require.Equal(t, "system", request.Messages[0].Role)
		require.Contains(t, request.Messages[0].Content, variant.position)
		require.Equal(t, "Migrate the API", request.Messages[1].Content)
		require.Equal(t, "anthropic/claude-haiku-4.5", request.Model)
		require.Empty(t, request.Tools)
		require.Equal(t, `{"model":"anthropic/claude-haiku-4.5","messages":[{"role":"user","content":"Migrate the API"}],"tools":[]}`, string(original))
	}
}

// Missing or incomplete source does not prevent a live model from repairing the file.
func TestLSPGuidanceAllowsIncompleteDefinition(t *testing.T) {
	for _, source := range []string{"", "def total(\n"} {
		t.Run(source, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			if source != "" {
				require.NoError(t, os.WriteFile(filepath.Join(root, "pricing.py"), []byte(source), 0644))
			}
			original := []byte(`{"messages":[{"role":"user","content":"Repair pricing.py"}]}`)
			// Act
			forwarded, err := lspDefinitionGuidance(root)("/api/v1/chat/completions", original)
			// Assert
			require.NoError(t, err)
			require.Equal(t, original, forwarded)
		})
	}
}

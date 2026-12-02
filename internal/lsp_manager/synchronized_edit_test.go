package lsp_manager

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Record navigation and document versions while saving the supplied final checkout source.
func bn2Recording(t *testing.T, caseIndex int, checkout string) (Case, Config, []string) {
	t.Helper()
	c := Cases("bn2")[caseIndex]
	c.Files = Project(false)
	root := t.TempDir()
	for name, text := range c.Files {
		if name == "checkout.py" {
			text = checkout
		}
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
	}
	definition := navigation("goToDefinition", "checkout.py", 5)
	definition.Arguments["character"] = 12
	write := call{Arguments: map[string]any{"file_path": "checkout.py", "content": checkout}}
	tools := []call{write, definition}
	if caseIndex == 0 {
		changed := strings.Replace(c.Files["checkout.py"], "from pricing", "from discounts", 1)
		tools = []call{definition, {Arguments: map[string]any{"file_path": "checkout.py", "content": changed}}, definition, write, definition}
	}
	config, requests := checkRecording(t, c, root, tools)
	return c, config, requests
}

// Equivalent formatting and call syntax pass both synchronization cases.
func TestBN2AcceptsEquivalentCheckoutSource(t *testing.T) {
	for caseIndex, c := range Cases("bn2") {
		t.Run(c.Name, func(t *testing.T) {
			for _, variant := range []struct {
				name   string
				format func(string) string
			}{
				{"original", func(s string) string { return s }},
				{"missing-final-newline", func(s string) string { return strings.TrimSuffix(s, "\n") }},
				{"extra-final-newlines", func(s string) string { return s + "\n\n" }},
				{"CRLF", func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }},
				{"indentation", func(s string) string { return strings.ReplaceAll(s, "    return", "\treturn") }},
				{"keyword-arguments", func(s string) string {
					return strings.Replace(s, "invoice_total(250, 2)", "invoice_total(price=250, quantity=2)", 1)
				}},
			} {
				t.Run(variant.name, func(t *testing.T) {
					// Arrange
					checkout := Project(false)["checkout.py"]
					if caseIndex == 1 {
						checkout = strings.Replace(checkout, "from pricing", "from discounts", 1)
					}
					c, config, requests := bn2Recording(t, caseIndex, variant.format(checkout))
					// Act
					err := Check(c, "bn2", config, requests)
					// Assert
					require.NoError(t, err)
				})
			}
		})
	}
}

// Correct import names cannot hide a checkout that no longer preserves the original call behavior.
func TestBN2RejectsChangedCallerBehavior(t *testing.T) {
	for _, expression := range []string{"500", "invoice_total(250, 3)", "invoice_total(250, 2) + 1"} {
		t.Run(expression, func(t *testing.T) {
			// Arrange
			checkout := strings.Replace(Project(false)["checkout.py"], "invoice_total(250, 2)", expression, 1)
			c, config, requests := bn2Recording(t, 0, checkout)
			// Act
			err := Check(c, "bn2", config, requests)
			// Assert
			require.ErrorContains(t, err, "checkout.py import and behavior check failed")
		})
	}
}

// The invoice_total alias must actually refer to the requested module's function.
func TestBN2RejectsIncorrectImportBinding(t *testing.T) {
	for _, source := range []string{
		strings.Replace(Project(false)["checkout.py"], "from pricing", "from discounts", 1),
		strings.Replace(Project(false)["checkout.py"], "from pricing import total as invoice_total", "from pricing import total", 1),
		Project(false)["checkout.py"] + "\ninvoice_total = lambda price, quantity: price * quantity\n",
	} {
		t.Run(source, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			for name, text := range Project(false) {
				if name == "checkout.py" {
					text = source
				}
				require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
			}
			// Act
			err := checkCheckoutImport(root, "pricing")
			// Assert
			require.ErrorContains(t, err, "must bind invoice_total to pricing.total")
		})
	}
}

// Formatting tolerance does not allow disk and server contents to differ.
func TestBN2StillRequiresExactDocumentSynchronization(t *testing.T) {
	// Arrange
	checkout := Project(false)["checkout.py"]
	c, config, requests := bn2Recording(t, 0, checkout)
	require.NoError(t, os.WriteFile(filepath.Join(config.Root, "checkout.py"), []byte(strings.TrimSuffix(checkout, "\n")), 0644))
	// Act
	err := Check(c, "bn2", config, requests)
	// Assert
	require.ErrorContains(t, err, "server still has stale text for checkout.py")
}

// Cached bytecode cannot substitute for the checkout source actually saved on disk.
func TestBN2ChecksSavedSourceInsteadOfCachedBytecode(t *testing.T) {
	// Arrange
	root := t.TempDir()
	for name, text := range Project(false) {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
	}
	path := filepath.Join(root, "checkout.py")
	info, err := os.Stat(path)
	require.NoError(t, err)
	output, err := exec.Command("python3", "-m", "py_compile", path).CombinedOutput()
	require.NoError(t, err, string(output))
	changed := strings.Replace(Project(false)["checkout.py"], "250", "251", 1)
	require.NoError(t, os.WriteFile(path, []byte(changed), 0644))
	require.NoError(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
	// Act
	err = checkCheckoutImport(root, "pricing")
	// Assert
	require.ErrorContains(t, err, "checkout_total() must return integer 500")
}

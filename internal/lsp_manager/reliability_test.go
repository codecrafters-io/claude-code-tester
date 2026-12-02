package lsp_manager

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Navigation feedback must preserve each exact file and position without extra references.
func TestFormattedResultRejectsMismatchedLocations(t *testing.T) {
	// Arrange
	root := t.TempDir()
	definition, _ := json.Marshal(location(root, "pricing.py", 0, 4))
	references, _ := json.Marshal([]Location{location(root, "pricing.py", 0, 4), location(root, "checkout.py", 4, 11)})
	for _, variant := range []struct {
		name, text string
		raw        json.RawMessage
	}{
		{"numeric-substring", "Defined in pricing.py:11:50", definition},
		{"wrong-file-substring", "Defined in not-pricing.py:1:5", definition},
		{"swapped-file-positions", "pricing.py:5:12\ncheckout.py:1:5", references},
		{"extra-unrelated-reference", "pricing.py:1:5\ncheckout.py:5:12\npreview.py:2:5", references},
		{"nonempty-result-for-empty-references", "Found references in preview.py:2:5", json.RawMessage(`[]`)},
	} {
		t.Run(variant.name, func(t *testing.T) {
			// Act
			err := checkFormattedResult(variant.text, variant.raw, root)
			// Assert
			require.Error(t, err)
		})
	}
}

// A complete Read may include editor-style line numbers.
func TestReadAcceptsCompleteLineNumberedSource(t *testing.T) {
	// Arrange
	root := t.TempDir()
	source := Project(false)["pricing.py"]
	result := "1: def total(price: int, quantity: int) -> int:\n2:     return price * quantity\n"
	tools := []call{{Arguments: map[string]any{"file_path": "pricing.py"}, Result: result}}
	// Act
	err := checkRead(root, "pricing.py", source, tools)
	// Assert
	require.NoError(t, err)
}

// The LSP arguments must be described by an object schema.
func TestSetupRejectsInvalidArgumentObject(t *testing.T) {
	// Arrange
	request := `{"tools":[{"function":{"name":"LSP","parameters":{"type":"string","properties":{"operation":{"type":"string","enum":["goToDefinition"]},"filePath":{"type":"string"},"line":{"type":"integer","minimum":1},"character":{"type":"integer","minimum":1}},"required":["operation","filePath","line","character"]}}}]}`
	// Act
	err := checkSetupTools([]string{request})
	// Assert
	require.ErrorContains(t, err, "type object")
}

// Valid checkout code has the same file metadata as an ordinary Python module.
func TestBN2AcceptsStandardModuleMetadata(t *testing.T) {
	// Arrange
	source := Project(false)["checkout.py"] + "\nsource_path = __file__\n"
	c, config, requests := bn2Recording(t, 0, source)
	// Act
	err := Check(c, "bn2", config, requests)
	// Assert
	require.NoError(t, err)
}

// Independent navigation calls may arrive in a different order while retaining matching tool results.
func TestMigrationAcceptsConcurrentQueryArrivalOrder(t *testing.T) {
	// Arrange
	c, root, tools := migrationCalls(t)
	config, requests := checkRecording(t, c, root, tools)
	events, err := Events(config.Log)
	require.NoError(t, err)
	var held, reordered []Event
	for _, event := range events {
		if string(event.Message.ID) == "2" {
			held = append(held, event)
			continue
		}
		reordered = append(reordered, event)
		if event.Direction == "sent" && string(event.Message.ID) == "3" {
			reordered = append(reordered, held...)
			held = nil
		}
	}
	require.Empty(t, held)
	file, err := os.Create(config.Log)
	require.NoError(t, err)
	for _, event := range reordered {
		require.NoError(t, json.NewEncoder(file).Encode(event))
	}
	require.NoError(t, file.Close())
	// Act
	err = Check(c, "ql9", config, requests)
	// Assert
	require.NoError(t, err)
}

// A clear and recurrence observed in separate polls make an issue new again.
func TestDiagnosticsAllowRecurrenceBetweenModelRequests(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 7}}
	events := publishedLog(t, config.Root, nil, "Recurring issue")
	again := events[1]
	again.Time = 6
	events = append(events, cleanReport(t, config.Root, 2, 4), again)
	config.NotificationBatches = deliveredReports(events)
	first := conversation("checkout.py [Line 5:12] Recurring issue")[0]
	next := strings.Replace(first, "Recurring issue", "Recurring issue\\ncheckout.py [Line 5:12] Recurring issue", 1)
	// Act
	err := checkDiagnosticsReachedModel(config, events, []string{first, next})
	// Assert
	require.NoError(t, err)
}

// Comments describing an earlier import do not change the active definition.
func TestDefinitionIgnoresCommentedImports(t *testing.T) {
	// Arrange
	root := t.TempDir()
	files := Project(false)
	files["checkout.py"] += "\n# Previously: from discounts import total as invoice_total\n"
	for name, text := range files {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
	}
	state := projectState{Root: root, Documents: map[string]Document{}}
	// Act
	target := state.definition(URI(filepath.Join(state.Root, "checkout.py"))).(Location)
	// Assert
	require.Equal(t, "pricing.py", relativeFile(root, target.URI))
}

// A server response with no references cannot be replaced by a nonempty cached list.
func TestCheckRejectsReferencesWhenServerReturnedNone(t *testing.T) {
	// Arrange
	c := Cases("rb6")[1]
	c.Files = Project(false)
	root := t.TempDir()
	for name, text := range c.Files {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
	}
	config, requests := checkRecording(t, c, root, []call{navigation("findReferences", "pricing.py", 1)})
	events, err := Events(config.Log)
	require.NoError(t, err)
	file, err := os.Create(config.Log)
	require.NoError(t, err)
	for _, event := range events {
		if event.Direction == "sent" && string(event.Message.ID) == "2" {
			event.Message.Result = json.RawMessage(`[]`)
		}
		require.NoError(t, json.NewEncoder(file).Encode(event))
	}
	require.NoError(t, file.Close())
	// Act
	err = Check(c, "rb6", config, requests)
	// Assert
	require.ErrorContains(t, err, "server returned no locations")
}

// Definition lookup may be followed by a complete Read with line-number annotations.
func TestCheckAcceptsCompleteAnnotatedRead(t *testing.T) {
	// Arrange
	c := Cases("gz6")[0]
	c.Files = Project(false)
	root := t.TempDir()
	for name, text := range c.Files {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(text), 0644))
	}
	definition := navigation("goToDefinition", "checkout.py", 5)
	definition.Arguments["character"] = 12
	read := call{Arguments: map[string]any{"file_path": "pricing.py"}, Result: "1: def total(price: int, quantity: int) -> int:\n2:     return price * quantity\n"}
	config, requests := checkRecording(t, c, root, []call{definition, read})
	// Act
	err := Check(c, "gz6", config, requests)
	// Assert
	require.NoError(t, err)
}

// Equivalent annotation spacing does not change the current definition or migration behavior.
func TestMigrationAcceptsEquivalentSignatureSpacing(t *testing.T) {
	// Arrange
	c, root, tools := migrationCalls(t)
	source := strings.Replace(PriceAPI, "price: int, quantity: int) -> Price:", "price:int, quantity:int)->Price:", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "pricing.py"), []byte(source), 0644))
	for index, tool := range tools {
		if tool.Arguments["file_path"] == "pricing.py" && tool.Arguments["content"] != nil {
			tools[index].Arguments["content"] = source
		}
	}
	require.NoError(t, checkMigration(c, root, tools))
	config, requests := checkRecording(t, c, root, tools)
	// Act
	err := Check(c, "ql9", config, requests)
	// Assert
	require.NoError(t, err)
}

// Position properties must describe a nonempty one-based integer domain.
func TestSetupRejectsInvalidCoordinateBounds(t *testing.T) {
	for _, property := range []string{`{"type":"integer"}`, `{"type":"integer","minimum":0}`, `{"type":"integer","minimum":1,"maximum":0}`} {
		t.Run(property, func(t *testing.T) {
			// Arrange
			request := `{"tools":[{"function":{"name":"LSP","parameters":{"type":"object","properties":{"operation":{"type":"string","enum":["goToDefinition"]},"filePath":{"type":"string"},"line":` + property + `,"character":{"type":"integer","minimum":1}},"required":["operation","filePath","line","character"]}}}]}`
			// Act
			err := checkSetupTools([]string{request})
			// Assert
			require.ErrorContains(t, err, "minimum 1")
		})
	}
}

// Read formatting tolerance cannot hide a missing, changed, or reordered source line.
func TestReadStillRejectsIncompleteSource(t *testing.T) {
	for _, text := range []string{"1: def total(price: int, quantity: int) -> int:\n", "1: def total(price: int, quantity: int) -> int:\n2:     return 500\n", "2:     return price * quantity\n1: def total(price: int, quantity: int) -> int:\n"} {
		t.Run(text, func(t *testing.T) {
			// Arrange
			source := Project(false)["pricing.py"]
			// Act
			found := readContainsSource(text, source)
			// Assert
			require.False(t, found)
		})
	}
}

// Alternative prose can express the exact same navigation location.
func TestFormattedResultAcceptsNamedCoordinates(t *testing.T) {
	// Arrange
	root := t.TempDir()
	raw, _ := json.Marshal(location(root, "pricing.py", 0, 4))
	// Act
	err := checkFormattedResult("pricing.py at line 1, character 5", raw, root)
	// Assert
	require.NoError(t, err)
}

// Inline diagnostic paths retain the position associated with that same diagnostic.
func TestDiagnosticsAcceptInlinePathPosition(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
	events := publishedLog(t, config.Root, nil, "Current error")
	config.NotificationBatches = deliveredReports(events)
	// Act
	err := checkDiagnosticsReachedModel(config, events, conversation("checkout.py:5:12 Current error"))
	// Assert
	require.NoError(t, err)
}

// Extracting cents into a local variable is a valid caller repair.
func TestDiagnosticsAcceptRepairedLocalVariable(t *testing.T) {
	// Arrange
	state := seededProject(t)
	state.Documents[URI(filepath.Join(state.Root, "pricing.py"))] = Document{Text: PriceAPI}
	text := strings.Replace(Project(false)["checkout.py"], "    return invoice_total(250, 2)", "    amount = invoice_total(250, 2)[\"cents\"]\n    return amount", 1)
	document := Document{URI: URI(filepath.Join(state.Root, "checkout.py")), Text: text, Version: 2}
	// Act
	issues := state.diagnostics(document)
	// Assert
	require.Empty(t, issues)
}

// Markdown file headings preserve the file association for every reference.
func TestFormattedResultAcceptsMarkdownFileSections(t *testing.T) {
	// Arrange
	root := t.TempDir()
	raw, _ := json.Marshal([]Location{location(root, "pricing.py", 0, 4), location(root, "checkout.py", 4, 11)})
	// Act
	err := checkFormattedResult("**pricing.py:**\n  Line 1:5\n**checkout.py:**\n  Line 5:12", raw, root)
	// Assert
	require.NoError(t, err)
}

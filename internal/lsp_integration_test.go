package internal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/codecrafters-io/claude-code-tester/internal/lsp_manager"
	"github.com/codecrafters-io/tester-utils/executable"
	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/codecrafters-io/tester-utils/random"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
	"github.com/stretchr/testify/require"
)

// A batch that repairs all callers before the next model request must pass both QL9 cases.
func TestLSPMigrationHandlesBatchedEdits(t *testing.T) {
	// Arrange
	t.Setenv("CODECRAFTERS_LSP_FIXTURE_BINARY", lspFixtureBinary(t))
	t.Setenv("CODECRAFTERS_SECRET_OPENROUTER_API_KEY", "test-upstream-key")
	t.Setenv("OPENROUTER_API_KEY", "dummy-key")
	random.Init()
	program, err := filepath.Abs("test_helpers/scenarios/lsp_stages/users_code_pass_all/your_program.sh")
	require.NoError(t, err)
	harness := &test_case_harness.TestCaseHarness{Logger: logger.GetQuietLogger(""), Executable: executable.NewExecutable(program)}
	defer harness.RunTeardownFuncs()
	originalTransport := http.DefaultTransport
	defer func() { http.DefaultTransport = originalTransport }()
	var batches atomic.Int32
	http.DefaultTransport = aq1UpstreamTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != "openrouter.ai" {
			return originalTransport.RoundTrip(request)
		}
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			return nil, err
		}
		var results []string
		for _, message := range payload.Messages {
			if message.Role == "tool" {
				results = append(results, message.Content)
			}
		}
		var calls []any
		addCall := func(name string, arguments any) {
			encoded, _ := json.Marshal(arguments)
			calls = append(calls, map[string]any{"id": fmt.Sprintf("call-%d-%d", len(results), len(calls)), "type": "function", "function": map[string]string{"name": name, "arguments": string(encoded)}})
		}
		price := lsp_manager.PriceAPI
		if len(results) >= 5 && strings.HasPrefix(results[2], "# Pricing API") {
			price = "# Pricing API\n" + price
		}
		switch len(results) {
		case 0:
			addCall("LSP", map[string]any{"operation": "goToDefinition", "filePath": "checkout.py", "line": 5, "character": 12})
		case 1:
			var line, character int
			if _, err := fmt.Sscanf(results[0], "Defined in pricing.py:%d:%d", &line, &character); err != nil {
				return nil, err
			}
			addCall("LSP", map[string]any{"operation": "findReferences", "filePath": "pricing.py", "line": line, "character": character})
			for _, file := range []string{"pricing.py", "checkout.py", "reports.py"} {
				addCall("Read", map[string]string{"file_path": file})
			}
		case 5:
			batches.Add(1)
			checkout := strings.ReplaceAll(results[3], "invoice_total(250, 2)", `invoice_total(250, 2)["cents"]`)
			reports := strings.ReplaceAll(strings.ReplaceAll(results[4], "total(250, 2)", `total(250, 2)["cents"]`), "total(100, 1)", `total(100, 1)["cents"]`)
			for _, file := range []struct{ name, text string }{{"pricing.py", price}, {"checkout.py", checkout}, {"reports.py", reports}} {
				addCall("Write", map[string]string{"file_path": file.name, "content": file.text})
			}
		case 8:
			line := strings.Count(price[:strings.Index(price, "def total")], "\n") + 1
			addCall("LSP", map[string]any{"operation": "findReferences", "filePath": "pricing.py", "line": line, "character": 5})
			addCall("Bash", map[string]string{"command": "python3 -m unittest -v test_invoice.py"})
		case 10:
		default:
			return nil, fmt.Errorf("unexpected tool result count: %d", len(results))
		}
		message := map[string]any{"role": "assistant", "content": "Done."}
		if len(calls) > 0 {
			message["content"] = nil
			message["tool_calls"] = calls
		}
		response, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": message}}})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(response)))}, nil
	})

	// Act
	err = testLSP(harness, "ql9")

	// Assert
	require.NoError(t, err)
	require.EqualValues(t, 2, batches.Load())
}

// Reference-agent feedback and document opening obey the client contract.
func TestLSPReferenceClientBehavior(t *testing.T) {
	// Arrange
	command := exec.Command("python3", "-m", "unittest", "discover", "-s", "test_helpers/scenarios/lsp_stages/users_code_pass_all/app", "-p", "test_*.py")
	// Act
	output, err := command.CombinedOutput()
	// Assert
	require.NoError(t, err, string(output))
}

// LSP grading requires the real provider instead of falling back to canned model responses.
func TestLSPRequiresModelCredentials(t *testing.T) {
	// Arrange
	binary := lspFixtureBinary(t)
	directory := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(directory, "codecrafters.yml"), []byte("debug: false\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "your_program.sh"), []byte("#!/bin/sh\nexit 99\n"), 0755))
	command := exec.Command(binary)
	command.Env = append(os.Environ(),
		"CODECRAFTERS_SECRET_OPENROUTER_API_KEY=",
		"CODECRAFTERS_REPOSITORY_DIR="+directory,
		`CODECRAFTERS_TEST_CASES_JSON=[{"slug":"iy3","tester_log_prefix":"lsp-test","title":"LSP tool"}]`,
	)
	// Act
	output, err := command.CombinedOutput()
	// Assert
	require.Error(t, err, string(output))
	require.Contains(t, string(output), "CODECRAFTERS_SECRET_OPENROUTER_API_KEY environment variable not set")
}

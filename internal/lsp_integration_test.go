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

// A batch that repairs all callers before the next model request must pass QL9.
func TestLSPMigrationHandlesBatchedEdits(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "", false)
	// Assert
	require.NoError(t, err)
}

// A client that never collects diagnostics must fail even when every migration edit is correct.
func TestLSPRejectsMissingDiagnosticCollection(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "disabled", false)
	// Assert
	require.ErrorContains(t, err, "server-only diagnostic never reached a model request")
}

// Server analysis between a completed poll and the next model request does not cause a failure.
func TestLSPAllowsAnalysisAfterPolling(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "delayed-request", true)
	// Assert
	require.NoError(t, err)
}

func runLSPMigration(t *testing.T, mutation string, splitEdits bool) error {
	t.Helper()
	// Arrange
	t.Setenv("CODECRAFTERS_LSP_FIXTURE_BINARY", lspFixtureBinary(t))
	t.Setenv("CODECRAFTERS_SECRET_OPENROUTER_API_KEY", "test-upstream-key")
	t.Setenv("OPENROUTER_API_KEY", "dummy-key")
	random.Init()
	program, err := filepath.Abs("test_helpers/scenarios/lsp_stages/users_code_pass_all/your_program.sh")
	require.NoError(t, err)
	if mutation != "" && mutation != "rapid-writes" {
		directory := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(directory, "app"), 0755))
		for _, file := range []string{"your_program.sh", "app/main.py", "app/lsp_client.py"} {
			data, err := os.ReadFile(filepath.Join(filepath.Dir(program), file))
			require.NoError(t, err)
			if file == "app/main.py" {
				source := string(data)
				if mutation == "disabled" {
					source = strings.Replace(source, "batch = self.transport.notifications(self.cursor, 0)", "return \"\"\n        batch = self.transport.notifications(self.cursor, 0)", 1)
				} else if mutation == "omit-migration-diagnostics" {
					// Consume a real error report before discarding it, independent
					// of how quickly the fixture's asynchronous analysis finishes.
					replacement := `        if "-> Price:" in Path("pricing.py").read_text() and '["cents"]' not in Path("checkout.py").read_text():
            for _ in range(5):
                batch = server.transport.notifications(server.cursor, 1000)
                server.cursor = batch["cursor"]
                if any(d.get("message") == "Type Price is not assignable to return type int" for n in batch["notifications"] if n["method"] == "textDocument/publishDiagnostics" for d in n["params"]["diagnostics"]):
                    break
            else:
                raise RuntimeError("Fixture never delivered the expected migration diagnostic")
        diagnostics = server.new_diagnostics()
        if "Diagnostic delivery check" not in diagnostics:
            diagnostics = ""`
					source = strings.Replace(source, "        diagnostics = server.new_diagnostics()", replacement, 1)
				} else if mutation == "inline-headings" {
					changed := strings.Replace(source, `file + ":\n" + "\n".join(lines)`, `file + ":\t" + "\n".join(lines)`, 1)
					require.NotEqual(t, source, changed, "reference formatter mutation must be applied")
					source = changed
				} else if mutation == "unsaved-update" {
					source = strings.Replace(source, "        path.write_text(content, encoding=\"utf-8\")", "        pass  # Deliberately do not save the successful Write", 1)
				} else if mutation == "per-tool-diagnostics" {
					// Read feedback after the pricing edit, before the same tool
					// batch repairs callers. Long-poll for evidence, not a sleep.
					replacement := `            diagnostics = ""
            if name == "Write":
                for _ in range(5):
                    server.transport.notifications(server.cursor, 1000)
                    diagnostics += server.new_diagnostics()
                    if arguments["file_path"] != "pricing.py" or "Type Price is not assignable to return type int" in diagnostics:
                        break
                else:
                    raise RuntimeError("Fixture never delivered the expected migration diagnostic")
            content = result if isinstance(result, str) else json.dumps(result)
            content += diagnostics`
					changed := strings.Replace(source, "            content = result if isinstance(result, str) else json.dumps(result)", replacement, 1)
					require.NotEqual(t, source, changed, "per-tool feedback mutation must be applied")
					source = changed
				} else {
					source = "import time\n" + strings.Replace(source, "        request = urllib.request.Request(", "        time.sleep(0.06)\n        request = urllib.request.Request(", 1)
				}
				data = []byte(source)
			}
			require.NoError(t, os.WriteFile(filepath.Join(directory, file), data, 0755))
		}
		program = filepath.Join(directory, "your_program.sh")
	}
	harness := &test_case_harness.TestCaseHarness{Logger: logger.GetQuietLogger(""), Executable: executable.NewExecutable(program)}
	if mutation == "omit-migration-diagnostics" {
		harness.Logger.IsQuiet = false
	}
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
		probe := false
		for _, message := range payload.Messages {
			if message.Role == "user" && strings.Contains(message.Content, "Do not edit files or run other tools.") {
				probe = true
			}
		}
		if !probe && (len(payload.Messages) == 0 || payload.Messages[0].Role != "system" || !strings.Contains(payload.Messages[0].Content, "Current project context: pricing.total")) {
			return nil, fmt.Errorf("current-definition guidance did not reach the live provider")
		}
		var results []string
		for _, message := range payload.Messages {
			if message.Role == "tool" {
				results = append(results, message.Content)
			}
		}
		if mutation == "per-tool-diagnostics" && len(results) == 8 && !strings.Contains(results[5], lsp_manager.ArgumentTypeDiagnostic) {
			return nil, fmt.Errorf("earlier tool feedback did not retain the migration diagnostic")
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
		if !probe && mutation != "unsaved-update" && (len(results) == 8 || len(results) == 9) {
			definitionLine := strings.Count(price[:strings.Index(price, "def total")], "\n") + 1
			if !strings.Contains(payload.Messages[0].Content, fmt.Sprintf("line %d, character 5", definitionLine)) {
				return nil, fmt.Errorf("guidance did not follow the edited pricing definition")
			}
		}
		if !probe || len(results) == 0 {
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
			case 5, 6:
				if len(results) == 5 {
					batches.Add(1)
				}
				checkout := strings.ReplaceAll(results[3], "invoice_total(250, 2)", `invoice_total(250, 2)["cents"]`)
				reports := strings.ReplaceAll(strings.ReplaceAll(results[4], "total(250, 2)", `total(250, 2)["cents"]`), "total(100, 1)", `total(100, 1)["cents"]`)
				for _, file := range []struct{ name, text string }{{"pricing.py", price}, {"checkout.py", checkout}, {"reports.py", reports}} {
					if splitEdits && (len(results) == 5 && file.name != "pricing.py" || len(results) == 6 && file.name == "pricing.py") {
						continue
					}
					if mutation == "rapid-writes" && file.name == "pricing.py" {
						addCall("Write", map[string]string{"file_path": file.name, "content": file.text + "\n# Intermediate save\n"})
					}
					addCall("Write", map[string]string{"file_path": file.name, "content": file.text})
				}
			case 8, 9:
				line := strings.Count(price[:strings.Index(price, "def total")], "\n") + 1
				addCall("LSP", map[string]any{"operation": "findReferences", "filePath": "pricing.py", "line": line, "character": 5})
				addCall("Bash", map[string]string{"command": "python3 -m unittest -v test_invoice.py"})
			case 10, 11:
			default:
				return nil, fmt.Errorf("unexpected tool result count: %d", len(results))
			}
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
	if mutation != "omit-migration-diagnostics" && mutation != "unsaved-update" {
		require.EqualValues(t, 2, batches.Load())
	}
	return err
}

// Feedback read after an earlier Write remains valid when later calls repair the same batch.
func TestLSPAcceptsDiagnosticsCollectedAfterEachTool(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "per-tool-diagnostics", false)
	// Assert
	require.NoError(t, err)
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

// Received migration diagnostics cannot be discarded even if the separate delivery probe works.
func TestLSPRejectsDiscardedMigrationDiagnostics(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "omit-migration-diagnostics", true)
	// Assert
	require.ErrorContains(t, err, "the model never saw the server's diagnostic")
}

// A real diagnostic failure prints the client timeline in the ordinary tester log.
func TestLSPDiagnosticFailureLogsClientTimeline(t *testing.T) {
	// Arrange
	output, err := os.CreateTemp(t.TempDir(), "tester-log-")
	require.NoError(t, err)
	previousStdout := os.Stdout
	os.Stdout = output
	t.Cleanup(func() {
		os.Stdout = previousStdout
		output.Close()
	})
	// Act
	err = runLSPMigration(t, "omit-migration-diagnostics", true)
	// Assert
	require.Error(t, err)
	data, readErr := os.ReadFile(output.Name())
	require.NoError(t, readErr)
	log := string(data)
	require.Contains(t, log, "Diagnostic timeline")
	require.Contains(t, log, "Client textDocument/didChange: pricing.py version 2")
	require.Contains(t, log, "Poll #")
	require.Contains(t, log, "Model request #")
	require.Contains(t, log, "checkout.py at 5:12 (1-based)")
}

// Consecutive synchronized writes remain valid while the asynchronous server processes earlier text.
func TestLSPAcceptsConsecutiveWritesBeforeAnalysis(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "rapid-writes", false)
	// Assert
	require.NoError(t, err)
}

// A notification cannot claim text that a successful Write did not actually save.
func TestLSPRejectsUnsavedDocumentUpdates(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "unsaved-update", false)
	// Assert
	require.ErrorContains(t, err, "text differs from the saved contents of pricing.py")
}

// Compact reference sections remain valid throughout a migration with real LSP traffic.
func TestLSPAcceptsInlineReferenceHeadings(t *testing.T) {
	// Arrange / Act
	err := runLSPMigration(t, "inline-headings", false)
	// Assert
	require.NoError(t, err)
}

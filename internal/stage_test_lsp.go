package internal

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/codecrafters-io/claude-code-tester/internal/lsp_manager"
	"github.com/codecrafters-io/claude-code-tester/internal/lsp_transport"
	"github.com/codecrafters-io/claude-code-tester/internal/workspace_manager"
	"github.com/codecrafters-io/claude-code-tester/proxy_server"
	"github.com/codecrafters-io/tester-utils/test_case_harness"
)

func testLSP(stageHarness *test_case_harness.TestCaseHarness, slug string) error {
	stageHarness.Executable.TimeoutInMilliseconds = 45 * 1000
	originalURL, hadURL := os.LookupEnv("OPENROUTER_BASE_URL")
	defer func() {
		if hadURL {
			_ = os.Setenv("OPENROUTER_BASE_URL", originalURL)
		} else {
			_ = os.Unsetenv("OPENROUTER_BASE_URL")
		}
	}()
	for _, testCase := range lsp_manager.Cases(slug) {
		stageHarness.Logger.Infof("Case: %s", testCase.Name)
		workspace := workspace_manager.NewWorkspaceManager()
		workspace.BootstrapExecutableWorkspace(stageHarness)
		// The path has no characters a file URI would need to encode, so URI
		// encoding isn't part of what any stage checks.
		project := filepath.Join(workspace.GetWorkspaceDirPath(), "invoice_project")
		if err := os.Mkdir(project, 0755); err != nil {
			return err
		}
		project, err := filepath.EvalSymlinks(project)
		if err != nil {
			return err
		}
		stageHarness.Executable.WorkingDir = project
		files := testCase.Files
		if files == nil {
			files = lsp_manager.Project(false)
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(project, name), []byte(files[name]), 0644); err != nil {
				return err
			}
			stageHarness.Logger.Infof("Wrote %s: %q", name, files[name])
		}
		controlDir, err := os.MkdirTemp("", "codecrafters-lsp-control-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(controlDir)
		config := testCase.Config
		if config.DiagnosticProbe != "" {
			marker := make([]byte, 16)
			if _, err := rand.Read(marker); err != nil {
				return err
			}
			config.DiagnosticProbe = fmt.Sprintf("Diagnostic delivery check %x", marker)
		}
		config.Stage = slug
		config.Root = project
		config.Log = filepath.Join(controlDir, "events.jsonl")
		configPath := filepath.Join(controlDir, "server.json")
		encoded, _ := json.Marshal(config)
		if err := os.WriteFile(configPath, encoded, 0600); err != nil {
			return err
		}
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		// Test binaries do not dispatch the fixture CLI. The Go tests set a
		// built tester binary explicitly rather than recursively running tests.
		if fixture := os.Getenv("CODECRAFTERS_LSP_FIXTURE_BINARY"); fixture != "" {
			binary = fixture
		}
		configuration, _ := json.Marshal(map[string]any{"python": map[string]any{"command": binary, "args": []string{"--lsp-fixture", configPath}, "extensionToLanguage": map[string]string{".py": "python"}}})
		if err := os.WriteFile(filepath.Join(project, ".lsp.json"), configuration, 0644); err != nil {
			return err
		}
		stageHarness.Logger.Infof("Wrote .lsp.json: %s", configuration)

		var modelGuidance proxy_server.RequestTransform
		if slug == "ql9" && config.DiagnosticProbe == "" {
			modelGuidance = lspDefinitionGuidance(project)
		}
		recorder, modelURL, closeModel, err := proxy_server.StartIsolatedProxyServer(stageHarness, modelGuidance)
		if err != nil {
			return err
		}
		stageHarness.RegisterTeardownFunc(closeModel)
		if err := os.Setenv("OPENROUTER_BASE_URL", modelURL); err != nil {
			return err
		}
		stageHarness.Logger.Infof("$ ./your_program.sh -p %s", shellescape.Quote(testCase.Prompt))
		// The course owns startup and framing. The submitted agent owns document messages.
		oldTransport, hadTransport := os.LookupEnv("CODECRAFTERS_LSP_URL")
		var configurationBeforeModel atomic.Bool
		var updatesMutex sync.Mutex
		var documentUpdates []lsp_manager.Event
		var documentError error
		var notificationBatches []lsp_manager.NotificationBatch
		transport, err := lsp_transport.Start(filepath.Join(project, ".lsp.json"))
		if err != nil {
			return err
		}
		// Observe the client's updates before an asynchronous server consumes them.
		target, err := url.Parse(transport.URL)
		if err != nil {
			transport.Close()
			return err
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		if slug == "ql9" {
			proxy.ModifyResponse = func(response *http.Response) error {
				if response.Request.URL.Path != target.Path+"/notifications" || response.StatusCode != http.StatusOK {
					return nil
				}
				body, err := io.ReadAll(response.Body)
				response.Body.Close()
				if err != nil {
					return err
				}
				response.Body = io.NopCloser(bytes.NewReader(body))
				var batch lsp_manager.NotificationBatch
				if err := json.Unmarshal(body, &batch); err != nil {
					return err
				}
				batch.Time = time.Now().UnixNano()
				updatesMutex.Lock()
				notificationBatches = append(notificationBatches, batch)
				updatesMutex.Unlock()
				return nil
			}
		}
		setupProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/configuration" && len(recorder.ModelRequestBodies()) == 0 {
				configurationBeforeModel.Store(true)
			}
			if r.Method == http.MethodPost && r.URL.Path == "/notify" {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				var message lsp_manager.Message
				if json.Unmarshal(body, &message) == nil && (message.Method == "textDocument/didOpen" || message.Method == "textDocument/didChange") {
					if err := lsp_manager.CheckSavedDocument(project, message); err != nil {
						updatesMutex.Lock()
						if documentError == nil {
							documentError = err
						}
						updatesMutex.Unlock()
						http.Error(w, err.Error(), http.StatusBadRequest)
						return
					}
					updatesMutex.Lock()
					documentUpdates = append(documentUpdates, lsp_manager.Event{Time: time.Now().UnixNano(), Direction: "client", Message: message})
					updatesMutex.Unlock()
				}
			}
			proxy.ServeHTTP(w, r)
		}))
		os.Setenv("CODECRAFTERS_LSP_URL", setupProxy.URL)

		result, runError := stageHarness.Executable.Run("-p", testCase.Prompt)
		setupProxy.Close()
		transport.Close()
		if hadTransport {
			os.Setenv("CODECRAFTERS_LSP_URL", oldTransport)
		} else {
			os.Unsetenv("CODECRAFTERS_LSP_URL")
		}
		closeModel()
		updatesMutex.Lock()
		savedDocumentError := documentError
		updatesMutex.Unlock()
		if savedDocumentError != nil {
			return fmt.Errorf("%s: %w", testCase.Name, savedDocumentError)
		}
		if runError != nil {
			return fmt.Errorf("%s: %w", testCase.Name, runError)
		}
		if failure := lsp_manager.ServerFailure(config.Log); failure != "" {
			return fmt.Errorf("%s: the language server stopped because %s", testCase.Name, failure)
		}
		if result.ExitCode != 0 {
			return fmt.Errorf("%s: program exited %d; stdout %q; stderr %q", testCase.Name, result.ExitCode, result.Stdout, result.Stderr)
		}
		if slug == "iy3" && !configurationBeforeModel.Load() {
			return fmt.Errorf("%s: connect with the supplied client and call configuration with {} before the first model request", testCase.Name)
		}
		config.ModelRequestTimes = recorder.ModelRequestTimes()
		updatesMutex.Lock()
		config.DocumentUpdates = append([]lsp_manager.Event(nil), documentUpdates...)
		config.NotificationBatches = append([]lsp_manager.NotificationBatch(nil), notificationBatches...)
		updatesMutex.Unlock()
		if err := lsp_manager.Check(testCase, slug, config, recorder.ModelRequestBodies()); err != nil {
			if slug == "ql9" {
				stageHarness.Logger.Infof("Diagnostic timeline (client-visible reports and new tool-text mentions; positions are 1-based):")
				for _, line := range lsp_manager.DiagnosticTrace(config, recorder.ModelRequestBodies()) {
					stageHarness.Logger.Infof("%s", line)
				}
			}
			return fmt.Errorf("%s: %w", testCase.Name, err)
		}
		if slug == "ql9" && config.DiagnosticProbe == "" {
			stageHarness.Logger.Successf("Migrated pricing.total and its callers; unrelated preview.total is unchanged")
			stageHarness.Logger.Successf("Diagnostic feedback matched current document versions before model requests")
			stageHarness.Logger.Successf("Project tests passed through Bash: checkout 500 cents, reporting 600 cents")
		}
		if config.DiagnosticProbe != "" {
			stageHarness.Logger.Successf("Delivered the server-only diagnostic to the model with its file and position")
		}
		if slug == "iy3" {
			stageHarness.Logger.Successf("Advertised LSP and returned a matching tool response")
		}
		if slug == "gz6" {
			stageHarness.Logger.Successf("Resolved invoice_total to pricing.total; preview.total is unrelated")
		}
		if slug == "rb6" && !testCase.Config.EmptyReferences {
			stageHarness.Logger.Successf("Returned the affected pricing callers; excluded unrelated preview.total")
		}
		if slug == "bn2" && len(testCase.WantDefinitions) > 1 {
			stageHarness.Logger.Successf("Definition lookup followed the updated import without restarting the server")
		}
		stageHarness.Logger.Successf("Case %s passed protocol, tool-result and file checks", testCase.Name)
	}
	return nil
}

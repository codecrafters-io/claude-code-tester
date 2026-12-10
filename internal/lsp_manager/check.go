package lsp_manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

type call struct {
	ID        string
	Arguments map[string]any
	Result    string
}

func calls(requests []string) []call {
	results := ToolResults(requests)
	seen := map[string]bool{}
	var ordered []call
	for _, body := range requests {
		var request struct {
			Messages []struct {
				Role      string `json:"role"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"messages"`
		}
		if json.Unmarshal([]byte(body), &request) != nil {
			continue
		}
		for _, message := range request.Messages {
			for _, tool := range message.ToolCalls {
				if seen[tool.ID] {
					continue
				}
				seen[tool.ID] = true
				var arguments map[string]any
				if json.Unmarshal([]byte(tool.Function.Arguments), &arguments) != nil {
					continue
				}
				ordered = append(ordered, call{ID: tool.ID, Arguments: arguments, Result: results[tool.ID]})
			}
		}
	}
	return ordered
}

// ContainsJSON allows a result envelope, while retaining array cardinality and
// numeric types. A references result with extra grep matches must not pass.
func ContainsJSON(content string, expected any) bool {
	var actual any
	if json.Unmarshal([]byte(content), &actual) != nil {
		return false
	}
	encoded, _ := json.Marshal(expected)
	json.Unmarshal(encoded, &expected)
	return containsNode(actual, expected)
}

func containsNode(actual, expected any) bool {
	if equalNode(actual, expected) {
		return true
	}
	switch value := actual.(type) {
	case map[string]any:
		for _, child := range value {
			if containsNode(child, expected) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if containsNode(child, expected) {
				return true
			}
		}
	}
	return false
}

func equalNode(actual, expected any) bool {
	switch want := expected.(type) {
	case map[string]any:
		got, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range want {
			child, exists := got[key]
			if !exists || !equalNode(child, value) {
				return false
			}
		}
		return true
	case []any:
		got, ok := actual.([]any)
		if !ok || len(got) != len(want) {
			return false
		}
		used := make([]bool, len(got))
		for _, item := range want {
			found := false
			for index, child := range got {
				if !used[index] && equalNode(child, item) {
					used[index] = true
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(actual, expected)
	}
}

func checkSetupTools(requests []string) error {
	if len(requests) == 0 {
		return fmt.Errorf("the user's prompt never reached the LLM")
	}
	for _, body := range requests {
		var request struct {
			Tools []struct {
				Function struct {
					Name       string `json:"name"`
					Parameters struct {
						Type       string                     `json:"type"`
						Properties map[string]json.RawMessage `json:"properties"`
						Required   []string                   `json:"required"`
					} `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal([]byte(body), &request); err != nil {
			return err
		}
		advertised := false
		for _, tool := range request.Tools {
			parameters := tool.Function.Parameters
			if tool.Function.Name != "LSP" && parameters.Properties["operation"] == nil {
				continue
			}
			if parameters.Type != "object" {
				return fmt.Errorf("the LSP parameters schema must have type object")
			}
			for name, kind := range map[string]string{"operation": "string", "filePath": "string", "line": "integer", "character": "integer"} {
				var property struct {
					Type    string   `json:"type"`
					Enum    []string `json:"enum"`
					Minimum *float64 `json:"minimum"`
					Maximum *float64 `json:"maximum"`
				}
				if json.Unmarshal(parameters.Properties[name], &property) != nil || property.Type != kind || !slices.Contains(parameters.Required, name) {
					return fmt.Errorf("advertise the supplied LSP schema with required %s of type %s", name, kind)
				}
				if kind == "integer" && (property.Minimum == nil || *property.Minimum != 1 || property.Maximum != nil && *property.Maximum < 1) {
					return fmt.Errorf("the LSP %s schema must allow one-based positions with minimum 1", name)
				}
				if name == "operation" && !slices.Contains(property.Enum, "goToDefinition") {
					return fmt.Errorf("the LSP operation enum must include goToDefinition")
				}
			}
			advertised = true
			break
		}
		if !advertised {
			return fmt.Errorf("advertise the supplied LSP tool in every model request")
		}
	}
	return nil
}

// The first stage accepts any placeholder sent back to the model under its
// original call ID. The text is the learner's choice, so only its presence counts.
func checkPlaceholderResponse(tools []call) error {
	for _, tool := range tools {
		if tool.Arguments["operation"] != "goToDefinition" {
			continue
		}
		if strings.TrimSpace(tool.Result) == "" {
			return fmt.Errorf("the model's LSP call %s got no tool result; send a tool message with tool_call_id %q", tool.ID, tool.ID)
		}
		return nil
	}
	return fmt.Errorf("the model never called the LSP tool with operation goToDefinition; check that every request advertises the LSP tool")
}

// A Read must return the complete file contents in its own tool result.
func checkRead(root, name, text string, tools []call) error {
	for _, tool := range tools {
		file, _ := tool.Arguments["file_path"].(string)
		if file == "" {
			file, _ = tool.Arguments["path"].(string)
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		if tool.Arguments["content"] == nil && filepath.Clean(file) == filepath.Join(root, name) && readContainsSource(tool.Result, text) {
			return nil
		}
	}
	return fmt.Errorf("read %s and return its complete contents to the model", name)
}

func queryMatches(message Message, action Query) bool {
	var params struct {
		Document Document `json:"textDocument"`
		Position Position `json:"position"`
	}
	if json.Unmarshal(message.Params, &params) != nil {
		return false
	}
	return message.Method == protocolMethod(action.Operation) && params.Document.URI == URI(action.File) && params.Position == (Position{Line: action.Line, Character: action.Character})
}

func checkQueryResponse(tool call, response Message, root string) error {
	if len(response.Error) > 0 {
		var failure struct {
			Message string `json:"message"`
		}
		json.Unmarshal(response.Error, &failure)
		if !strings.Contains(tool.Result, failure.Message) {
			return fmt.Errorf("the server's error did not reach the model for %s", tool.ID)
		}
	} else if err := checkFormattedResult(tool.Result, response.Result, root); err != nil {
		return fmt.Errorf("%s result for tool call %s: %w", tool.Arguments["operation"], tool.ID, err)
	}
	return nil
}

func Check(c Case, slug string, config Config, requests []string) error {
	if slug == "iy3" {
		if err := checkSetupTools(requests); err != nil {
			return err
		}
	}
	events, err := Events(config.Log)
	if err != nil {
		return fmt.Errorf("language server never recorded initialize: %w", err)
	}
	var received []Message
	responses := map[string]Message{}
	ended := false
	serverPID := 0
	for _, event := range events {
		if serverPID == 0 {
			serverPID = event.PID
		} else if event.PID != serverPID {
			return fmt.Errorf("use one language-server process for the entire invocation")
		}
		if event.Direction == "failure" {
			return fmt.Errorf("language-server protocol failed: %s", event.Detail)
		}
		if event.Direction == "ended" {
			ended = true
		}
		if event.Direction == "received" {
			received = append(received, event.Message)
		}
		if event.Direction == "sent" && len(event.Message.ID) > 0 {
			responses[string(event.Message.ID)] = event.Message
		}
	}
	if len(received) == 0 || received[0].Method != "initialize" {
		return fmt.Errorf("expected initialize as the first server message")
	}
	if !ended {
		return fmt.Errorf("the language-server process was not closed")
	}

	if len(requests) == 0 {
		return fmt.Errorf("the user's prompt never reached the LLM")
	}
	if reply, ok := responses[string(received[0].ID)]; !ok || len(reply.Error) > 0 {
		return fmt.Errorf("invalid initialization request: %s", reply.Error)
	}

	if len(received) < 2 || received[1].Method != "initialized" {
		return fmt.Errorf("send initialized after the successful initialization response")
	}
	ids := map[string]bool{}
	for _, message := range received {
		if message.Method == "initialized" || message.Method == "exit" || strings.HasPrefix(message.Method, "textDocument/did") {
			if len(message.ID) > 0 {
				return fmt.Errorf("notification %s must not have an ID", message.Method)
			}
		} else if len(message.ID) == 0 {
			return fmt.Errorf("request %s must have an ID", message.Method)
		}
		if len(message.ID) > 0 {
			if ids[string(message.ID)] {
				return fmt.Errorf("reused LSP request ID %s", message.ID)
			}
			ids[string(message.ID)] = true
		}
	}
	var queryMessages []Message
	var queryTexts []string
	documents := map[string]string{}
	for _, message := range received {
		var params struct {
			TextDocument   Document `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		json.Unmarshal(message.Params, &params)
		if message.Method == "textDocument/didOpen" {
			documents[params.TextDocument.URI] = params.TextDocument.Text
		}
		if message.Method == "textDocument/didChange" && len(params.ContentChanges) == 1 {
			documents[params.TextDocument.URI] = params.ContentChanges[0].Text
		}
		if len(message.ID) > 0 && strings.HasPrefix(message.Method, "textDocument/") {
			queryMessages = append(queryMessages, message)
			queryTexts = append(queryTexts, documents[params.TextDocument.URI])
		}
	}
	allCalls := calls(requests)
	if slug == "iy3" && len(queryMessages) == 0 {
		return checkPlaceholderResponse(allCalls)
	}
	expectedQueries := c.Queries
	queryCalls := []call{}
	for _, tool := range allCalls {
		if operation, ok := tool.Arguments["operation"].(string); ok && operation != "" {
			queryCalls = append(queryCalls, tool)
		}
	}
	if len(queryMessages) < len(queryCalls) {
		return fmt.Errorf("the model made %d LSP tool call(s), but your program sent %d request(s) to the language server; each LSP call should send one request, such as textDocument/definition, with the request action", len(queryCalls), len(queryMessages))
	}
	if len(queryMessages) > len(queryCalls) {
		return fmt.Errorf("your program sent %d request(s) to the language server, but the model made only %d LSP tool call(s); send one request per LSP call", len(queryMessages), len(queryCalls))
	}
	matchedQueries := make([]call, len(expectedQueries))
	matchedCount := 0
	callPositions := map[string]int{}
	firstWrite, lastWrite := len(allCalls), -1
	for index, tool := range allCalls {
		callPositions[tool.ID] = index
		if tool.Arguments["content"] != nil {
			if firstWrite == len(allCalls) {
				firstWrite = index
			}
			lastWrite = index
		}
	}
	usedQueries := map[int]bool{}
	for _, tool := range queryCalls {
		operation, _ := tool.Arguments["operation"].(string)
		file, _ := tool.Arguments["filePath"].(string)
		if file == "" {
			file, _ = tool.Arguments["path"].(string)
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(config.Root, file)
		}
		line, _ := tool.Arguments["line"].(float64)
		character, _ := tool.Arguments["character"].(float64)
		action := Query{Operation: operation, File: file, Line: int(line) - 1, Character: int(character) - 1}
		index := -1
		for candidate, message := range queryMessages {
			if usedQueries[candidate] || !queryMatches(message, action) {
				continue
			}
			if index == -1 {
				index = candidate
			}
			if response, ok := responses[string(message.ID)]; ok && checkQueryResponse(tool, response, config.Root) == nil {
				index = candidate
				break
			}
		}
		if index == -1 {
			return fmt.Errorf("no language-server request matches %s on %s at %d:%d", operation, file, int(line), int(character))
		}
		usedQueries[index] = true
		message := queryMessages[index]
		for expectedIndex, expected := range expectedQueries {
			if matchedQueries[expectedIndex].ID != "" || slug != "ql9" && expectedIndex != matchedCount {
				continue
			}
			if slug == "ql9" {
				position := callPositions[tool.ID]
				if expected.AfterEdits && position <= lastWrite || !expected.AfterEdits && position >= firstWrite {
					continue
				}
			}
			samePosition := action.Line == expected.Line && action.Character == expected.Character
			if expected.AtDefinition {
				analysis, err := analyzeSources(map[string]string{expected.File: queryTexts[index]})
				if err != nil {
					return err
				}
				location, ok := analysis.Definitions[expected.File]
				samePosition = ok && action.Line == location.Start.Line && action.Character >= location.Start.Character && action.Character < location.End.Character
			}
			samePosition = samePosition && action.Operation == expected.Operation && filepath.Clean(file) == filepath.Join(config.Root, expected.File)
			currentType := len(c.WantDefinitions) == 0 || expectedIndex < len(c.WantDefinitions) && strings.Contains(tool.Result, c.WantDefinitions[expectedIndex])
			if samePosition && currentType {
				matchedQueries[expectedIndex] = tool
				matchedCount++
				break
			}
		}
		var params struct {
			TextDocument Document `json:"textDocument"`
			Position     Position `json:"position"`
			Context      struct {
				IncludeDeclaration bool `json:"includeDeclaration"`
			} `json:"context"`
		}
		json.Unmarshal(message.Params, &params)
		if message.Method != protocolMethod(action.Operation) || params.TextDocument.URI != URI(action.File) || params.Position != (Position{Line: action.Line, Character: action.Character}) {
			return fmt.Errorf("expected %s for %s at %d:%d, got %s %s", action.Operation, action.File, action.Line, action.Character, message.Method, message.Params)
		}
		if action.Operation == "findReferences" && !params.Context.IncludeDeclaration {
			return fmt.Errorf("findReferences must request includeDeclaration: true, as Claude Code does")
		}
		response, ok := responses[string(message.ID)]
		if !ok {
			return fmt.Errorf("missing response for request %s", message.ID)
		}
		if err := checkQueryResponse(tool, response, config.Root); err != nil {
			return err
		}
	}
	// Every open document must reflect the final contents on disk. Restarting or
	// omitting synchronization cannot turn an old server view into a pass.
	latest := map[string]Document{}
	for _, message := range received {
		if message.Method == "textDocument/didOpen" {
			var p struct {
				Document Document `json:"textDocument"`
			}
			json.Unmarshal(message.Params, &p)
			latest[p.Document.URI] = p.Document
		}
		if message.Method == "textDocument/didChange" {
			var p struct {
				Document Document `json:"textDocument"`
				Changes  []struct {
					Text string `json:"text"`
				} `json:"contentChanges"`
			}
			json.Unmarshal(message.Params, &p)
			if len(p.Changes) == 1 {
				p.Document.Text = p.Changes[0].Text
				latest[p.Document.URI] = p.Document
			}
		}
	}
	for uri, document := range latest {
		path, _ := Path(uri)
		text, err := os.ReadFile(path)
		if err != nil || string(text) != document.Text {
			return fmt.Errorf("server still has stale text for %s; after a successful Write, send didChange for an open file or didOpen with its new contents", filepath.Base(path))
		}
	}
	if matchedCount != len(expectedQueries) {
		for index, expected := range expectedQueries {
			if matchedQueries[index].ID != "" {
				continue
			}
			position := fmt.Sprintf("at line %d, character %d", expected.Line+1, expected.Character+1)
			if expected.AtDefinition {
				position = "at the current definition of total (1-based, as the definition lookup returns it)"
			}
			phase := ""
			if slug == "ql9" {
				phase = " before editing"
				if expected.AfterEdits {
					phase = " after editing"
				}
			}
			made := "none"
			if len(queryCalls) > 0 {
				var summaries []string
				for _, tool := range queryCalls {
					operation, _ := tool.Arguments["operation"].(string)
					file, _ := tool.Arguments["filePath"].(string)
					line, _ := tool.Arguments["line"].(float64)
					character, _ := tool.Arguments["character"].(float64)
					summaries = append(summaries, fmt.Sprintf("%s on %s at line %d, character %d", operation, file, int(line), int(character)))
				}
				made = strings.Join(summaries, "; ")
			}
			hint := ""
			if len(queryCalls) == 0 {
				hint = fmt.Sprintf(". If the model replied without calling the tool, check that the LSP tool's operation enum includes %s", expected.Operation)
			}
			return fmt.Errorf("missing %s on %s %s%s in the model conversation; the model's LSP calls were: %s%s", expected.Operation, expected.File, position, phase, made, hint)
		}
	}
	if slug == "ql9" && config.DiagnosticProbe != "" {
		if firstWrite != len(allCalls) {
			return fmt.Errorf("leave files unchanged during the diagnostic delivery check")
		}
		if err := checkDiagnosticsReachedModel(config, events, requests); err != nil {
			return err
		}
		for _, body := range requests {
			for _, content := range diagnosticToolResults(body) {
				issue := diagnosticIssue{File: "checkout.py", Position: Position{Line: 4, Character: 11}, Message: config.DiagnosticProbe}
				if diagnosticOccurrences(content, issue) > 0 {
					return nil
				}
			}
		}
		return fmt.Errorf("the server-only diagnostic never reached a model request; read queued notifications and append new diagnostics to the latest tool result")
	}
	if slug == "ql9" {
		// Recompute locations from disk so a cached closed file cannot pass with stale ranges.
		current := projectState{Root: config.Root, Documents: map[string]Document{}}
		expected, _ := json.Marshal(current.references(true))
		if err := checkFormattedResult(matchedQueries[len(matchedQueries)-1].Result, expected, config.Root); err != nil {
			return fmt.Errorf("follow-up references don't match the edited files (%v); synchronize edited closed files such as reports.py with didOpen", err)
		}
		if err := checkMigration(c, config.Root, allCalls); err != nil {
			return err
		}
		return checkDiagnosticsReachedModel(config, events, requests)
	}

	files := c.Files
	if files == nil {
		files = Project(false)
	}
	for _, name := range c.ReadFiles {
		if err := checkRead(config.Root, name, files[name], allCalls); err != nil {
			return err
		}
	}

	if slug == "bn2" {
		return checkCheckoutImport(config.Root, strings.TrimSuffix(c.WantDefinitions[len(c.WantDefinitions)-1], ".py"))
	}

	return nil
}

// Check the requested import and caller behavior without prescribing source bytes.
func checkCheckoutImport(root, module string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "python3", "-B", "-c", `
import importlib
import sys
import types
from pathlib import Path

module = sys.argv[1]
checkout = types.ModuleType("checkout")
checkout.__file__ = str(Path("checkout.py").resolve())
checkout.__package__ = ""
sys.modules["checkout"] = checkout
exec(compile(Path("checkout.py").read_bytes(), "checkout.py", "exec"), checkout.__dict__)
target = importlib.import_module(module)
assert getattr(checkout, "invoice_total", None) is target.total, "checkout.py must bind invoice_total to " + module + ".total"
amount = checkout.checkout_total()
expected = 500 if module == "pricing" else 450
assert type(amount) is int and amount == expected, "checkout_total() must return integer " + str(expected)

calls = []
def total(price, quantity):
    calls.append((price, quantity))
    return 937
checkout.invoice_total = total
assert checkout.checkout_total() == 937 and calls == [(250, 2)], "checkout_total() must call invoice_total with price 250 and quantity 2 and return its result"
`, module)
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("checkout.py import and behavior check failed: %s: %w", output, err)
	}
	return nil
}

// The capstone checks behavior rather than requiring one spelling of the migration.
func checkMigration(c Case, root string, tools []call) error {
	lastWrite := -1
	writes := map[string]bool{}
	for index, tool := range tools {
		if tool.Arguments["content"] == nil {
			continue
		}
		lastWrite = index
		file, _ := tool.Arguments["file_path"].(string)
		if file == "" {
			file, _ = tool.Arguments["path"].(string)
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		writes[filepath.Clean(file)] = true
	}
	for _, name := range []string{"pricing.py", "checkout.py", "reports.py"} {
		if !writes[filepath.Join(root, name)] {
			return fmt.Errorf("use Write to migrate %s", name)
		}
	}
	for name, original := range c.Files {
		if name == "pricing.py" || name == "checkout.py" || name == "reports.py" {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(contents) != original {
			return fmt.Errorf("unrelated file %s must remain unchanged", name)
		}
	}
	tested := false
	for index, tool := range tools {
		command, _ := tool.Arguments["command"].(string)
		if index > lastWrite && strings.Contains(command, "unittest") && strings.Contains(command, "test_invoice") && strings.Contains(tool.Result, "Ran 5 tests") && strings.Contains(tool.Result, "OK") && !strings.Contains(tool.Result, "FAILED") {
			tested = true
		}
	}
	if !tested {
		return fmt.Errorf("run the project tests through Bash after editing and return the passing test output to the model")
	}
	// Independently verify the API and caller behavior, even if Bash output was fabricated.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "python3", "-B", "-c", `
from pricing import Price, total
from checkout import checkout_total
from reports import report_total
from typing import is_typeddict, get_type_hints
import unittest
assert is_typeddict(Price) and get_type_hints(Price).get("cents") is int, "Price must be a TypedDict with integer cents"
assert get_type_hints(total).get("return") is Price, "pricing.total must declare its Price return type"
for price, quantity in [(250, 2), (100, 1), (37, 4), (0, 5)]:
    assert total(price, quantity) == {"cents": price * quantity}, "pricing.total must return cents in an object"
assert type(checkout_total()) is int and checkout_total() == 500, "checkout must still return integer 500"
assert type(report_total()) is int and report_total() == 600, "reporting must still return integer 600"
suite = unittest.defaultTestLoader.loadTestsFromName("test_invoice")
assert unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful()
`)
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("migration behavior check failed: %s: %w", output, err)
	}
	return nil
}

// toolContent reads a message's content, which OpenAI sends either as a string
// or as a list of text blocks. Both forms yield the same text Claude Code shows.
// An empty list or a block of another kind reports ok == false, so callers keep
// their raw JSON fallback instead of seeing a quietly emptied result.
func toolContent(raw json.RawMessage) (string, bool) {
	var content string
	if json.Unmarshal(raw, &content) == nil {
		return content, true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return "", false
	}
	var blocks []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil || len(blocks) == 0 {
		return "", false
	}
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Text == nil || block.Type != "" && block.Type != "text" {
			return "", false
		}
		texts = append(texts, *block.Text)
	}
	return strings.Join(texts, "\n"), true
}

// ToolResults retains IDs and result boundaries. Searching concatenated API
// bodies would incorrectly accept a stale result from an older tool call.
func ToolResults(requests []string) map[string]string {
	results := map[string]string{}
	for _, body := range requests {
		var request struct {
			Messages []struct {
				Role    string          `json:"role"`
				ID      string          `json:"tool_call_id"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal([]byte(body), &request) != nil {
			continue
		}
		for _, message := range request.Messages {
			if message.Role != "tool" {
				continue
			}
			content, ok := toolContent(message.Content)
			if !ok {
				content = string(message.Content)
			}
			if _, exists := results[message.ID]; !exists {
				results[message.ID] = content
			}
		}
	}
	return results
}

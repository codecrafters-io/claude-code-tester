package lsp_manager

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A server log where checkout.py is open at version 2 and pricing.py's change breaks it.
func publishedLog(t *testing.T, root string, version *int, message string) []Event {
	t.Helper()
	uri := URI(filepath.Join(root, "checkout.py"))
	opened, _ := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": uri, "version": 2}})
	report := map[string]any{"uri": uri, "diagnostics": []any{map[string]any{
		"message": message, "severity": 1,
		"range": Range{Start: Position{Line: 4, Character: 11}, End: Position{Line: 4, Character: 32}},
	}}}
	if version != nil {
		report["version"] = *version
	}
	published, _ := json.Marshal(report)
	return []Event{
		{Time: 1, Direction: "received", Message: Message{Method: "textDocument/didChange", Params: opened}},
		{Time: 2, Direction: "sent", Message: Message{Method: "textDocument/publishDiagnostics", Params: published}},
	}
}

// The conversation the model saw, with one tool result carrying the given text.
func conversation(text string) []string {
	body, _ := json.Marshal(map[string]any{"messages": []any{map[string]any{"role": "tool", "tool_call_id": "write", "content": text}}})
	return []string{string(body)}
}

// A current error in any open file must reach the model with its file and 1-based position.
func TestDiagnosticsMustReachTheModel(t *testing.T) {
	two := 2
	for _, variant := range []struct {
		name    string
		version *int
		text    string
		valid   bool
	}{
		{"reported-1-based", &two, "Wrote pricing.py\n<new-diagnostics>checkout.py:\n  ✘ [Line 5:12] Price cannot be returned as int</new-diagnostics>", true},
		{"unversioned-report", nil, "checkout.py [Line 5:12] Price cannot be returned as int", true},
		{"never-reported", &two, "Wrote pricing.py", false},
		{"reported-0-based", &two, "checkout.py [Line 4:11] Price cannot be returned as int", false},
		{"wrong-file", &two, "pricing.py [Line 5:12] Price cannot be returned as int", false},
	} {
		t.Run(variant.name, func(t *testing.T) {
			// Arrange
			config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
			events := publishedLog(t, config.Root, variant.version, "Price cannot be returned as int")
			// Act
			config.NotificationBatches = deliveredReports(events)
			err := checkDiagnosticsReachedModel(config, events, conversation(variant.text))
			// Assert
			if variant.valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "the model never saw the server's diagnostic for checkout.py at 5:12")
			}
		})
	}
}

// A report for an older version than the one last sent must not reach the model.
func TestDiagnosticsRejectStaleReports(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
	one := 1
	events := publishedLog(t, config.Root, &one, "Stale diagnostic must be ignored")
	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, conversation("checkout.py [Line 5:12] Stale diagnostic must be ignored"))
	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model")
}

// A server that publishes nothing requires nothing to be reported.
func TestDiagnosticsAllowNoReports(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
	// Act
	err := checkDiagnosticsReachedModel(config, nil, conversation("Wrote pricing.py"))
	// Assert
	require.NoError(t, err)
}

func documentChange(t *testing.T, root string, version int, at int64) Event {
	t.Helper()
	params, err := json.Marshal(map[string]any{"textDocument": map[string]any{"uri": URI(filepath.Join(root, "checkout.py")), "version": version}})
	require.NoError(t, err)
	return Event{Time: at, Direction: "received", Message: Message{Method: "textDocument/didChange", Params: params}}
}

func cleanReport(t *testing.T, root string, version int, at int64) Event {
	t.Helper()
	params, err := json.Marshal(map[string]any{"uri": URI(filepath.Join(root, "checkout.py")), "version": version, "diagnostics": []any{}})
	require.NoError(t, err)
	return Event{Time: at, Direction: "sent", Message: Message{Method: "textDocument/publishDiagnostics", Params: params}}
}

// An error fixed within a batch of edits is no longer required at the next model request.
func TestDiagnosticsAllowSupersededReportsBeforeModelRequest(t *testing.T) {
	for _, variant := range []string{"new document version", "new document version without a report", "clean report at the same version"} {
		t.Run(variant, func(t *testing.T) {
			// Arrange
			config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{5}}
			two := 2
			events := publishedLog(t, config.Root, &two, "Temporary error")
			if variant == "clean report at the same version" {
				events = append(events, cleanReport(t, config.Root, 2, 3))
			} else {
				events = append(events, documentChange(t, config.Root, 3, 3))
				if variant == "new document version" {
					events = append(events, cleanReport(t, config.Root, 3, 4))
				}
			}

			// Act
			config.NotificationBatches = deliveredReports(events)
			err := checkDiagnosticsReachedModel(config, events, conversation("Wrote checkout.py"))

			// Assert
			require.NoError(t, err)
		})
	}
}

// Fixing an error later cannot hide that it was omitted from an earlier model request.
func TestDiagnosticsRequireErrorsCurrentAtEarlierModelRequests(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 6}}
	two := 2
	events := publishedLog(t, config.Root, &two, "Missed error")
	events = append(events, documentChange(t, config.Root, 3, 4), cleanReport(t, config.Root, 3, 5))
	requests := append(conversation("Wrote pricing.py"), conversation("Wrote checkout.py")...)

	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, requests)

	// Assert
	require.ErrorContains(t, err, "Missed error")
}

// Diagnostics published after the final request cannot be required in that earlier request.
func TestDiagnosticsAllowReportsAfterFinalModelRequest(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{1}}
	two := 2
	events := publishedLog(t, config.Root, &two, "Late error")

	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, conversation("Wrote pricing.py"))

	// Assert
	require.NoError(t, err)
}

// A diagnostic that was current when shown may remain in conversation history after an edit.
func TestDiagnosticsPreservePreviouslyCurrentFeedbackInHistory(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 6}}
	two := 2
	events := publishedLog(t, config.Root, &two, "Current error")
	events = append(events, documentChange(t, config.Root, 3, 4))
	stale := publishedLog(t, config.Root, &two, "Current error")[1]
	stale.Time = 5
	events = append(events, stale)
	requests := append(conversation("checkout.py [Line 5:12] Current error"), conversation("checkout.py [Line 5:12] Current error\nWrote checkout.py")...)

	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, requests)

	// Assert
	require.NoError(t, err)
}

// A stale report first forwarded in a later request still fails the freshness check.
func TestDiagnosticsRejectDelayedStaleFeedback(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 4}}
	one := 1
	events := publishedLog(t, config.Root, &one, "Stale error")
	requests := append(conversation("Wrote checkout.py"), conversation("checkout.py [Line 5:12] Stale error")...)

	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, requests)

	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model")
}

// A queued client update makes an older report stale before the server consumes that update.
func TestDiagnosticsUseClientVersionsWhileServerIsBehind(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{5}}
	two := 2
	events := publishedLog(t, config.Root, &two, "Temporary error")
	events[1].Time = 4
	update := documentChange(t, config.Root, 3, 3)
	update.Direction = "client"
	config.DocumentUpdates = []Event{update}
	events = append(events, documentChange(t, config.Root, 3, 6))

	// Act
	config.NotificationBatches = deliveredReports(events)
	err := checkDiagnosticsReachedModel(config, events, conversation("Wrote checkout.py"))

	// Assert
	require.NoError(t, err)
}

func deliveredReports(events []Event) []NotificationBatch {
	var batches []NotificationBatch
	for _, event := range events {
		if event.Direction == "sent" && event.Message.Method == "textDocument/publishDiagnostics" {
			batches = append(batches, NotificationBatch{Time: event.Time, Notifications: []Message{event.Message}})
		}
	}
	return batches
}

// A report published between the last poll and model request waits for the next poll.
func TestDiagnosticsWaitForNotificationDelivery(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 6}}
	two := 2
	events := publishedLog(t, config.Root, &two, "Late analysis")
	config.NotificationBatches = []NotificationBatch{{Time: 4, Cursor: 1, Notifications: []Message{events[1].Message}}}
	requests := append(conversation("Wrote pricing.py"), conversation("checkout.py [Line 5:12] Late analysis")...)
	// Act
	err := checkDiagnosticsReachedModel(config, events, requests)
	// Assert
	require.NoError(t, err)
}

// Unrelated navigation cannot supply the location of a malformed diagnostic.
func TestDiagnosticsKeepMetadataTogether(t *testing.T) {
	for _, text := range []string{
		"Defined in checkout.py:5:12\npricing.py [Line 99:99] Missing cents extraction",
		"checkout.py:\npricing.py [Line 5:12] Missing cents extraction",
		"checkout.py [Line 15:120] Missing cents extraction",
		"checkout.py [Line 5:120] Missing cents extraction",
		"checkout.py:99:99 Missing cents extraction; pricing.py:5:12 Other issue",
		"checkout.py:99:99 Other issue; pricing.py:5:12 Missing cents extraction",
	} {
		t.Run(text, func(t *testing.T) {
			// Arrange
			config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
			events := publishedLog(t, config.Root, nil, "Missing cents extraction")
			config.NotificationBatches = deliveredReports(events)
			// Act
			err := checkDiagnosticsReachedModel(config, events, conversation(text))
			// Assert
			require.ErrorContains(t, err, "the model never saw the server's diagnostic")
		})
	}
}

// Repeating an unchanged issue in fresh feedback fails while retaining history passes.
func TestDiagnosticsRejectRepeatedFeedback(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		t.Run(fmt.Sprint(repeat), func(t *testing.T) {
			// Arrange
			config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 4}}
			events := publishedLog(t, config.Root, nil, "Unchanged issue")
			config.NotificationBatches = deliveredReports(events)
			text := "checkout.py [Line 5:12] Unchanged issue"
			next := text
			if repeat {
				next += "\n" + text
			}
			requests := append(conversation(text), conversation(next)...)
			// Act
			err := checkDiagnosticsReachedModel(config, events, requests)
			// Assert
			if repeat {
				require.ErrorContains(t, err, "unchanged diagnostic was appended again")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// Copying an unchanged issue to a different tool result also counts as repetition.
func TestDiagnosticsRejectRepeatedFeedbackUnderNewToolID(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 4}}
	events := publishedLog(t, config.Root, nil, "Unchanged issue")
	config.NotificationBatches = deliveredReports(events)
	text := "checkout.py [Line 5:12] Unchanged issue"
	first := conversation(text)[0]
	second := strings.ReplaceAll(first, `"write"`, `"next-write"`)
	// Act
	err := checkDiagnosticsReachedModel(config, events, []string{first, second})
	// Assert
	require.ErrorContains(t, err, "unchanged diagnostic was appended again")
}

// A cleared issue can become new again, but old history alone cannot report its recurrence.
func TestDiagnosticsRequireFreshFeedbackAfterClearing(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprint(fresh), func(t *testing.T) {
			// Arrange
			config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 5, 7}}
			events := publishedLog(t, config.Root, nil, "Recurring issue")
			again := events[1]
			again.Time = 6
			events = append(events, cleanReport(t, config.Root, 2, 4), again)
			config.NotificationBatches = deliveredReports(events)
			text := "checkout.py [Line 5:12] Recurring issue"
			last := text
			if fresh {
				last += "\n" + text
			}
			requests := append(conversation(text), conversation(text)...)
			requests = append(requests, conversation(last)...)
			// Act
			err := checkDiagnosticsReachedModel(config, events, requests)
			// Assert
			if fresh {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "the model never saw")
			}
		})
	}
}

package lsp_manager

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Failure traces show the versions and tool text in their client-observed order.
func TestDiagnosticTraceShowsDeliveryAndModelOrder(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 7}}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	stale := events[1]
	stale.Time = 5
	config.DocumentUpdates = []Event{events[0], documentChange(t, config.Root, 3, 4)}
	config.NotificationBatches = deliveredReports(append(events, stale))
	feedback := "checkout.py:\n[Line 5:12] " + ArgumentTypeDiagnostic
	requests := []string{
		diagnosticConversation(t, map[string]string{"write": feedback}),
		diagnosticConversation(t, map[string]string{"write": feedback, "repair": "Wrote checkout.py"}),
	}
	// Act
	trace := strings.Join(DiagnosticTrace(config, requests), "\n")
	// Assert
	require.Contains(t, trace, "Client textDocument/didChange: checkout.py version 2")
	require.Contains(t, trace, "checkout.py: version 2, last sent 2, current; 1 issues")
	require.Contains(t, trace, "checkout.py: version 2, last sent 3, stale; 1 issues")
	require.Contains(t, trace, "checkout.py at 5:12 (1-based)")
	require.Contains(t, trace, `Tool result "write": 1 new mention(s), excerpt "checkout.py:\n[Line 5:12]`)
	require.Equal(t, 1, strings.Count(trace, `Tool result "write"`), "retained history must not appear as newly forwarded text")
	require.Less(t, strings.Index(trace, "Poll #1 completed"), strings.Index(trace, "Model request #1"))
	require.Less(t, strings.Index(trace, "Model request #1"), strings.Index(trace, "last sent 3, stale"))
	require.Less(t, strings.Index(trace, "last sent 3, stale"), strings.Index(trace, "Model request #2"))
}

// Traces distinguish accepted unversioned clears from ignored stale clears.
func TestDiagnosticTraceDescribesClearReports(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir()}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	config.DocumentUpdates = []Event{events[0]}
	unversioned := cleanReport(t, config.Root, 2, 2)
	var params map[string]any
	require.NoError(t, json.Unmarshal(unversioned.Message.Params, &params))
	delete(params, "version")
	encoded, err := json.Marshal(params)
	require.NoError(t, err)
	unversioned.Message.Params = encoded
	config.NotificationBatches = deliveredReports([]Event{unversioned, cleanReport(t, config.Root, 1, 3)})
	// Act
	trace := strings.Join(DiagnosticTrace(config, nil), "\n")
	// Assert
	require.Contains(t, trace, "unversioned, last sent 2, current; empty report (clears earlier issues for this file)")
	require.Contains(t, trace, "version 1, last sent 2, stale; empty stale report (ignore; keep current issues)")
}

// Failure output is bounded and excludes prompts and unrelated tool output.
func TestDiagnosticTraceLimitsOutput(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{200}}
	two := 2
	message := strings.Repeat("x", 2000)
	events := publishedLog(t, config.Root, &two, message)
	config.DocumentUpdates = []Event{events[0]}
	for i := range 100 {
		config.NotificationBatches = append(config.NotificationBatches, NotificationBatch{Time: int64(i + 2), Cursor: i + 1, Notifications: []Message{events[1].Message}})
	}
	requests := []string{`{"messages":[{"role":"user","content":"private prompt"},{"role":"tool","tool_call_id":"bash","content":"unrelated command output"}]}`}
	// Act
	lines := DiagnosticTrace(config, requests)
	trace := strings.Join(lines, "\n")
	// Assert
	require.Len(t, lines, 120)
	require.Contains(t, lines[0], "diagnostic trace lines omitted")
	require.Contains(t, trace, "Model request #1")
	require.NotContains(t, trace, "private prompt")
	require.NotContains(t, trace, "unrelated command output")
	for _, line := range lines {
		require.Less(t, len(line), 600)
	}
}

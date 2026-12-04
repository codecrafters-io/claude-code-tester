package lsp_manager

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func diagnosticConversation(t *testing.T, results map[string]string) string {
	t.Helper()
	var messages []any
	for id, content := range results {
		messages = append(messages, map[string]string{"role": "tool", "tool_call_id": id, "content": content})
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	require.NoError(t, err)
	return string(body)
}

// Ordinary tool output can quote an earlier valid error without forwarding a stale diagnostic.
func TestDiagnosticsAllowQuotedErrorInLaterToolOutput(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 7}}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	stale := events[1]
	stale.Time = 5
	events = append(events, documentChange(t, config.Root, 3, 4), stale)
	config.NotificationBatches = deliveredReports(events)
	feedback := "checkout.py [Line 5:12] " + ArgumentTypeDiagnostic
	requests := []string{
		diagnosticConversation(t, map[string]string{"write": feedback}),
		diagnosticConversation(t, map[string]string{"write": feedback, "read": "# Fixed: " + ArgumentTypeDiagnostic + "\nreturn invoice_total(250, 2)[\"cents\"]\n"}),
	}
	// Act
	err := checkDiagnosticsReachedModel(config, events, requests)
	// Assert
	require.NoError(t, err)
}

// A valid report read earlier in one batch may remain on an earlier tool result after a later edit.
func TestDiagnosticsAllowCurrentFeedbackBeforeLaterEditInSameTurn(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{6}}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	stale := events[1]
	stale.Time = 4
	events = append(events, documentChange(t, config.Root, 3, 3), stale)
	config.NotificationBatches = deliveredReports(events)
	requests := []string{diagnosticConversation(t, map[string]string{"earlier-write": "checkout.py [Line 5:12] " + ArgumentTypeDiagnostic, "repair-write": "Wrote checkout.py"})}
	// Act
	err := checkDiagnosticsReachedModel(config, events, requests)
	// Assert
	require.NoError(t, err)
}

// Previously valid history does not permit a newly appended stale diagnostic on a later turn.
func TestDiagnosticsStillRejectNewStaleFeedbackAfterValidHistory(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3, 7}}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	stale := events[1]
	stale.Time = 5
	events = append(events, documentChange(t, config.Root, 3, 4), stale)
	config.NotificationBatches = deliveredReports(events)
	feedback := "checkout.py [Line 5:12] " + ArgumentTypeDiagnostic
	requests := []string{diagnosticConversation(t, map[string]string{"write": feedback}), diagnosticConversation(t, map[string]string{"write": feedback, "new-write": feedback})}
	// Act
	err := checkDiagnosticsReachedModel(config, events, requests)
	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model")
}

// A current issue in another file cannot excuse newly forwarded stale feedback.
func TestDiagnosticsRejectStaleIssueWithCurrentMessageInAnotherFile(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
	one, two := 1, 2
	events := publishedLog(t, config.Root, &one, ArgumentTypeDiagnostic)
	other := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	for i := range other {
		var params map[string]any
		require.NoError(t, json.Unmarshal(other[i].Message.Params, &params))
		if document, ok := params["textDocument"].(map[string]any); ok {
			document["uri"] = URI(filepath.Join(config.Root, "reports.py"))
		} else {
			params["uri"] = URI(filepath.Join(config.Root, "reports.py"))
		}
		encoded, err := json.Marshal(params)
		require.NoError(t, err)
		other[i].Message.Params = encoded
	}
	events = append(events, other...)
	config.NotificationBatches = deliveredReports(events)
	requests := conversation("checkout.py [Line 5:12] " + ArgumentTypeDiagnostic + "\nreports.py [Line 5:12] " + ArgumentTypeDiagnostic)
	// Act
	err := checkDiagnosticsReachedModel(config, events, requests)
	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model for checkout.py at 5:12")
	require.ErrorContains(t, err, "report version 1, last sent version 2")
}

// The stale-only marker still detects clients that forward messages without locations.
func TestDiagnosticsRejectUnformattedStaleProbe(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{3}}
	one := 1
	events := publishedLog(t, config.Root, &one, staleDiagnosticMessage)
	config.NotificationBatches = deliveredReports(events)
	// Act
	err := checkDiagnosticsReachedModel(config, events, conversation(staleDiagnosticMessage))
	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model")
}

// A report replaced within one poll was never valid feedback delivered to the client.
func TestDiagnosticsRejectStaleIssueSupersededWithinSamePoll(t *testing.T) {
	// Arrange
	config := Config{Root: t.TempDir(), ModelRequestTimes: []int64{6}}
	two := 2
	events := publishedLog(t, config.Root, &two, ArgumentTypeDiagnostic)
	stale := events[1]
	stale.Time = 4
	cleared := cleanReport(t, config.Root, 2, 2)
	events = append(events, cleared, documentChange(t, config.Root, 3, 3), stale)
	config.NotificationBatches = []NotificationBatch{
		{Time: 2, Notifications: []Message{events[1].Message, cleared.Message}},
		{Time: 4, Notifications: []Message{stale.Message}},
	}
	// Act
	err := checkDiagnosticsReachedModel(config, events, conversation("checkout.py [Line 5:12] "+ArgumentTypeDiagnostic))
	// Assert
	require.ErrorContains(t, err, "a stale diagnostic reached the model")
}

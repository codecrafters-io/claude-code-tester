package lsp_manager

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type diagnosticReport struct {
	URI         string `json:"uri"`
	Version     *int   `json:"version"`
	Diagnostics []struct {
		Range   Range  `json:"range"`
		Message string `json:"message"`
	} `json:"diagnostics"`
}

// conversationText is every string the model was sent, so a check can ask whether a
// diagnostic reached it, wherever the agent put it (a tool result, a system message).
func conversationText(requests []string) string {
	var parts []string
	var walk func(value any)
	walk = func(value any) {
		switch node := value.(type) {
		case string:
			parts = append(parts, node)
		case []any:
			for _, child := range node {
				walk(child)
			}
		case map[string]any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	for _, body := range requests {
		var decoded map[string]any
		if json.Unmarshal([]byte(body), &decoded) == nil {
			walk(decoded["messages"])
		}
	}
	return strings.Join(parts, "\n")
}

// checkDiagnosticsReachedModel checks the latest reports still current when each
// model request was sent. A batch of edits can fix an intermediate error before
// the next request; that superseded report must not become a grading requirement.
func checkDiagnosticsReachedModel(config Config, events []Event, requests []string) error {
	if len(config.ModelRequestTimes) != len(requests) {
		return fmt.Errorf("model request timestamps are missing for diagnostics checks")
	}
	events = append(slices.Clone(events), config.DocumentUpdates...)
	slices.SortStableFunc(events, func(a, b Event) int {
		if a.Time < b.Time {
			return -1
		}
		if a.Time > b.Time {
			return 1
		}
		return 0
	})
	versions := map[string]int{}
	reports := map[string]diagnosticReport{}
	stale := map[string]bool{}
	eventIndex := 0
	previousText := ""
	for requestIndex, body := range requests {
		for eventIndex < len(events) && events[eventIndex].Time <= config.ModelRequestTimes[requestIndex] {
			event := events[eventIndex]
			eventIndex++
			switch {
			case (event.Direction == "received" || event.Direction == "client") && (event.Message.Method == "textDocument/didOpen" || event.Message.Method == "textDocument/didChange"):
				var params struct {
					Document Document `json:"textDocument"`
				}
				if err := json.Unmarshal(event.Message.Params, &params); err != nil {
					return err
				}
				if params.Document.Version > versions[params.Document.URI] {
					versions[params.Document.URI] = params.Document.Version
					delete(reports, params.Document.URI)
				}
			case event.Direction == "sent" && event.Message.Method == "textDocument/publishDiagnostics":
				var report diagnosticReport
				if err := json.Unmarshal(event.Message.Params, &report); err != nil {
					return err
				}
				version, known := versions[report.URI]
				if report.Version != nil && known && *report.Version != version {
					for _, diagnostic := range report.Diagnostics {
						stale[diagnostic.Message] = true
					}
					continue
				}
				reports[report.URI] = report
			}
		}
		text := conversationText([]string{body})
		currentMessages := map[string]bool{}
		for uri, report := range reports {
			for _, diagnostic := range report.Diagnostics {
				currentMessages[diagnostic.Message] = true
				file := relativeFile(config.Root, uri)
				position := onePosition(diagnostic.Range.Start)
				if !strings.Contains(text, diagnostic.Message) || !strings.Contains(text, file) || !strings.Contains(text, position) {
					return fmt.Errorf("the model never saw the server's diagnostic for %s at %s (1-based): %q; read queued notifications before each model request and append new diagnostics to the latest tool result", file, position, diagnostic.Message)
				}
			}
		}
		for message := range stale {
			// A previously reported issue remains in conversation history even
			// after its document changes. Only newly introduced stale feedback fails.
			if strings.Contains(text, message) && !strings.Contains(previousText, message) && !currentMessages[message] {
				return fmt.Errorf("a stale diagnostic reached the model (%q); ignore reports for an older version than the one you last sent", message)
			}
		}
		previousText = text
	}
	return nil
}

package lsp_manager

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// This message is emitted only in deliberately stale reports, so it cannot
// overlap the fixture's real type errors.
const staleDiagnosticMessage = "Stale diagnostic must be ignored"

// NotificationBatch records what a notifications call returned, rather than what
// the asynchronous server had published by the time a model request arrived.
type NotificationBatch struct {
	Time          int64     `json:"-"`
	Cursor        int       `json:"cursor"`
	Notifications []Message `json:"notifications"`
}

type diagnosticReport struct {
	URI         string `json:"uri"`
	Version     *int   `json:"version"`
	Diagnostics []struct {
		Range   Range  `json:"range"`
		Message string `json:"message"`
	} `json:"diagnostics"`
}

type diagnosticIssue struct {
	File     string
	Position Position
	Message  string
}

// Match a diagnostic's message to its preceding position and file, or file
// section. Navigation elsewhere cannot supply missing diagnostic metadata.
func diagnosticOccurrences(text string, issue diagnosticIssue) int {
	section, count := "", 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.ReplaceAll(strings.ReplaceAll(line, "<new-diagnostics>", ""), "</new-diagnostics>", "")
		if header := displayedHeader.FindStringSubmatch(strings.Trim(line, " \t#*`")); header != nil {
			section = header[1]
		}
		remaining := line
		for issue.Message != "" {
			index := strings.Index(remaining, issue.Message)
			if index < 0 {
				break
			}
			prefix := remaining[:index]
			if section != "" {
				prefix = section + ":\n" + prefix
			}
			locations := displayedLocations(prefix)
			if len(locations) > 0 && locations[len(locations)-1] == (displayedLocation{issue.File, issue.Position.Line + 1, issue.Position.Character + 1}) {
				count++
			}
			remaining = remaining[index+len(issue.Message):]
		}
	}
	return count
}

// Each tool result keeps its own identity across requests, so retained history is
// different from appending the same issue again to a new tool result.
func diagnosticToolResults(body string) map[string]string {
	var request struct {
		Messages []struct {
			Role    string          `json:"role"`
			ID      string          `json:"tool_call_id"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	results := map[string]string{}
	if json.Unmarshal([]byte(body), &request) != nil {
		return results
	}
	for _, message := range request.Messages {
		if message.Role != "tool" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var blocks []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(message.Content, &blocks) != nil {
				continue
			}
			for _, block := range blocks {
				text += block.Text + "\n"
			}
		}
		results[message.ID] = text
	}
	return results
}

func reportIssues(root string, report diagnosticReport) []diagnosticIssue {
	var issues []diagnosticIssue
	for _, diagnostic := range report.Diagnostics {
		issues = append(issues, diagnosticIssue{File: relativeFile(root, report.URI), Position: diagnostic.Range.Start, Message: diagnostic.Message})
	}
	return issues
}

func checkDiagnosticsReachedModel(config Config, events []Event, requests []string) error {
	if len(config.ModelRequestTimes) != len(requests) {
		return fmt.Errorf("model request timestamps are missing for diagnostics checks")
	}
	// Document versions are observed at the client boundary. Only notifications
	// returned by a completed poll create a feedback obligation.
	var timeline []Event
	for _, event := range append(slices.Clone(events), config.DocumentUpdates...) {
		if (event.Direction == "received" || event.Direction == "client") && (event.Message.Method == "textDocument/didOpen" || event.Message.Method == "textDocument/didChange") {
			timeline = append(timeline, event)
		}
	}
	for _, batch := range config.NotificationBatches {
		encoded, _ := json.Marshal(batch.Notifications)
		timeline = append(timeline, Event{Time: batch.Time, Direction: "delivered", Message: Message{Params: encoded}})
	}

	slices.SortStableFunc(timeline, func(a, b Event) int {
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
	stale := map[diagnosticIssue]struct{ reported, sent int }{}
	shown := map[diagnosticIssue]bool{}
	previousResults := map[string]string{}
	eventIndex := 0
	for requestIndex, body := range requests {
		// A client may attach diagnostics after each tool call. A later edit in
		// the same turn must not retroactively invalidate feedback already read.
		validThisTurn := map[diagnosticIssue]bool{}
		for eventIndex < len(timeline) && timeline[eventIndex].Time <= config.ModelRequestTimes[requestIndex] {
			event := timeline[eventIndex]
			eventIndex++
			if event.Direction != "delivered" {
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
				continue
			}
			var notifications []Message
			if err := json.Unmarshal(event.Message.Params, &notifications); err != nil {
				return err
			}
			latest := map[string]diagnosticReport{}
			for _, notification := range notifications {
				if notification.Method != "textDocument/publishDiagnostics" {
					continue
				}
				var report diagnosticReport
				if err := json.Unmarshal(notification.Params, &report); err != nil {
					return err
				}
				version, known := versions[report.URI]
				if report.Version != nil && known && *report.Version != version {
					for _, issue := range reportIssues(config.Root, report) {
						stale[issue] = struct{ reported, sent int }{*report.Version, version}
					}
					continue
				}
				latest[report.URI] = report
			}
			// Collapse replacements within one poll, but preserve clears observed
			// in earlier polls even when no model request occurred between them.
			for uri, report := range latest {
				reports[uri] = report
				issues := reportIssues(config.Root, report)
				for _, issue := range issues {
					validThisTurn[issue] = true
				}
				for issue := range shown {
					if issue.File == relativeFile(config.Root, uri) && !slices.Contains(issues, issue) {
						delete(shown, issue)
					}
				}
			}
		}
		current := map[diagnosticIssue]bool{}
		for _, report := range reports {
			for _, issue := range reportIssues(config.Root, report) {
				current[issue] = true
			}
		}

		results := diagnosticToolResults(body)
		for issue, version := range stale {
			if current[issue] || validThisTurn[issue] {
				continue
			}
			for id, text := range results {
				added := diagnosticOccurrences(text, issue) > diagnosticOccurrences(previousResults[id], issue)
				// The stale-only fixture marker also catches clients that drop
				// diagnostic locations entirely. Ordinary error text needs its
				// file and position so a Read or Bash quote is not misclassified.
				if issue.Message == staleDiagnosticMessage {
					added = strings.Count(text, issue.Message) > strings.Count(previousResults[id], issue.Message)
				}
				if added {
					return fmt.Errorf("a stale diagnostic reached the model for %s at %s (1-based; report version %d, last sent version %d): %q; ignore reports for an older version than the one you last sent", issue.File, onePosition(issue.Position), version.reported, version.sent, issue.Message)
				}
			}
		}
		for issue := range current {
			added, total := 0, 0
			for id, text := range results {
				count := diagnosticOccurrences(text, issue)
				total += count
				added += max(0, count-diagnosticOccurrences(previousResults[id], issue))
			}
			if added > 1 || shown[issue] && added > 0 {
				return fmt.Errorf("an unchanged diagnostic was appended again for %s at %s: %q; retain history without repeating unchanged issues in new feedback", issue.File, onePosition(issue.Position), issue.Message)
			}
			if total == 0 || !shown[issue] && added == 0 {
				return fmt.Errorf("the model never saw the server's diagnostic for %s at %s (1-based): %q; read queued notifications before each model request and append new diagnostics to the latest tool result", issue.File, onePosition(issue.Position), issue.Message)
			}
			shown[issue] = true
		}
		previousResults = results
	}
	return nil
}

package lsp_manager

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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

var diagnosticInlineFile = regexp.MustCompile(`[[:alnum:]_./-]+\.py`)
var diagnosticPosition = regexp.MustCompile(`(?:^|[^0-9:+-])([0-9]+):([0-9]+)(?:[^0-9:]|$)`)
var diagnosticFileHeader = regexp.MustCompile("^\\s*(?:[-*#]+\\s*)?`?([[:alnum:]_./-]+\\.py)`?\\s*:?\\s*$")

// Match a diagnostic's message to its preceding position and file, or file
// section. Navigation elsewhere cannot supply missing diagnostic metadata.
func diagnosticOccurrences(text string, issue diagnosticIssue) int {
	section, count := "", 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.ReplaceAll(strings.ReplaceAll(line, "<new-diagnostics>", ""), "</new-diagnostics>", "")
		if header := diagnosticFileHeader.FindStringSubmatch(line); header != nil {
			section = header[1]
		}
		remaining := line
		for issue.Message != "" {
			index := strings.Index(remaining, issue.Message)
			if index < 0 {
				break
			}
			prefix := remaining[:index]
			file := section
			if files := diagnosticInlineFile.FindAllString(prefix, -1); len(files) > 0 {
				file = files[len(files)-1]
			}
			positions := diagnosticPosition.FindAllStringSubmatch(prefix, -1)
			if file == issue.File && len(positions) > 0 {
				position := positions[len(positions)-1]
				lineNumber, _ := strconv.Atoi(position[1])
				character, _ := strconv.Atoi(position[2])
				if lineNumber == issue.Position.Line+1 && character == issue.Position.Character+1 {
					count++
				}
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
		for _, notification := range batch.Notifications {
			if notification.Method == "textDocument/publishDiagnostics" {
				timeline = append(timeline, Event{Time: batch.Time, Direction: "delivered", Message: notification})
			}
		}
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
	stale := map[string]bool{}
	shown := map[diagnosticIssue]bool{}
	previousResults := map[string]string{}
	eventIndex := 0
	for requestIndex, body := range requests {
		reported := map[string]bool{}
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
			reported[report.URI] = true
		}
		current := map[diagnosticIssue]bool{}
		currentMessages := map[string]bool{}
		for _, report := range reports {
			for _, issue := range reportIssues(config.Root, report) {
				current[issue] = true
				currentMessages[issue.Message] = true
			}
		}
		for issue := range shown {
			// A clean/current replacement clears earlier issues; merely advancing a
			// document version does not make unchanged feedback new again.
			uri := URI(filepath.Join(config.Root, issue.File))
			if _, ok := reports[uri]; ok && reported[uri] && !current[issue] {
				delete(shown, issue)
			}
		}
		results := diagnosticToolResults(body)
		for message := range stale {
			if currentMessages[message] {
				continue
			}
			for id, text := range results {
				if strings.Count(text, message) > strings.Count(previousResults[id], message) {
					return fmt.Errorf("a stale diagnostic reached the model (%q); ignore reports for an older version than the one you last sent", message)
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

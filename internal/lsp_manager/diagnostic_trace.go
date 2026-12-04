package lsp_manager

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// DiagnosticTrace describes client-visible diagnostic traffic on a failed run.
// It omits prompts, full tool results, and unchanged conversation history.
func DiagnosticTrace(config Config, requests []string) []string {
	type entry struct {
		time  int64
		kind  string
		index int
	}
	var timeline []entry
	messages := map[string]bool{}
	for i, event := range config.DocumentUpdates {
		timeline = append(timeline, entry{event.Time, "document", i})
	}
	for i, batch := range config.NotificationBatches {
		timeline = append(timeline, entry{batch.Time, "poll", i})
		for _, notification := range batch.Notifications {
			var report diagnosticReport
			if notification.Method == "textDocument/publishDiagnostics" && json.Unmarshal(notification.Params, &report) == nil {
				for _, issue := range report.Diagnostics {
					if issue.Message != "" {
						messages[issue.Message] = true
					}
				}
			}
		}
	}
	for i, at := range config.ModelRequestTimes {
		if i < len(requests) {
			timeline = append(timeline, entry{at, "model", i})
		}
	}
	slices.SortStableFunc(timeline, func(a, b entry) int {
		if a.time < b.time {
			return -1
		}
		if a.time > b.time {
			return 1
		}
		return 0
	})
	var diagnosticMessages []string
	for message := range messages {
		diagnosticMessages = append(diagnosticMessages, message)
	}
	slices.Sort(diagnosticMessages)
	versions := map[string]int{}
	previous := map[string]string{}
	var lines []string
	for _, item := range timeline {
		prefix := fmt.Sprintf("+%.3fms ", float64(item.time-timeline[0].time)/1e6)
		switch item.kind {
		case "document":
			event := config.DocumentUpdates[item.index]
			var params struct {
				Document Document `json:"textDocument"`
			}
			if json.Unmarshal(event.Message.Params, &params) != nil {
				continue
			}
			versions[params.Document.URI] = max(versions[params.Document.URI], params.Document.Version)
			lines = append(lines, fmt.Sprintf("%sClient %s: %s version %d", prefix, event.Message.Method, relativeFile(config.Root, params.Document.URI), params.Document.Version))
		case "poll":
			batch := config.NotificationBatches[item.index]
			lines = append(lines, fmt.Sprintf("%sPoll #%d completed: cursor %d", prefix, item.index+1, batch.Cursor))
			for _, notification := range batch.Notifications {
				var report diagnosticReport
				if notification.Method != "textDocument/publishDiagnostics" || json.Unmarshal(notification.Params, &report) != nil {
					continue
				}
				version, status := "unversioned", "current"
				last, known := versions[report.URI]
				if !known {
					status = "client version unknown"
				}
				if report.Version != nil {
					version = fmt.Sprintf("version %d", *report.Version)
					if known && *report.Version != last {
						status = "stale"
					}
				}
				details := fmt.Sprintf("%d issues", len(report.Diagnostics))
				if len(report.Diagnostics) == 0 {
					details = "empty report (clears earlier issues for this file)"
					if status == "stale" {
						details = "empty stale report (ignore; keep current issues)"
					}
				}
				lines = append(lines, fmt.Sprintf("  %s: %s, last sent %d, %s; %s", relativeFile(config.Root, report.URI), version, last, status, details))
				for _, issue := range reportIssues(config.Root, report) {
					lines = append(lines, fmt.Sprintf("    %s at %s (1-based): %q", issue.File, onePosition(issue.Position), diagnosticExcerpt(issue.Message, 0, len(issue.Message))))
				}
			}
		case "model":
			results := diagnosticToolResults(requests[item.index])
			lines = append(lines, fmt.Sprintf("%sModel request #%d: %d tool results (unchanged history omitted)", prefix, item.index+1, len(results)))
			var ids []string
			for id := range results {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			for _, id := range ids {
				for _, message := range diagnosticMessages {
					count, before := strings.Count(results[id], message), strings.Count(previous[id], message)
					if count <= before {
						continue
					}
					// Label this as text, since source code and command output
					// can quote an error without forwarding a diagnostic.
					at := strings.LastIndex(results[id], message)
					lines = append(lines, fmt.Sprintf("  Tool result %q: %d new mention(s), excerpt %q", diagnosticExcerpt(id, 0, len(id)), count-before, diagnosticExcerpt(results[id], at, len(message))))
				}
			}
			previous = results
		}
	}
	if len(config.ModelRequestTimes) != len(requests) {
		lines = append(lines, fmt.Sprintf("Model request timing incomplete: %d timestamps for %d requests", len(config.ModelRequestTimes), len(requests)))
	}
	if len(lines) > 120 {
		lines = append([]string{fmt.Sprintf("Earlier %d diagnostic trace lines omitted; showing the last 119", len(lines)-119)}, lines[len(lines)-119:]...)
	}
	return lines
}

func diagnosticExcerpt(text string, at, length int) string {
	start, end := max(0, at-80), min(len(text), at+min(length, 240)+80)
	excerpt := strings.ToValidUTF8(text[start:end], "?")
	if start > 0 {
		excerpt = "..." + excerpt
	}
	if end < len(text) {
		excerpt += "..."
	}
	return excerpt
}

package string_assertion

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/codecrafters-io/claude-code-tester/proxy_server"
	"github.com/codecrafters-io/tester-utils/logger"
)

// ModelResponseAssertion grades response handling against the real model reply,
// allowing the model's wording to vary without allowing the program to alter it.
type ModelResponseAssertion struct {
	Recorder interface {
		ModelResponses() []proxy_server.ModelResponse
	}
	PromptMarker string
}

func (a ModelResponseAssertion) Run(actual string, logger *logger.Logger) error {
	var lastError error
	for _, response := range a.Recorder.ModelResponses() {
		if !strings.Contains(response.RequestBody, a.PromptMarker) {
			continue
		}
		text, tools, err := modelResponseText(response)
		if err != nil {
			lastError = err
			continue
		}
		if tools || strings.TrimSpace(text) == "" {
			continue
		}
		expected := strings.TrimRightFunc(text, unicode.IsSpace)
		matches := actual == expected
		if !matches && response.Endpoint == "/api/v1/messages" {
			// Direct API clients may print all text blocks; Claude Code prints the last one.
			response.Endpoint = ""
			combined, called, err := modelResponseText(response)
			matches = err == nil && !called && actual == strings.TrimRightFunc(combined, unicode.IsSpace)
		}
		if matches {
			logger.Successf("Printed the LLM's text response")
			return nil
		}
		lastError = fmt.Errorf("Expected stdout to match the LLM's text response %q, got %q", expected, actual)
	}
	if lastError != nil {
		return lastError
	}
	return fmt.Errorf("Expected a completed text response from the LLM for this prompt")
}

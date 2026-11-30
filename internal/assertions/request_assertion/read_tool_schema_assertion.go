package request_assertion

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/codecrafters-io/tester-utils/logger"
)

// ReadToolSchemaAssertion checks the advertised tool rather than asking the
// model to describe it. Tool and path names can vary between implementations.
type ReadToolSchemaAssertion struct{}

type readToolSchema struct {
	Type       string                     `json:"type"`
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

type readToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  readToolSchema `json:"parameters"`
	InputSchema readToolSchema `json:"input_schema"`
}

func (a ReadToolSchemaAssertion) Run(requestBodies []string, logger *logger.Logger) error {
	if len(requestBodies) == 0 {
		return fmt.Errorf("Expected a request advertising the Read tool, but no requests reached the LLM")
	}

	for requestIndex, body := range requestBodies {
		if _, err := ReadToolName(body); err != nil {
			return fmt.Errorf("LLM request %d: %w", requestIndex+1, err)
		}
	}

	logger.Successf("Read tool schema is valid")
	return nil
}

// ReadToolName returns the advertised name after validating its Read schema.
func ReadToolName(body string) (string, error) {
	var request struct {
		Tools []struct {
			Type string `json:"type"`
			readToolDefinition
			Function *readToolDefinition `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		return "", fmt.Errorf("Expected a JSON request with a Read tool schema: %w", err)
	}

	var descriptiveTools []readToolDefinition
	for _, tool := range request.Tools {
		definition := tool.readToolDefinition
		schema := definition.Parameters
		if tool.Type == "function" {
			// Chat Completions nests the definition; Responses uses flat fields.
			if tool.Function != nil {
				definition = *tool.Function
				schema = definition.Parameters
			}
		} else if tool.Type == "" || tool.Type == "custom" {
			// Anthropic Messages uses input_schema instead of parameters.
			schema = definition.InputSchema
		} else {
			continue
		}

		name := normalizeReadToolField(definition.Name)
		description := strings.ToLower(definition.Description)
		definition.Parameters = schema
		// Other tools often mention Read in their usage guidance. Prefer the
		// explicit Read name before considering descriptions of custom tools.
		if name == "read" || name == "readfile" {
			return validateReadToolDefinition(definition)
		}
		if strings.Contains(description, "read") && strings.Contains(description, "file") {
			descriptiveTools = append(descriptiveTools, definition)
		}
	}

	var firstSchemaError error
	for _, definition := range descriptiveTools {
		name, err := validateReadToolDefinition(definition)
		if err == nil {
			return name, nil
		}
		if firstSchemaError == nil {
			firstSchemaError = err
		}
	}
	if firstSchemaError != nil {
		return "", firstSchemaError
	}

	return "", fmt.Errorf("Expected tools to include a Read function with a description and a required string file path parameter")
}

func validateReadToolDefinition(definition readToolDefinition) (string, error) {
	if strings.TrimSpace(definition.Name) == "" || strings.TrimSpace(definition.Description) == "" {
		return "", fmt.Errorf("Expected the Read tool to have a non-empty name and description")
	}
	schema := definition.Parameters
	if schema.Type != "object" {
		return "", fmt.Errorf("Expected the Read tool's parameter schema to have type object")
	}
	for propertyName, rawProperty := range schema.Properties {
		switch normalizeReadToolField(propertyName) {
		case "path", "filepath", "filename":
			var property struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(rawProperty, &property) == nil && property.Type == "string" && slices.Contains(schema.Required, propertyName) {
				return definition.Name, nil
			}
		}
	}
	return "", fmt.Errorf("Expected the Read tool schema to require a string file path parameter (for example, file_path or path)")
}

func normalizeReadToolField(value string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(value))
}

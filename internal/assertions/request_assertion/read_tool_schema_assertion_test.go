package request_assertion

import (
	"strconv"
	"strings"
	"testing"

	"github.com/codecrafters-io/tester-utils/logger"
	"github.com/stretchr/testify/require"
)

const validReadToolRequest = `{"tools":[{"type":"function","function":{"name":"Read","description":"Read and return the contents of a file","parameters":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}}]}`

// Valid schemas are accepted across the supported tool names and API formats.
func TestReadToolSchemaAssertionAcceptsValidSchemas(t *testing.T) {
	// Arrange
	cases := map[string]string{
		"chat completions":                     validReadToolRequest,
		"reference solution":                   strings.ReplaceAll(strings.ReplaceAll(validReadToolRequest, `"Read"`, `"read"`), "file_path", "path"),
		"snake case tool name":                 strings.ReplaceAll(validReadToolRequest, `"Read"`, `"read_file"`),
		"camel case tool name and path":        strings.ReplaceAll(strings.ReplaceAll(validReadToolRequest, `"Read"`, `"ReadFile"`), "file_path", "filePath"),
		"custom name with descriptive purpose": strings.ReplaceAll(validReadToolRequest, `"Read"`, `"load_source"`),
		"responses":                            `{"tools":[{"type":"function","name":"Read","description":"Read a file","parameters":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}]}`,
		"anthropic messages":                   `{"tools":[{"name":"Read","description":"Read a file","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}]}`,
		"additional tools":                     strings.Replace(validReadToolRequest, `"tools":[`, `"tools":[{"type":"function","function":{"name":"Write","description":"Write a file","parameters":{"type":"object","properties":{"content":{"type":["string","null"]}}}}},`, 1),
		"additional properties":                strings.Replace(validReadToolRequest, `"properties":{`, `"properties":{"offset":{"type":"integer"},`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			err := (ReadToolSchemaAssertion{}).Run([]string{body}, logger.GetQuietLogger(""))

			// Assert
			require.NoError(t, err)
		})
	}
}

// An invalid Read schema fails with a message identifying the missing contract.
func TestReadToolSchemaAssertionRejectsInvalidSchemas(t *testing.T) {
	// Arrange
	cases := map[string]struct {
		body string
		want string
	}{
		"malformed JSON":            {`{`, "JSON request"},
		"missing tools":             {`{"messages":[{"role":"user","content":"Read file_path string required"}]}`, "include a Read function"},
		"empty tools":               {`{"tools":[]}`, "include a Read function"},
		"schema in prompt only":     {`{"messages":[{"role":"user","content":` + strconv.Quote(validReadToolRequest) + `}]}`, "include a Read function"},
		"wrong tool kind":           {strings.Replace(validReadToolRequest, `"type":"function"`, `"type":"other"`, 1), "include a Read function"},
		"missing function name":     {strings.Replace(validReadToolRequest, `"name":"Read",`, "", 1), "non-empty name"},
		"unrelated function":        {strings.ReplaceAll(strings.ReplaceAll(validReadToolRequest, `"Read"`, `"Delete"`), "Read and return the contents", "Delete"), "include a Read function"},
		"missing description":       {strings.Replace(validReadToolRequest, `"description":"Read and return the contents of a file",`, "", 1), "non-empty name and description"},
		"blank description":         {strings.Replace(validReadToolRequest, "Read and return the contents of a file", "  ", 1), "non-empty name and description"},
		"missing schema":            {`{"tools":[{"type":"function","function":{"name":"Read","description":"Read a file"}}]}`, "type object"},
		"wrong schema type":         {strings.Replace(validReadToolRequest, `"type":"object"`, `"type":"array"`, 1), "type object"},
		"missing path property":     {strings.Replace(validReadToolRequest, `"properties":{"file_path":{"type":"string"}}`, `"properties":{}`, 1), "require a string file path"},
		"wrong path type":           {strings.Replace(validReadToolRequest, `"type":"string"`, `"type":"number"`, 1), "require a string file path"},
		"optional path":             {strings.Replace(validReadToolRequest, `"required":["file_path"]`, `"required":[]`, 1), "require a string file path"},
		"required field mismatch":   {strings.Replace(validReadToolRequest, `"required":["file_path"]`, `"required":["path"]`, 1), "require a string file path"},
		"unrelated required string": {strings.ReplaceAll(validReadToolRequest, "file_path", "command"), "require a string file path"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			err := (ReadToolSchemaAssertion{}).Run([]string{tc.body}, logger.GetQuietLogger(""))

			// Assert
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// Printing an answer without contacting the model cannot satisfy the stage.
func TestReadToolSchemaAssertionRejectsNoRequests(t *testing.T) {
	// Arrange
	assertion := ReadToolSchemaAssertion{}

	// Act
	err := assertion.Run(nil, logger.GetQuietLogger(""))

	// Assert
	require.ErrorContains(t, err, "no requests reached the LLM")
}

// A valid later request cannot hide a request that omitted the Read schema.
func TestReadToolSchemaAssertionChecksEveryRequest(t *testing.T) {
	// Arrange
	requests := []string{validReadToolRequest, `{"tools":[]}`}

	// Act
	err := (ReadToolSchemaAssertion{}).Run(requests, logger.GetQuietLogger(""))

	// Assert
	require.ErrorContains(t, err, "LLM request 2")
}

// A tool mentioning Read in its description must not hide the actual Read tool.
func TestReadToolNamePrefersExplicitReadTool(t *testing.T) {
	// Arrange
	for _, name := range []string{"Read", "read_file", "ReadFile"} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(validReadToolRequest, `"tools":[`, `"tools":[{"type":"function","function":{"name":"Agent","description":"Use Read to read files","parameters":{"type":"object","properties":{"prompt":{"type":"string"}},"required":["prompt"]}}},{"type":"function","function":{"name":"Edit","description":"Read the file before editing","parameters":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}},`, 1)
			body = strings.Replace(body, `"name":"Read"`, `"name":"`+name+`"`, 1)

			// Act
			actual, err := ReadToolName(body)

			// Assert
			require.NoError(t, err)
			require.Equal(t, name, actual)
		})
	}
}

// A renamed Read tool is found after unrelated tools with Read-related descriptions.
func TestReadToolNameSkipsUnrelatedDescriptiveMatches(t *testing.T) {
	// Arrange
	body := strings.Replace(validReadToolRequest, `"tools":[`, `"tools":[{"type":"function","function":{"name":"Bash","description":"Prefer Read to read files","parameters":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}},`, 1)
	body = strings.Replace(body, `"name":"Read"`, `"name":"load_source"`, 1)

	// Act
	name, err := ReadToolName(body)

	// Assert
	require.NoError(t, err)
	require.Equal(t, "load_source", name)
}

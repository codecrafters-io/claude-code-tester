package internal

import (
	"encoding/json"
	"fmt"

	"github.com/codecrafters-io/claude-code-tester/internal/lsp_manager"
	"github.com/codecrafters-io/claude-code-tester/proxy_server"
)

// Give the live model the current lookup position without changing its replies,
// the agent's tool calls, or the server responses that the grader validates.
func lspDefinitionGuidance(root string) proxy_server.RequestTransform {
	return func(endpoint string, body []byte) ([]byte, error) {
		if endpoint != "/api/v1/chat/completions" {
			return body, nil
		}
		var request map[string]json.RawMessage
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		var messages []json.RawMessage
		if err := json.Unmarshal(request["messages"], &messages); err != nil {
			return nil, err
		}
		if len(messages) == 0 {
			return body, nil
		}
		position, found, err := lsp_manager.PricingDefinition(root)
		if err != nil {
			return nil, err
		}
		if !found {
			return body, nil
		}
		context := fmt.Sprintf("Current project context: pricing.total is defined in pricing.py at line %d, character %d (1-based). For findReferences on pricing.total, use this current position. After a Write to pricing.py, wait for its tool result and the next request's updated context before choosing a new findReferences position. Follow the user's requested sequence of edits, lookups, and tests.", position.Start.Line+1, position.Start.Character+1)
		guidance, _ := json.Marshal(map[string]string{"role": "system", "content": context})
		messages = append([]json.RawMessage{guidance}, messages...)
		request["messages"], err = json.Marshal(messages)
		if err != nil {
			return nil, err
		}
		return json.Marshal(request)
	}
}

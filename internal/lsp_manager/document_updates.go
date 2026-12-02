package lsp_manager

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Check saved text when the client sends it, before a later successful Write can
// change the disk while the asynchronous language server processes this update.
func CheckSavedDocument(root string, message Message) error {
	if message.Method != "textDocument/didOpen" && message.Method != "textDocument/didChange" {
		return nil
	}
	var params struct {
		Document Document `json:"textDocument"`
		Changes  []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
	}
	if err := json.Unmarshal(message.Params, &params); err != nil {
		return err
	}
	path, err := Path(params.Document.URI)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("document outside project: %s", params.Document.URI)
	}
	text := params.Document.Text
	if message.Method == "textDocument/didChange" {
		if len(params.Changes) != 1 {
			return fmt.Errorf("didChange requires one full-text change")
		}
		text = params.Changes[0].Text
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != text {
		return fmt.Errorf("%s text differs from the saved contents of %s", message.Method, relative)
	}
	return nil
}

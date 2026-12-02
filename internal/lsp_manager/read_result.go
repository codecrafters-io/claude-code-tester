package lsp_manager

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var readLineNumber = regexp.MustCompile(`^\s*([0-9]+)(?:: ?|\| ?|\t|\x{2192})(.*)$`)

// Read may include a header, line numbers, or a JSON envelope while preserving
// every source line. Missing, reordered, or modified lines still fail.
func readContainsSource(result, source string) bool {
	want := strings.Split(strings.TrimSuffix(strings.ReplaceAll(source, "\r\n", "\n"), "\n"), "\n")
	lines := strings.Split(strings.ReplaceAll(result, "\r\n", "\n"), "\n")
	for start := 0; start+len(want) <= len(lines); start++ {
		matched := true
		for index, text := range want {
			actual := lines[start+index]
			if actual == text {
				continue
			}
			numbered := readLineNumber.FindStringSubmatch(actual)
			if numbered == nil {
				matched = false
				break
			}
			number, _ := strconv.Atoi(numbered[1])
			if number != index+1 || numbered[2] != text {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	var decoded any
	if json.Unmarshal([]byte(result), &decoded) == nil {
		var contains func(any) bool
		contains = func(value any) bool {
			switch node := value.(type) {
			case string:
				return node != result && readContainsSource(node, source)
			case map[string]any:
				for _, child := range node {
					if contains(child) {
						return true
					}
				}
			case []any:
				for _, child := range node {
					if contains(child) {
						return true
					}
				}
			}
			return false
		}
		return contains(decoded)
	}
	return false
}

package lsp_manager

import (
	"regexp"
	"strconv"
	"strings"
)

type displayedLocation struct {
	File            string
	Line, Character int
}

var displayedFile = regexp.MustCompile(`[[:alnum:]_./%-]+\.py`)
var displayedHeader = regexp.MustCompile("^\\s*(?:[-*#]+\\s*)?[`*]*([[:alnum:]_./%-]+\\.py)[`*]*\\s*(?::|$)")
var displayedPosition = regexp.MustCompile(`(?i)([0-9]+):([0-9]+)|\bline\s+([0-9]+)\s*[,;]?\s*(?:character|column)\s+([0-9]+)\b`)
var diagnosticBlock = regexp.MustCompile(`(?s)<new-diagnostics>.*?(?:</new-diagnostics>|$)`)
var emptyLocations = regexp.MustCompile(`(?i)\b(?:no|zero|0)\s+(?:references?|locations?|results?|definitions?|matches)\b|\bempty\s+(?:references?|results?|list|array)\b`)

// Keep each coordinate attached to its inline file or enclosing file section.
// A section heading may also contain its first location.
func displayedLocations(content string) []displayedLocation {
	content = diagnosticBlock.ReplaceAllString(content, "")
	var locations []displayedLocation
	section := ""
	for _, line := range strings.Split(content, "\n") {
		if header := displayedHeader.FindStringSubmatch(strings.Trim(line, " \t#*`")); header != nil {
			section = header[1]
		}
		files := displayedFile.FindAllStringIndex(line, -1)
		for _, match := range displayedPosition.FindAllStringSubmatchIndex(line, -1) {
			start, end := match[0], match[1]
			if start > 0 && strings.ContainsRune("0123456789+-", rune(line[start-1])) || end < len(line) && (line[end] == ':' || line[end] >= '0' && line[end] <= '9') {
				continue
			}
			file := section
			for _, found := range files {
				if found[1] <= start {
					file = line[found[0]:found[1]]
				}
			}
			if file == "" && len(files) == 1 {
				file = line[files[0][0]:files[0][1]]
			}
			if file == "" {
				continue
			}
			lineStart, lineEnd, charStart, charEnd := match[2], match[3], match[4], match[5]
			if lineStart < 0 {
				lineStart, lineEnd, charStart, charEnd = match[6], match[7], match[8], match[9]
			}
			lineNumber, _ := strconv.Atoi(line[lineStart:lineEnd])
			character, _ := strconv.Atoi(line[charStart:charEnd])
			locations = append(locations, displayedLocation{file, lineNumber, character})
		}
	}
	return locations
}

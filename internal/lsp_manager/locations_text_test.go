package lsp_manager

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const inlineReferenceFeedback = "Found 6 references across 3 files:\n\npricing.py:\tLine 1:5\nreports.py:\tLine 5:28\n\tLine 5:12\n\tLine 1:21\ncheckout.py:\tLine 5:12\n\tLine 1:21\n\n\n"

func invoiceReferences(t *testing.T, root string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal([]Location{
		location(root, "pricing.py", 0, 4),
		location(root, "reports.py", 4, 11),
		location(root, "reports.py", 4, 27),
		location(root, "reports.py", 0, 20),
		location(root, "checkout.py", 4, 11),
		location(root, "checkout.py", 0, 20),
	})
	require.NoError(t, err)
	return raw
}

// File headings may share their line with the first of several reference locations.
func TestFormattedResultAcceptsInlineFileHeadings(t *testing.T) {
	// Arrange
	root := t.TempDir()
	raw := invoiceReferences(t, root)
	// Act
	err := checkFormattedResult(inlineReferenceFeedback, raw, root)
	// Assert
	require.NoError(t, err)
}

// Inline headings also preserve their continuation locations with spaces or Markdown markup.
func TestFormattedResultAcceptsInlineHeadingVariants(t *testing.T) {
	for _, variant := range []string{"spaces", "markdown"} {
		t.Run(variant, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			raw := invoiceReferences(t, root)
			text := strings.ReplaceAll(inlineReferenceFeedback, ":\tLine", ": Line")
			if variant == "markdown" {
				for _, file := range []string{"pricing.py", "reports.py", "checkout.py"} {
					text = strings.ReplaceAll(text, file+": ", "**"+file+":** ")
				}
			}
			// Act
			err := checkFormattedResult(text, raw, root)
			// Assert
			require.NoError(t, err)
		})
	}
}

// A location in another file cannot substitute for a missing continuation location.
func TestFormattedResultRejectsMissingInlineContinuation(t *testing.T) {
	// Arrange
	root := t.TempDir()
	raw := invoiceReferences(t, root)
	text := strings.Replace(inlineReferenceFeedback, "\n\tLine 5:12", "", 1)
	// Act
	err := checkFormattedResult(text, raw, root)
	// Assert
	require.ErrorContains(t, err, "should list reports.py at 5:12")
}

// A heading change cannot move a continuation location into the wrong file's section.
func TestFormattedResultRejectsMisplacedInlineContinuation(t *testing.T) {
	// Arrange
	root := t.TempDir()
	raw := invoiceReferences(t, root)
	text := strings.Replace(inlineReferenceFeedback, "\n\tLine 5:12", "", 1) + "\tLine 5:12\n"
	// Act
	err := checkFormattedResult(text, raw, root)
	// Assert
	require.ErrorContains(t, err, "should list reports.py at 5:12")
}

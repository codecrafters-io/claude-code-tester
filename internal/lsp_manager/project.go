package lsp_manager

import (
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// The fixture analyzes only this documented project shape. It is not a Python server.
func Project(shortCheckout bool) map[string]string {
	checkout := "from pricing import total as invoice_total\n\n\ndef checkout_total() -> int:\n    return invoice_total(250, 2)\n"
	if shortCheckout {
		checkout = "from pricing import total as invoice_total\n\namount = invoice_total(250, 2)\n"
	}
	reports := "from pricing import total\n\n\ndef report_total() -> int:\n    return total(250, 2) + total(100, 1)\n"
	return map[string]string{
		"discounts.py": "def total(price: int, quantity: int) -> int:\n    return price * quantity - 50\n",
		"pricing.py":   "def total(price: int, quantity: int) -> int:\n    return price * quantity\n",
		"checkout.py":  checkout,
		"reports.py":   reports,
		"preview.py":   "# The word total in this comment should stay as it is.\ndef total(label: str) -> str:\n    return \"Preview total: \" + label\n",
	}
}

func URI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func Path(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "file" || parsed.Host != "" {
		return "", fmt.Errorf("expected a local file URI, got %q", uri)
	}
	return filepath.FromSlash(parsed.Path), nil
}

type Document struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

type projectState struct {
	Root            string
	Documents       map[string]Document
	Indexed         map[string]string
	analysisSources map[string]string
	analysis        projectAnalysis
	analysisError   error
}

func (p *projectState) text(name string) string {
	uri := URI(filepath.Join(p.Root, name))
	if document, ok := p.Documents[uri]; ok {
		return document.Text
	}
	// Simulate a server's indexed closed-file text until the client supplies an update.
	if p.Indexed == nil {
		p.Indexed = map[string]string{}
	}
	if text, ok := p.Indexed[uri]; ok {
		return text
	}
	contents, _ := os.ReadFile(filepath.Join(p.Root, name))
	p.Indexed[uri] = string(contents)
	return string(contents)
}

func (p *projectState) references(includeDeclaration bool) []Location {
	analysis := p.analyze()
	result := []Location{}
	for _, reference := range analysis.References {
		if reference.File == "pricing.py" && !includeDeclaration {
			continue
		}
		result = append(result, Location{URI: URI(filepath.Join(p.Root, reference.File)), Range: reference.Range})
	}
	return result
}

// Resolve the fixture's total definitions and imported aliases.
func (p *projectState) hasSymbolAt(uri string, position Position) bool {
	for _, location := range p.analyze().Symbols[relativeFile(p.Root, uri)] {
		if position.Line == location.Start.Line && position.Character >= location.Start.Character && position.Character < location.End.Character {
			return true
		}
	}
	return false
}

func (p *projectState) definition(uri string) any {
	analysis := p.analyze()
	target := analysis.Bindings[relativeFile(p.Root, uri)] + ".py"
	if location, ok := analysis.Definitions[target]; ok {
		return Location{URI: URI(filepath.Join(p.Root, target)), Range: location}
	}
	return nil
}

const ArgumentTypeDiagnostic = "Type Price is not assignable to return type int"

const OperatorDiagnostic = "Operator + not supported for types Price and Price"

const PriceAPI = "from typing import TypedDict\n\n\nclass Price(TypedDict):\n    cents: int\n\n\ndef total(price: int, quantity: int) -> Price:\n    return {\"cents\": price * quantity}\n"

// Diagnostics describe the documented invoice migration, using parsed syntax for locations.
func (p *projectState) diagnostics(document Document) []map[string]any {
	p.Documents[document.URI] = document
	issues := p.analyze().Diagnostics[filepath.Base(mustPath(document.URI))]
	if issues == nil {
		return []map[string]any{}
	}
	return issues
}

func mustPath(uri string) string { path, _ := Path(uri); return path }

// These behavior tests are supplied with the invoice project for the Bash check.
//
//go:embed testdata/test_invoice.py
var InvoiceTests string

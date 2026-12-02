package lsp_manager

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"time"
)

//go:embed project_analysis.py
var projectAnalysisScript string

type projectAnalysis struct {
	Definitions map[string]Range   `json:"definitions"`
	Bindings    map[string]string  `json:"bindings"`
	Symbols     map[string][]Range `json:"symbols"`
	References  []struct {
		File  string `json:"file"`
		Range Range  `json:"range"`
	} `json:"references"`
	Diagnostics map[string][]map[string]any `json:"diagnostics"`
}

func analyzeSources(sources map[string]string) (projectAnalysis, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, _ := json.Marshal(sources)
	command := exec.CommandContext(ctx, "python3", "-c", projectAnalysisScript)
	command.Stdin = bytes.NewReader(data)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	var analysis projectAnalysis
	if err != nil {
		return analysis, fmt.Errorf("analyze invoice project: %s: %w", stderr.String(), err)
	}
	if err := json.Unmarshal(output, &analysis); err != nil {
		return analysis, err
	}
	// Keep the Range type used by the fixture's diagnostics and recording tests.
	for _, issues := range analysis.Diagnostics {
		for _, issue := range issues {
			raw, _ := json.Marshal(issue["range"])
			var location Range
			if err := json.Unmarshal(raw, &location); err != nil {
				return analysis, err
			}
			issue["range"] = location
		}
	}
	return analysis, nil
}

func (p *projectState) analyze() projectAnalysis {
	sources := map[string]string{}
	for _, file := range []string{"pricing.py", "discounts.py", "checkout.py", "reports.py"} {
		sources[file] = p.text(file)
	}
	if !reflect.DeepEqual(sources, p.analysisSources) {
		p.analysisSources = sources
		p.analysis, p.analysisError = analyzeSources(sources)
	}
	return p.analysis
}

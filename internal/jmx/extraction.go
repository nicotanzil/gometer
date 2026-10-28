package jmx

import (
	"regexp"
	"strings"

	"gometer/internal/config"
	"gometer/internal/correlation"
)

var scalarJSONPath = regexp.MustCompile(`^(?:\$\.)?([A-Za-z_][A-Za-z0-9_]*)(?:\.[A-Za-z_][A-Za-z0-9_]*)*$`)

func (a *analyzer) extractors(request *tree, step *config.Step) {
	for _, t := range request.children {
		if t.e.kind == "BeanShellPostProcessor" && t.e.attrs["enabled"] != "false" {
			a.exportProperty(t, step)
			continue
		}
		if t.e.kind != "JSONPostProcessor" || t.e.attrs["enabled"] == "false" {
			continue
		}
		name := t.e.value("JSONPostProcessor.referenceNames")
		path := t.e.value("JSONPostProcessor.jsonPathExprs")
		match := t.e.value("JSONPostProcessor.match_numbers")
		if !correlation.NameValid(name) || strings.HasPrefix(name, "__") || !scalarJSONPath.MatchString(path) || (match != "" && match != "0" && match != "1") {
			a.issue(t, "blocked", "Only one scalar property-path extractor with match 0 or 1 is supported; JSONPath wildcards, arrays and multiple matches need a separate mapping.")
			continue
		}
		if t.e.value("JSONPostProcessor.defaultValues") != "" || t.e.value("JSONPostProcessor.compute_concat") == "true" {
			a.issue(t, "blocked", "Extractor default values and concatenation are not supported.")
			continue
		}
		pointer := "/" + strings.ReplaceAll(strings.TrimPrefix(path, "$."), ".", "/")
		if step.Extract == nil {
			step.Extract = map[string]config.Extraction{}
		}
		if _, exists := step.Extract[name]; exists {
			a.issue(t, "blocked", "Repeated extractor variable requires review: "+name)
			continue
		}
		step.Extract[name] = config.Extraction{JSONPointer: &pointer}
		a.issue(t, "mapped", "Maps a definite scalar JSON property path to JSON Pointer. Missing or non-scalar values fail verification; values are published only after successful verification. Match 0 is equivalent only because this selector identifies a single value.")
	}
}

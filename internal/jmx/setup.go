package jmx

import (
	"regexp"
	"strings"

	"gometer/internal/config"
	"gometer/internal/correlation"
)

func init() { allowed["SetupThreadGroup"] = allowed["ThreadGroup"] }

var setProperty = regexp.MustCompile(`^\s*\$\{__setProperty\(([A-Za-z_][A-Za-z0-9_]*),\s*\$\{([A-Za-z_][A-Za-z0-9_]*)\}\)\}\s*$`)
var readProperty = regexp.MustCompile(`^__property\(([A-Za-z_][A-Za-z0-9_]*)\)$`)

func (a *analyzer) prepareSetup(root *tree) {
	if len(a.setups) == 0 {
		return
	}
	if len(a.setups) != 1 {
		a.global("setup-groups", "Setup groups", "blocked", "Only one run-once setup group is supported.")
		return
	}
	t := a.setups[0]
	var checkScope func(*tree)
	checkScope = func(parent *tree) {
		for _, child := range parent.children {
			if child.e.attrs["enabled"] == "false" {
				continue
			}
			if child.e.kind == "Arguments" && parent.e.kind != "TestPlan" {
				a.issue(child, "blocked", "Variables in plans with setup must be declared at Test Plan scope; stage-local variable mapping is not supported.")
			}
			checkScope(child)
		}
	}
	checkScope(root)
	a.cfg.Variables = a.variables
	controller := t.e.prop("ThreadGroup.main_controller")
	if a.resolve(t, t.e.value("ThreadGroup.num_threads"), true) != "1" || controller == nil || controller.value("LoopController.loops") != "1" || t.e.value("ThreadGroup.scheduler") == "true" {
		a.issue(t, "blocked", "Initial setup conversion requires one user, one iteration, and no scheduler.")
		return
	}
	for _, child := range root.children {
		if child.e.kind == "CookieManager" && child.e.attrs["enabled"] != "false" {
			a.issue(child, "blocked", "A Cookie Manager spanning setup and workload needs explicit stage scope.")
		}
	}
	a.exports = map[string]string{}
	a.inSetup = true
	steps := a.sequence(t, a.scope(root, scope{defaults: map[string]string{}, headers: map[string]string{}}))
	a.inSetup = false
	if len(steps) != 1 || steps[0].Loop != nil || steps[0].If != nil {
		a.issue(t, "blocked", "Initial setup import supports one token request; multi-request setup needs an ordering mapping.")
	}
	if a.base == nil || len(a.exports) == 0 {
		a.issue(t, "blocked", "Setup requires a valid HTTP origin and an explicit extracted property export.")
	} else {
		a.cfg.Setup = &config.Setup{URL: a.base.String(), Steps: steps, Exports: a.exports, Timeout: "30s"}
	}
	a.base = nil
	a.issue(t, "mapped", "Runs once before all workload users, using a separate origin and scoped headers. Setup time and requests are reported separately. Native policy requires successful setup and nonempty exports; unlike JMeter Continue, missing tokens prevent workload admission. Accept runtime policies to approve this conversion difference.")
}

func (a *analyzer) exportProperty(t *tree, step *config.Step) {
	match := setProperty.FindStringSubmatch(t.e.value("script"))
	if !a.inSetup || match == nil || t.e.value("filename") != "" || t.e.value("parameters") != "" || t.e.value("resetInterpreter") == "true" {
		a.issue(t, "blocked", "Only a declarative __setProperty(name, ${extractedVariable}) export in setup is supported. BeanShell programs and script files are never executed.")
		return
	}
	name, variable := match[1], match[2]
	if !correlation.NameValid(name) || strings.HasPrefix(name, "__") {
		a.issue(t, "blocked", "Invalid setup property name.")
		return
	}
	if _, exists := step.Extract[variable]; !exists {
		a.issue(t, "blocked", "The property export must follow its JSON extraction on the same setup request.")
		return
	}
	if _, exists := a.exports[name]; exists {
		a.issue(t, "blocked", "Repeated setup property export requires review.")
		return
	}
	if _, exists := a.variables[name]; exists {
		a.issue(t, "blocked", "Setup properties and initial variables must have distinct names in this conversion.")
		return
	}
	a.exports[name] = variable
	a.issue(t, "mapped", "Translates this recognized expression into an immutable run-scoped export; the script is never executed.")
}

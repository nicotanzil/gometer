package config

import "fmt"

// Setup describes a bounded run-once stage. Values produced by Exports belong
// to one run; runtime values must never be serialized back into configuration.
type Setup struct {
	URL     string            `json:"url"`
	Steps   []Step            `json:"steps"`
	Exports map[string]string `json:"exports"`
	Timeout string            `json:"timeout,omitempty"`
}

func (p *Plan) compileSetup() error {
	if p.Setup == nil {
		return nil
	}
	if p.Mode != "users" || len(p.Workers) > 0 {
		return fmt.Errorf("setup currently requires local users mode without workers")
	}
	if p.TargetTelemetry != nil {
		return fmt.Errorf("setup with target telemetry requires a stage-aware telemetry clock mapping")
	}
	if len(p.Setup.Steps) < 1 || len(p.Setup.Steps) > 20 || len(p.Setup.Exports) < 1 || len(p.Setup.Exports) > 100 {
		return fmt.Errorf("setup requires 1–20 requests and 1–100 named exports")
	}
	child := Defaults()
	child.URL = p.Setup.URL
	child.Duration = ""
	child.Iterations = 1
	child.VUs = 1
	child.Timeout = p.Timeout
	child.MaxResponseBytes = p.MaxResponseBytes
	child.Insecure = p.Insecure
	child.JourneyTimeout = p.Setup.Timeout
	if child.JourneyTimeout == "" {
		child.JourneyTimeout = "30s"
	}
	child.Variables = p.Variables
	enabled := false
	child.Diagnostics = &enabled
	child.Cookies = &enabled
	child.Scenarios = []Scenario{{Name: "Setup", Steps: p.Setup.Steps}}
	produced := map[string]bool{}
	for _, step := range p.Setup.Steps {
		if step.If != nil || step.Loop != nil {
			return fmt.Errorf("setup supports a bounded sequence of HTTP requests")
		}
		for name := range step.Extract {
			produced[name] = true
		}
	}
	for name, variable := range p.Setup.Exports {
		if !variableAllowed(name) || !produced[variable] {
			return fmt.Errorf("setup exports need valid names bound to an extracted setup variable")
		}
		if _, exists := p.Variables[name]; exists {
			return fmt.Errorf("setup export %q conflicts with a configured variable", name)
		}
	}
	compiled, err := child.Validate()
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	p.SetupPlan = &compiled
	return nil
}

func (p Plan) setupExport(name string) bool {
	if p.Setup == nil {
		return false
	}
	_, ok := p.Setup.Exports[name]
	return ok
}

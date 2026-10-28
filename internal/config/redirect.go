package config

import "fmt"

type Redirects struct {
	Follow  bool `json:"follow"`
	MaxHops int  `json:"max_hops,omitempty"`
}

func compileRedirects(source *Redirects) (*Redirects, error) {
	if source == nil {
		return nil, nil
	}
	policy := *source
	if !policy.Follow && policy.MaxHops != 0 {
		return nil, fmt.Errorf("redirect max_hops requires follow=true")
	}
	if policy.Follow && policy.MaxHops == 0 {
		policy.MaxHops = 10
	}
	if policy.MaxHops < 0 || policy.MaxHops > 20 {
		return nil, fmt.Errorf("redirect max_hops must be between 1 and 20")
	}
	return &policy, nil
}

func (p Plan) HasRedirects() bool {
	if p.Redirects != nil && p.Redirects.Follow {
		return true
	}
	for _, scenario := range p.ScenarioPlans {
		for _, step := range scenario.Steps {
			if step.Redirects != nil && step.Redirects.Follow {
				return true
			}
		}
	}
	return false
}

package api

import (
	"errors"
	"net/url"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/llm"
)

// newAutomationLLM builds the client prompt automations ask (WL-REQ-1624).
// With no endpoint it still returns one, which answers llm.ErrUnconfigured and
// counts it, so a deployment without a model runs structured automations alone
// (WL-REQ-1623). A half-configured endpoint fails the boot. The errors leave
// the URL out because it may hold a key.
func newAutomationLLM(cfg Config, reg prometheus.Registerer) (*llm.Client, error) {
	if cfg.AutomationLLMURL != "" {
		u, err := url.Parse(cfg.AutomationLLMURL)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
			return nil, errors.New("LODE_AUTOMATION_LLM_URL: want a full http or https URL")
		}
		if cfg.AutomationLLMModel == "" {
			return nil, errors.New("LODE_AUTOMATION_LLM_MODEL is required when LODE_AUTOMATION_LLM_URL is set")
		}
	}
	return &llm.Client{
		URL:     cfg.AutomationLLMURL,
		Key:     cfg.AutomationLLMKey,
		Model:   cfg.AutomationLLMModel,
		Timeout: cfg.AutomationLLMTimeout,
		Metrics: llm.NewMetrics(reg),
	}, nil
}

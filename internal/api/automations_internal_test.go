package api

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/llm"
)

func TestNewAutomationLLM(t *testing.T) {
	const u = "https://llm.example/v1/chat/completions"
	c, err := newAutomationLLM(Config{AutomationLLMURL: u, AutomationLLMKey: "k", AutomationLLMModel: "m", AutomationLLMTimeout: 3 * time.Second}, prometheus.NewRegistry())
	if err != nil || c.URL != u || c.Key != "k" || c.Model != "m" || c.Timeout != 3*time.Second || c.Metrics == nil {
		t.Fatalf("newAutomationLLM = %+v, %v", c, err)
	}

	// No endpoint still boots, and counts what it could not ask.
	c, err = newAutomationLLM(Config{}, prometheus.NewRegistry())
	if err != nil || c == nil || c.Metrics == nil {
		t.Fatalf("no endpoint: %+v, %v", c, err)
	}
	if _, err := c.Complete(t.Context(), "p", 1); !errors.Is(err, llm.ErrUnconfigured) {
		t.Fatalf("no endpoint: Complete err = %v, want ErrUnconfigured", err)
	}

	for _, tc := range []struct{ url, model, want string }{
		{u, "", "LODE_AUTOMATION_LLM_MODEL"},
		{"llm.example/v1", "m", "LODE_AUTOMATION_LLM_URL"},
		{"file:///etc/passwd", "m", "LODE_AUTOMATION_LLM_URL"},
		{"http://:8080/v1", "m", "LODE_AUTOMATION_LLM_URL"},
		{"https://h/%zz?key=sk-secret", "m", "LODE_AUTOMATION_LLM_URL"},
	} {
		_, err := newAutomationLLM(Config{AutomationLLMURL: tc.url, AutomationLLMModel: tc.model}, prometheus.NewRegistry())
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sk-secret") {
			t.Errorf("url %q model %q: err = %v, want one naming %s", tc.url, tc.model, err, tc.want)
		}
	}
}

package model

import "strings"

// NormalizeEnvironment maps a GitHub environment name to the delivery stage
// it represents: "dev", "prod", or "" for environments the lifecycle
// ignores (copilot, github-pages, pypi, *-apply, ...).
func NormalizeEnvironment(name string) string {
	switch strings.ToLower(name) {
	case "dev", "test", "development", "staging":
		return "dev"
	case "prod", "production":
		return "prod"
	default:
		return ""
	}
}

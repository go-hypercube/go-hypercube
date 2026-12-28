// Package citest tests repository integration workflow contracts.
package citest

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflow contains the jobs needed to inspect checkout ordering.
type workflow struct {
	// Jobs maps job IDs to their ordered steps.
	Jobs map[string]workflowJob `yaml:"jobs"`
}

// workflowJob contains an integration job's ordered operations.
type workflowJob struct {
	// Steps records checkout and dependency setup operations.
	Steps []workflowStep `yaml:"steps"`
}

// workflowStep describes the action, shell command, and action inputs.
type workflowStep struct {
	// Uses selects a GitHub action.
	Uses string `yaml:"uses"`
	// Run contains an inline command.
	Run string `yaml:"run"`
	// With configures the action's repository and checkout path.
	With map[string]string `yaml:"with"`
}

// TestAuthIntegrationCheckouts keeps auth's local replacement graph available in CI.
func TestAuthIntegrationCheckouts(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/go-test.yml")
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	job, ok := w.Jobs["auth"]
	if !ok {
		t.Fatal("auth integration job missing")
	}
	checkouts := map[string]string{}
	resolved := false
	for _, step := range job.Steps {
		if strings.Contains(step.Run, "go mod tidy") {
			resolved = true
			break
		}
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			checkouts[step.With["path"]] = step.With["repository"]
		}
	}
	if !resolved {
		t.Fatal("auth dependency resolution step missing")
	}
	// Auth's go.mod uses sibling replacements; notification and delivery tests
	// also exercise the memory cache, queue, and broadcast drivers.
	for _, name := range []string{
		"hypercube-auth", "go-hypercube",
		"hypercube-ratelimiter-memory", "hypercube-ratelimiter-sql",
		"hypercube-ratelimiter-redis", "hypercube-ratelimiter-valkey",
		"hypercube-notification", "hypercube-mail", "hypercube-sms",
		"hypercube-broadcast", "hypercube-broadcast-memory",
		"hypercube-queue-sql", "hypercube-queue-memory", "hypercube-cache-memory",
	} {
		repository, ok := checkouts[name]
		if !ok {
			t.Errorf("missing sibling checkout %q before dependency resolution", name)
			continue
		}
		if name != "go-hypercube" && repository != "go-hypercube/"+name {
			t.Errorf("checkout %q uses repository %q", name, repository)
		}
	}
}

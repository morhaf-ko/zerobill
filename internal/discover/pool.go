package discover

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/morhaf-ko/zerobill/internal/github"
	"gopkg.in/yaml.v3"
)

// SharedPool reports why repo's workflows, as they are on the default branch,
// cannot use the dynamic controller's shared label, or "" when they can. reviewed
// maps workflow paths to the blob SHAs the controller trusts. The controller
// still verifies every run; this keeps jobs it would refuse off the label.
func SharedPool(gh *github.Client, repo, label string, reviewed map[string][]string) (string, error) {
	var files []struct{ Name, Path, Type string }
	err := gh.ConditionalGet("/repos/"+repo+"/contents/.github/workflows", &files)
	if github.IsNotFound(err) {
		return "it has no visible workflows", nil
	}
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Type != "file" || !(strings.HasSuffix(f.Name, ".yml") || strings.HasSuffix(f.Name, ".yaml")) {
			continue
		}
		var file struct{ Content, Encoding, SHA string }
		if err := gh.ConditionalGet("/repos/"+repo+"/contents/"+escapePath(f.Path), &file); err != nil {
			return "", err
		}
		if file.Encoding != "base64" {
			return "", fmt.Errorf("%s/%s: unexpected encoding %q", repo, f.Path, file.Encoding)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", repo, f.Path, err)
		}
		reaches, why := reachesPool(raw, label)
		switch {
		case why != "":
			return f.Path + " " + why, nil
		case reaches && !slices.Contains(reviewed[f.Path], file.SHA):
			return f.Path + " is not at a revision the controller config lists as reviewed", nil
		}
	}
	return "", nil
}

// reachesPool reports whether a workflow can queue a job a shared listener would
// take, and why the controller could not verify it.
func reachesPool(raw []byte, label string) (bool, string) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) == 0 {
		return false, "cannot be parsed"
	}
	jobs := child(doc.Content[0], "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return false, "has no readable jobs"
	}
	reaches := false
	for i := 1; i < len(jobs.Content); i += 2 {
		job := jobs.Content[i]
		switch {
		case job.Kind != yaml.MappingNode || child(job, "<<") != nil:
			return false, "has a job that cannot be read"
		// A called workflow reads the caller's variables, so it can reach the pool unseen.
		case child(job, "uses") != nil:
			return false, "calls a reusable workflow, which the controller does not verify"
		}
		reaches = reaches || onPool(child(job, "runs-on"), label)
	}
	if !reaches {
		return false, ""
	}
	events := triggers(child(doc.Content[0], "on"))
	if len(events) == 0 {
		return true, "has no readable trigger"
	}
	for _, event := range events {
		if event != "push" && event != "workflow_dispatch" {
			return true, fmt.Sprintf("can queue on the shared label for %q; the controller verifies only push and workflow_dispatch", event)
		}
	}
	return true, ""
}

// onPool reports whether a runs-on declaration could select a shared listener,
// which has the shared label and GitHub's default ones. Anything unresolved can.
func onPool(runsOn *yaml.Node, label string) bool {
	if runsOn == nil || runsOn.Kind != yaml.ScalarNode && runsOn.Kind != yaml.SequenceNode {
		return true
	}
	values := []*yaml.Node{runsOn}
	if runsOn.Kind == yaml.SequenceNode {
		values = runsOn.Content
	}
	// A job needs all its labels, so one a listener cannot have keeps it away.
	return !slices.ContainsFunc(values, func(v *yaml.Node) bool {
		if strings.Contains(v.Value, "${{") {
			// Hosted-first never writes the shared label to the other variables.
			match := directVariable.FindStringSubmatch(v.Value)
			return match != nil && match[1] != "CI_RUNNER"
		}
		return !slices.ContainsFunc([]string{label, "self-hosted", "linux", "x64", "arm64"}, func(l string) bool {
			return strings.EqualFold(l, v.Value)
		})
	})
}

// triggers lists a workflow's events.
func triggers(on *yaml.Node) []string {
	if on == nil {
		return nil
	}
	var events []string
	switch on.Kind {
	case yaml.ScalarNode:
		events = []string{on.Value}
	case yaml.SequenceNode:
		for _, event := range on.Content {
			events = append(events, event.Value)
		}
	case yaml.MappingNode:
		for i := 0; i < len(on.Content); i += 2 {
			events = append(events, on.Content[i].Value)
		}
	}
	return events
}

package controller

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/config"
	"github.com/morhaf-ko/zerobill/internal/github"
)

// Enrollment is one owner's GitHub credential and reviewed repositories, spelled
// the same in the controller's and a host's config.
type Enrollment struct {
	Login               string       `yaml:"login"`
	ID                  int64        `yaml:"id"`
	TokenFile           string       `yaml:"token_file"`
	InfrastructureLabel string       `yaml:"infrastructure_label"`
	Repositories        []Repository `yaml:"repositories"`
}

// Repository is one reviewed repository.
type Repository struct {
	ID        int64               `yaml:"id"`
	Name      string              `yaml:"name"`
	Workflows map[string][]string `yaml:"workflows"`
}

// Enrollments checks the owners of one config against each other. The zero value
// is ready to use.
type Enrollments struct {
	logins, tokens map[string]bool
	owners, repos  map[int64]bool
}

// CheckLabel rejects a shared label that would reach other runners.
func CheckLabel(label string) error {
	if !config.SharedLabel(label) {
		return errors.New("label must be a new self-hosted label, not a hosted, default or waiting label")
	}
	return nil
}

// Add checks one owner and reads its token. No two owners may share a login, ID,
// credential or repository, so whoever holds the token and the scope it returns
// acts for this owner alone.
func (e *Enrollments) Add(label string, o Enrollment) (token string, scope collect.QueueScope, err error) {
	if scope, err = e.Scope(label, o); err != nil {
		return "", collect.QueueScope{}, err
	}
	if token, err = e.Token(o); err != nil {
		return "", collect.QueueScope{}, err
	}
	return token, scope, nil
}

// Scope is Add without the token. It opens no file, so reading what a config
// enrolls needs no credential.
func (e *Enrollments) Scope(label string, o Enrollment) (collect.QueueScope, error) {
	if e.logins == nil {
		e.logins, e.owners, e.repos = map[string]bool{}, map[int64]bool{}, map[int64]bool{}
	}
	fail := func(format string, args ...any) (collect.QueueScope, error) {
		return collect.QueueScope{}, fmt.Errorf(format, args...)
	}
	login := strings.ToLower(o.Login)
	switch {
	case !loginName.MatchString(o.Login) || o.ID <= 0:
		return fail("every owner needs a login and a numeric id")
	case e.owners[o.ID] || e.logins[login]:
		return fail("owner %s is listed twice", o.Login)
	case o.InfrastructureLabel != "" && (!labelName.MatchString(o.InfrastructureLabel) || strings.EqualFold(o.InfrastructureLabel, label)):
		return fail("owner %s: infrastructure_label must be a label other than the shared one", o.Login)
	case len(o.Repositories) == 0:
		return fail("owner %s enrolls no repository", o.Login)
	}
	e.owners[o.ID], e.logins[login] = true, true
	scope := collect.QueueScope{OwnerID: o.ID, Label: label, InfraLabel: o.InfrastructureLabel}
	for _, r := range o.Repositories {
		_, name, _ := strings.Cut(r.Name, "/")
		switch {
		case r.ID <= 0 || e.repos[r.ID]:
			return fail("owner %s: every repository needs its own numeric id", o.Login)
		case !github.InOwnerScope(o.Login, r.Name) || !repoName.MatchString(name):
			return fail("owner %s: repository %q must be named %s/NAME", o.Login, r.Name, o.Login)
		case len(r.Workflows) == 0:
			return fail("%s: list the reviewed workflows", r.Name)
		case slices.ContainsFunc(scope.Repos, func(t collect.TrustedRepo) bool { return strings.EqualFold(t.Name, r.Name) }):
			return fail("%s is enrolled twice", r.Name)
		}
		for workflow, shas := range r.Workflows {
			if !workflowPath.MatchString(workflow) || len(shas) == 0 ||
				slices.ContainsFunc(shas, func(s string) bool { return !blobSHA.MatchString(s) }) {
				return fail("%s: %q needs a .github/workflows path and its reviewed 40-character blob SHAs", r.Name, workflow)
			}
		}
		e.repos[r.ID] = true
		scope.Repos = append(scope.Repos, collect.TrustedRepo{ID: r.ID, Name: r.Name, Workflows: r.Workflows})
	}
	return scope, nil
}

// Token reads one owner's credential, which no other owner may share.
func (e *Enrollments) Token(o Enrollment) (string, error) {
	token, err := readToken(o.TokenFile)
	if err != nil {
		return "", fmt.Errorf("owner %s: token_file: %w", o.Login, err)
	}
	if e.tokens[token] {
		return "", fmt.Errorf("owner %s: every owner needs its own GitHub credential", o.Login)
	}
	if e.tokens == nil {
		e.tokens = map[string]bool{}
	}
	e.tokens[token] = true
	return token, nil
}

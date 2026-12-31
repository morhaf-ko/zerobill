package registration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/actions/scaleset"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

var _ linuxhost.Withdrawer = (*Registrar)(nil)

// Withdraw removes the runner this registrar made under name through the pinned
// scale set SDK, whose removal GitHub refuses while a job holds the runner. It
// returns nil only once that removal answered 204 and the answer is on disk, now
// or earlier. Every other outcome is an error that leaves nothing confirmed,
// including a runner GitHub no longer knows. See docs/sdk-withdrawal.md.
func (r *Registrar) Withdraw(ctx context.Context, ownerID, repoID int64, name string) error {
	if !r.names.MatchString(name) {
		return fmt.Errorf("registration: %q is not one of this host's runner names", name)
	}
	token := r.tokens[ownerID]
	if token == "" {
		return fmt.Errorf("registration: SDK withdrawal is not enabled for owner %d", ownerID)
	}
	s, err := r.session(ctx, ownerID, repoID)
	if err != nil {
		return err
	}
	defer s.done()
	// This also rechecks that the path is still the owner's repository.
	seen, rec, err := r.observe(s, name)
	switch {
	case err != nil:
		return err
	case seen.Busy:
		return linuxhost.ErrBusy
	case rec.Withdrawn:
		return nil
	case !seen.Idle:
		return fmt.Errorf("registration: GitHub cannot show that %s has no job", name)
	case !seen.Registered:
		return fmt.Errorf("registration: GitHub lists no %s and no removal of it was confirmed", name)
	}
	// A listed runner without a job passed observe, so rec.Runner is its ID.
	if err := r.unregister(ctx, token, s.repo.Name, rec.Runner, name); err != nil {
		return err
	}
	rec.Removed, rec.Gone, rec.Withdrawn = true, true, true
	if err := r.put(name, rec); err != nil {
		return fmt.Errorf("registration: %s was removed but that was not saved: %w", name, err)
	}
	return nil
}

// unregister looks the ID up and removes it, with a client scoped to repo. No
// request is retried or follows a redirect.
func (r *Registrar) unregister(ctx context.Context, token, repo string, id int64, name string) error {
	transport := scaleset.DefaultTransport()
	// A new HTTP/1 connection for each request leaves net/http nothing to resend.
	transport.DisableKeepAlives, transport.ForceAttemptHTTP2 = true, false
	client, err := scaleset.NewClientWithPersonalAccessToken(
		scaleset.NewClientWithPersonalAccessTokenConfig{GitHubConfigURL: r.web + "/" + repo, PersonalAccessToken: token},
		scaleset.WithHTTPClient(&http.Client{Timeout: 30 * time.Second, Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}),
		scaleset.WithRetry(scaleset.RetryConfig{}))
	if err != nil {
		return fmt.Errorf("registration: no Actions service client for %s", repo)
	}
	found, err := client.GetRunner(ctx, int(id))
	if err != nil {
		return fmt.Errorf("registration: look up %s before removal: %s", name, category(err))
	}
	// A repository registration belongs to no scale set.
	if found == nil || int64(found.ID) != id || found.Name != name || found.RunnerScaleSetID != 0 {
		return fmt.Errorf("registration: the Actions service does not show runner %d as %s outside a scale set", id, name)
	}
	switch err := client.RemoveRunner(ctx, id); {
	case err == nil:
		return nil
	case errors.Is(err, scaleset.JobStillRunningError):
		return linuxhost.ErrBusy
	default:
		return fmt.Errorf("registration: removal of %s is not confirmed: %s", name, category(err))
	}
}

// category describes an SDK error without its text, which quotes service URLs
// and whole response bodies.
func category(err error) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "timed out or cancelled"
	case errors.Is(err, scaleset.RunnerNotFoundError), errors.Is(err, scaleset.NotFoundError):
		return "not found"
	case errors.Is(err, scaleset.UnauthorizedError):
		return "unauthorized"
	}
	return "no usable answer"
}

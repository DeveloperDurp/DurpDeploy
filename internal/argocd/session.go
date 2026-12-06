package argocd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
)

var ErrAuthentication = errors.New(
	"ArgoCD did not authenticate the API token. Check the token and instance",
)

// CheckAuthentication verifies the bearer token without requiring resource access.
func (c *Client) CheckAuthentication(ctx context.Context) error {
	u, _ := url.Parse(c.config.URL)
	u = u.JoinPath("api", "v1", "session", "userinfo")
	var session struct {
		LoggedIn bool `json:"loggedIn"`
	}
	err := c.requestURL(ctx, http.MethodGet, u, nil, &session)
	switch {
	case err == nil && session.LoggedIn:
		return nil
	case err == nil, errors.Is(err, ErrDenied) && !errors.Is(err, ErrMissing):
		return ErrAuthentication
	case IsRejected(err):
		return ErrUnavailable
	default:
		return err
	}
}

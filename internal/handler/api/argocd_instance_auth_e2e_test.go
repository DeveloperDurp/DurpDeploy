//go:build e2e

package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"github.com/stretchr/testify/require"
)

func TestArgoInstanceAuthenticationAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	const invalid = "invalid-test-token"
	const list = "/admin/argocd/instances"
	const message = "ArgoCD did not authenticate the API token"
	input := repository.ArgoInstanceInput{
		Name: "Credential verification", URL: upstream.Config.URL,
		CA: upstream.Config.CA, Token: invalid,
	}
	apiError := f.api(t, http.MethodPost, argoInstancesAPI, input, 422)
	require.Contains(t, string(apiError), message)
	require.NotContains(t, string(apiError), invalid)

	webError := f.web(t, http.MethodPost, list, url.Values{
		"name": {input.Name}, "url": {input.URL}, "token": {invalid},
		"trust_invalid_cert": {"on"},
	}, 422)
	requireArgoInstanceTokenError(t, webError, message, invalid)
	var saved []db.ArgocdInstance
	decodeLifecycleTest(t, f.api(t, "GET", argoInstancesAPI, nil, 200), &saved)
	require.Empty(t, saved)

	input.Token = upstream.Config.Token
	instanceID, credentialID := registerTestArgoInstanceWithTrust(t, f, input)
	apiPath := argoInstancesAPI + "/" + instanceID + "/credentials/" + credentialID
	webPath := list + "/" + instanceID + "/credentials/" + credentialID + "/rotate"
	original := argoStoredInstanceToken(t, f, credentialID)

	apiError = f.api(
		t,
		"PUT",
		apiPath,
		map[string]string{"token": invalid},
		422,
	)
	require.Contains(t, string(apiError), message)
	require.NotContains(t, string(apiError), invalid)
	webError = f.web(t, "POST", webPath, url.Values{"token": {invalid}}, 422)
	requireArgoInstanceTokenError(t, webError, message, invalid)
	if argoStoredInstanceToken(t, f, credentialID) != original {
		t.Fatal("credential changed after rejected token rotation")
	}

	f.api(t, "PUT", apiPath, map[string]string{
		"token": upstream.ReplacementToken,
	}, 204)
	if argoStoredInstanceToken(t, f, credentialID) == original {
		t.Fatal("verified replacement token was not stored")
	}
}

func requireArgoInstanceTokenError(t *testing.T, html, message, token string) {
	t.Helper()
	if !strings.Contains(html, `data-argo-field-error="argo-token-error"`) ||
		!strings.Contains(html, message) || strings.Contains(html, token) {
		t.Fatal(
			"token validation did not identify the field without echoing it",
		)
	}
}

func argoStoredInstanceToken(t *testing.T, f *artifactE2E, id string) string {
	t.Helper()
	credential, err := f.h.repo.Queries.GetArgoInstanceCredential(
		t.Context(),
		id,
	)
	require.NoError(t, err)
	if credential.TokenCiphertext == "" {
		t.Fatal("no ciphertext stored for credential")
	}
	return credential.TokenCiphertext
}

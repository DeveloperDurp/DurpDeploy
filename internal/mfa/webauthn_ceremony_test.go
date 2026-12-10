package mfa

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"durpdeploy/internal/db"
)

func TestWebAuthn_FinishAssertionAcceptsOfficialUVLongCredentialIDVector(
	t *testing.T,
) {
	// Given: the v0.17.4 None ES256 long-credential-ID UV assertion vector.
	vector := webauthnAssertionNoneES256LongCredentialID(t)
	adapter, user, identity, row := webauthnVectorFixtureFor(t, vector)

	// When: the adapter finishes the known-user assertion with UV required.
	credential, err := adapter.FinishAssertion(AssertionBinding{
		User: user, Identity: identity, Rows: []db.WebauthnCredential{row},
		Session: webauthnVectorAssertionSession(vector, identity.UserHandle),
		Request: httptest.NewRequest(
			http.MethodPost,
			"/",
			bytes.NewReader(vector.body),
		),
	})

	// Then: the valid signed vector is accepted without weakening UV.
	if err != nil {
		t.Fatalf("finish assertion: %v", err)
	}
	if !bytes.Equal(credential.ID, vector.credentialID) {
		t.Fatal("assertion credential did not match the official vector")
	}
}

func TestWebAuthn_FinishAssertionRejectsOfficialNoneES256VectorWithoutUV(
	t *testing.T,
) {
	// Given: the v0.17.4 fixed None ES256 assertion vector and a required-UV binding.
	vector := webauthnAssertionNoneES256(t)
	adapter, user, identity, row := webauthnVectorFixture(t)

	// When: the adapter finishes the known-user assertion with the signed vector.
	_, err := adapter.FinishAssertion(AssertionBinding{
		User: user, Identity: identity, Rows: []db.WebauthnCredential{row},
		Session: webauthnVectorAssertionSession(vector, identity.UserHandle),
		Request: httptest.NewRequest(
			http.MethodPost,
			"/",
			bytes.NewReader(vector.body),
		),
	})

	// Then: it cannot bypass the required UV policy.
	if !errors.Is(err, ErrWebAuthnAssertionRejected) {
		t.Fatalf("finish assertion error = %v, want generic rejection", err)
	}
}

func TestWebAuthn_CounterMappingPersistsIncreaseAndCloneWarnings(t *testing.T) {
	// Given: the credential returned by a successful required-UV assertion.
	vector := webauthnAssertionNoneES256LongCredentialID(t)
	adapter, user, identity, row := webauthnVectorFixtureFor(t, vector)
	credential, err := adapter.FinishAssertion(AssertionBinding{
		User: user, Identity: identity, Rows: []db.WebauthnCredential{row},
		Session: webauthnVectorAssertionSession(vector, identity.UserHandle),
		Request: httptest.NewRequest(
			http.MethodPost,
			"/",
			bytes.NewReader(vector.body),
		),
	})
	if err != nil {
		t.Fatalf("finish assertion: %v", err)
	}

	// When: the upstream authenticator counter increases, equals, and decreases.
	zero := webauthn.Authenticator{}
	zero.UpdateCounter(0)
	if zero.CloneWarning {
		t.Fatal("two zero counters triggered a warning")
	}
	credential.Authenticator.UpdateCounter(1)
	increased, err := CredentialToDB(credential, user.ID, "vector")
	if err != nil {
		t.Fatalf("persist increased counter: %v", err)
	}
	credential.Authenticator.UpdateCounter(1)
	equal, err := CredentialToDB(credential, user.ID, "vector")
	if err != nil {
		t.Fatalf("persist equal counter: %v", err)
	}
	credential.Authenticator.UpdateCounter(0)
	decreased, err := CredentialToDB(credential, user.ID, "vector")
	if err != nil {
		t.Fatalf("persist decreased counter: %v", err)
	}

	// Then: increases advance, while equal/decreased values retain a clone warning.
	if increased.SignCount != 1 || increased.CloneWarning != 0 ||
		equal.SignCount != 1 || equal.CloneWarning != 1 ||
		decreased.SignCount != 1 || decreased.CloneWarning != 1 {
		t.Fatal(
			"counter or clone-warning persistence did not match validation semantics",
		)
	}
}

func webauthnVectorAssertionSession(
	vector webauthnAssertionVector,
	userHandle []byte,
) webauthn.SessionData {
	return webauthn.SessionData{
		RelyingPartyID:       "example.org",
		Challenge:            vector.challenge,
		UserID:               userHandle,
		AllowedCredentialIDs: [][]byte{vector.credentialID},
		UserVerification:     protocol.VerificationRequired,
	}
}

package handler

import (
	"context"
	"encoding/json"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mfa"

	"github.com/go-webauthn/webauthn/webauthn"
)

func (h *AuthHandler) LoginMFAWebAuthnBegin(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	state, err := h.pendingMFAChallenge(r, mfa.ChallengePurposeLoginMFA)
	if err != nil {
		h.writeMFAJSONError(w, r, err)
		return
	}
	availability, err := h.loginMFAAvailability(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil || !availability.Passkey {
		h.writeMFAJSONError(w, r, mfa.ErrMFAFactorOperation)
		return
	}
	if h.mfaService == nil {
		h.writeMFAJSONError(w, r, mfa.ErrMFAFactorOperation)
		return
	}
	adapter, binding, err := h.loadWebAuthnAssertionIdentity(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil {
		h.recordMFAFailureJSON(w, r, state.Binding)
		return
	}
	options, session, err := adapter.BeginAssertion(
		binding.User,
		binding.Identity,
		binding.Rows,
	)
	if err != nil {
		h.recordMFAFailureJSON(w, r, state.Binding)
		return
	}
	if _, err := h.challengeService().
		PromoteWebAuthn(r.Context(), state.Binding, *session); err != nil {
		h.writeMFAJSONError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(options); err != nil {
		h.writeMFAJSONError(w, r, err)
	}
}

func (h *AuthHandler) LoginMFAWebAuthnFinish(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	state, err := h.pendingMFAChallenge(r, mfa.ChallengePurposeWebAuthnAuth)
	if err != nil {
		h.writeMFAJSONError(w, r, err)
		return
	}
	availability, err := h.loginMFAAvailability(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil || !availability.Passkey {
		h.writeMFAJSONError(w, r, mfa.ErrMFAFactorOperation)
		return
	}
	if h.mfaService == nil {
		h.writeMFAJSONError(w, r, mfa.ErrMFAFactorOperation)
		return
	}
	var session webauthn.SessionData
	if err := json.Unmarshal([]byte(state.CeremonyJSON), &session); err != nil {
		h.writeMFAJSONError(w, r, mfa.ErrChallengeInvalid)
		return
	}
	adapter, binding, err := h.loadWebAuthnAssertionIdentity(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil {
		h.recordMFAFailureJSON(w, r, state.Binding)
		return
	}
	binding.Session = session
	binding.Request = r
	credential, err := adapter.FinishAssertion(binding)
	if err != nil {
		h.recordMFAFailureJSON(w, r, state.Binding)
		return
	}
	cloneWarning := int64(0)
	if credential.Authenticator.CloneWarning {
		cloneWarning = 1
	}
	factors, err := h.mfaFactors()
	if err != nil {
		h.writeMFAJSONError(w, r, err)
		return
	}
	var updated db.WebauthnCredential
	if h.completeMFAJSON(w, r, mfaCompletion{
		Binding: state.Binding,
		Factor:  finalLoginPasskey,
		Mutate: func(ctx context.Context, queries *db.Queries) error {
			var err error
			updated, err = factors.UpdateCredentialCounterWith(
				ctx,
				queries,
				credential.ID,
				int64(credential.Authenticator.SignCount),
				cloneWarning,
			)
			return err
		},
	}) {
		h.auditPasskeyCloneWarning(r, updated, "login")
	}
}

func (h *AuthHandler) loadWebAuthnAssertionIdentity(
	ctx context.Context,
	userID int64,
) (*mfa.WebAuthnAdapter, mfa.AssertionBinding, error) {
	adapter, err := h.mfaService.WebAuthnAdapter()
	if err != nil {
		return nil, mfa.AssertionBinding{}, err
	}
	user, err := h.repo.Queries.GetUserByID(ctx, userID)
	if err != nil {
		return nil, mfa.AssertionBinding{}, err
	}
	identity, err := h.repo.Queries.GetWebAuthnUserByUserID(ctx, user.ID)
	if err != nil {
		return nil, mfa.AssertionBinding{}, err
	}
	credentials, err := h.repo.Queries.ListWebAuthnCredentialsByUserID(
		ctx,
		user.ID,
	)
	if err != nil {
		return nil, mfa.AssertionBinding{}, err
	}
	return adapter, mfa.AssertionBinding{
		User:     user,
		Identity: identity,
		Rows:     credentials,
	}, nil
}

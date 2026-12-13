package handler

import (
	"context"
	"encoding/json"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mfa"

	"github.com/go-webauthn/webauthn/webauthn"
)

func (h *AuthHandler) SecurityReauthWebAuthnBegin(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	state, err := h.currentSecurityChallenge(r, mfa.ChallengePurposeTOTPVerify)
	if err != nil {
		h.writeSecurityChallengeError(w, err)
		return
	}
	if h.mfaService == nil {
		h.writeSecurityChallengeError(w, mfa.ErrMFAFactorOperation)
		return
	}
	adapter, binding, err := h.loadWebAuthnAssertionIdentity(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil {
		h.recordSecurityFailure(w, r, state.Binding)
		return
	}
	options, ceremony, err := adapter.BeginAssertion(
		binding.User,
		binding.Identity,
		binding.Rows,
	)
	if err != nil {
		h.recordSecurityFailure(w, r, state.Binding)
		return
	}
	if _, err := h.challengeService().PromoteWebAuthn(
		r.Context(),
		state.Binding,
		*ceremony,
	); err != nil {
		h.writeSecurityChallengeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(options); err != nil {
		h.writeSecurityChallengeError(w, err)
	}
}

func (h *AuthHandler) SecurityReauthWebAuthnFinish(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	state, err := h.currentSecurityChallenge(
		r,
		mfa.ChallengePurposeWebAuthnAuth,
	)
	if err != nil {
		h.writeSecurityChallengeError(w, err)
		return
	}
	if h.mfaService == nil {
		h.writeSecurityChallengeError(w, mfa.ErrMFAFactorOperation)
		return
	}
	var ceremony webauthn.SessionData
	if err := json.Unmarshal(
		[]byte(state.CeremonyJSON),
		&ceremony,
	); err != nil {
		h.writeSecurityChallengeError(w, mfa.ErrChallengeInvalid)
		return
	}
	adapter, binding, err := h.loadWebAuthnAssertionIdentity(
		r.Context(),
		state.Binding.UserID,
	)
	if err != nil {
		h.recordSecurityFailure(w, r, state.Binding)
		return
	}
	binding.Session = ceremony
	binding.Request = r
	credential, err := adapter.FinishAssertion(binding)
	if err != nil {
		h.recordSecurityFailure(w, r, state.Binding)
		return
	}
	cloneWarning := int64(0)
	if credential.Authenticator.CloneWarning {
		cloneWarning = 1
	}
	factors, err := h.mfaFactors()
	if err != nil {
		h.writeSecurityChallengeError(w, err)
		return
	}
	var updated db.WebauthnCredential
	if h.completeSecurityReauthentication(
		w,
		r,
		state.Binding,
		func(ctx context.Context, queries *db.Queries) error {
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
	) {
		h.auditPasskeyCloneWarning(r, updated, "reauthentication")
	}
}

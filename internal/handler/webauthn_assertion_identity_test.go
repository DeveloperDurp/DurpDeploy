package handler_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mfa"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

type queryFailureDBTX struct {
	base   db.DBTX
	mu     sync.Mutex
	target string
	failOn int
	hits   int
	failed bool
}

func (q *queryFailureDBTX) shouldFail(query string) bool {
	if !strings.Contains(query, q.target) {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.hits++
	if q.hits == q.failOn {
		q.failed = true
		return true
	}
	return false
}

func (q *queryFailureDBTX) ExecContext(
	ctx context.Context,
	query string,
	args ...interface{},
) (sql.Result, error) {
	return q.base.ExecContext(ctx, query, args...)
}

func (q *queryFailureDBTX) PrepareContext(
	ctx context.Context,
	query string,
) (*sql.Stmt, error) {
	return q.base.PrepareContext(ctx, query)
}

func (q *queryFailureDBTX) QueryContext(
	ctx context.Context,
	query string,
	args ...interface{},
) (*sql.Rows, error) {
	if q.shouldFail(query) {
		return nil, errors.New("injected query failure")
	}
	return q.base.QueryContext(ctx, query, args...)
}

func (q *queryFailureDBTX) QueryRowContext(
	ctx context.Context,
	query string,
	args ...interface{},
) *sql.Row {
	if q.shouldFail(query) {
		return q.base.QueryRowContext(
			ctx,
			"SELECT 1 FROM __injected_query_failure__",
		)
	}
	return q.base.QueryRowContext(ctx, query, args...)
}

func (q *queryFailureDBTX) assertTriggered(t *testing.T) {
	t.Helper()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.failed {
		t.Fatalf(
			"injected failure for %q on call %d did not trigger (hits=%d)",
			q.target,
			q.failOn,
			q.hits,
		)
	}
}

type webauthnIdentityFailureCase struct {
	name            string
	disableWebAuthn bool
	queryTarget     string
	loginFailOn     int
	reauthFailOn    int
}

func webauthnIdentityFailureCases() []webauthnIdentityFailureCase {
	return []webauthnIdentityFailureCase{
		{
			name:            "adapter",
			disableWebAuthn: true,
		},
		{
			name:         "user query",
			queryTarget:  "-- name: GetUserByID :one",
			loginFailOn:  1,
			reauthFailOn: 1,
		},
		{
			name:         "identity query",
			queryTarget:  "-- name: GetWebAuthnUserByUserID :one",
			loginFailOn:  1,
			reauthFailOn: 1,
		},
		{
			name:         "credentials query",
			queryTarget:  "-- name: ListWebAuthnCredentialsByUserID :many",
			loginFailOn:  2,
			reauthFailOn: 1,
		},
	}
}

func TestLogin_WebAuthnAssertionIdentityLoadingFailures(t *testing.T) {
	endpoints := []struct {
		name        string
		finish      bool
		wantPurpose mfa.ChallengePurpose
	}{
		{
			name:        "begin",
			finish:      false,
			wantPurpose: mfa.ChallengePurposeLoginMFA,
		},
		{
			name:        "finish",
			finish:      true,
			wantPurpose: mfa.ChallengePurposeWebAuthnAuth,
		},
	}

	for _, endpoint := range endpoints {
		for _, tc := range webauthnIdentityFailureCases() {
			t.Run(endpoint.name+"/"+tc.name, func(t *testing.T) {
				runLoginWebAuthnIdentityFailureCase(
					t,
					endpoint.finish,
					endpoint.wantPurpose,
					tc,
				)
			})
		}
	}
}

func runLoginWebAuthnIdentityFailureCase(
	t *testing.T,
	finish bool,
	wantPurpose mfa.ChallengePurpose,
	tc webauthnIdentityFailureCase,
) {
	t.Helper()
	h := newAuthHarness(t)
	user, pending, assertion := setupLoginWebAuthnChallenge(t, h, finish)
	recordWebAuthnCounterUpdates(t, h)

	var injector *queryFailureDBTX
	if tc.disableWebAuthn {
		configureMFA(t, h, mfa.Config{})
	} else {
		injector = &queryFailureDBTX{
			base:   h.repo.DB,
			target: tc.queryTarget,
			failOn: tc.loginFailOn,
		}
		h.repo.Queries = db.New(injector)
	}

	var (
		response *http.Response
		err      error
	)
	if finish {
		response = finishWebAuthnLogin(t, h, webauthnLoginFixture{
			pending:   pending,
			assertion: assertion,
		})
	} else {
		req, reqErr := http.NewRequest(
			http.MethodPost,
			h.server+"/login/mfa/webauthn/begin",
			nil,
		)
		if reqErr != nil {
			t.Fatalf("new begin request: %v", reqErr)
		}
		req.Header.Set("X-CSRF-Token", pending.csrf)
		response, err = pending.client.Do(req)
		if err != nil {
			t.Fatalf("post login WebAuthn begin: %v", err)
		}
	}
	defer response.Body.Close()
	h.repo.Queries = db.New(h.repo.DB)

	if injector != nil {
		injector.assertTriggered(t)
	}
	assertLoginWebAuthnFailureResponse(t, h, response, user.ID, wantPurpose)
}

func setupLoginWebAuthnChallenge(
	t *testing.T,
	h *authHarness,
	promote bool,
) (db.User, pendingLogin, []byte) {
	t.Helper()
	configureMFA(t, h, mfa.Config{WebAuthn: mfa.WebAuthnConfig{
		Enabled: true, Origin: "https://example.org", RPID: "example.org",
	}})
	user := h.seedUser(t, "passkey-loader@example.com", "hunter2")
	credentialID, publicKey, assertion := officialUVAssertion(t)
	handle := bytes.Repeat([]byte{1}, 32)
	seedOfficialWebAuthnCredential(
		t,
		h,
		user.ID,
		handle,
		credentialID,
		publicKey,
	)
	pending := loginPending(t, h, user.Email)
	if !promote {
		return user, pending, assertion
	}
	begin, err := http.NewRequest(
		http.MethodPost,
		h.server+"/login/mfa/webauthn/begin",
		nil,
	)
	if err != nil {
		t.Fatalf("new begin request: %v", err)
	}
	begin.Header.Set("X-CSRF-Token", pending.csrf)
	resp, err := pending.client.Do(begin)
	if err != nil {
		t.Fatalf("begin assertion: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("begin status = %d, want 200", resp.StatusCode)
	}
	setOfficialAssertionCeremony(t, h, user.ID, handle, credentialID)
	return user, pending, assertion
}

func assertLoginWebAuthnFailureResponse(
	t *testing.T,
	h *authHarness,
	response *http.Response,
	userID int64,
	wantPurpose mfa.ChallengePurpose,
) {
	t.Helper()
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", response.StatusCode)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf(
			"Cache-Control = %q, want no-store",
			response.Header.Get("Cache-Control"),
		)
	}
	if !strings.HasPrefix(
		response.Header.Get("Content-Type"),
		"application/json",
	) {
		t.Fatalf(
			"Content-Type = %q, want application/json",
			response.Header.Get("Content-Type"),
		)
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode JSON error: %v", err)
	}
	if payload.Error != "Unable to verify authentication factor" {
		t.Fatalf("error = %q, want generic MFA error", payload.Error)
	}
	for _, cookie := range response.Cookies() {
		if (cookie.Name == "mfa_pending" || cookie.Name == "mfa_csrf") &&
			cookie.MaxAge < 0 {
			t.Fatalf("unexpectedly cleared pending cookie %q", cookie.Name)
		}
	}
	if attempts := pendingMFAChallengeAttempts(t, h, userID); attempts != 1 {
		t.Fatalf("challenge attempts = %d, want 1", attempts)
	}
	if got := challengePurposeForUser(t, h, userID); got != wantPurpose {
		t.Fatalf("challenge purpose = %q, want %q", got, wantPurpose)
	}
	if sessionCount(t, h, userID) != 0 {
		t.Fatal("failed login assertion created a final session")
	}
	if webauthnCounterUpdates(t, h) != 0 {
		t.Fatal("failed login assertion updated credential counter")
	}
}

func TestSecurity_ReauthWebAuthnAssertionIdentityLoadingFailures(t *testing.T) {
	endpoints := []struct {
		name        string
		finish      bool
		wantPurpose mfa.ChallengePurpose
	}{
		{
			name:        "begin",
			finish:      false,
			wantPurpose: mfa.ChallengePurposeTOTPVerify,
		},
		{
			name:        "finish",
			finish:      true,
			wantPurpose: mfa.ChallengePurposeWebAuthnAuth,
		},
	}

	for _, endpoint := range endpoints {
		for _, tc := range webauthnIdentityFailureCases() {
			t.Run(endpoint.name+"/"+tc.name, func(t *testing.T) {
				runReauthWebAuthnIdentityFailureCase(
					t,
					endpoint.finish,
					endpoint.wantPurpose,
					tc,
				)
			})
		}
	}
}

func runReauthWebAuthnIdentityFailureCase(
	t *testing.T,
	finish bool,
	wantPurpose mfa.ChallengePurpose,
	tc webauthnIdentityFailureCase,
) {
	t.Helper()
	h := newAuthHarness(t)
	current, creds, assertion := setupReauthWebAuthnChallenge(t, h, finish)
	recordWebAuthnCounterUpdates(t, h)

	var injector *queryFailureDBTX
	if tc.disableWebAuthn {
		configureMFA(t, h, mfa.Config{})
	} else {
		injector = &queryFailureDBTX{
			base:   h.repo.DB,
			target: tc.queryTarget,
			failOn: tc.reauthFailOn,
		}
		h.repo.Queries = db.New(injector)
	}

	path := "/settings/security/reauth/webauthn/begin"
	body := ""
	next := h.authHandler.SecurityReauthWebAuthnBegin
	if finish {
		path = "/settings/security/reauth/webauthn/finish"
		body = string(assertion)
		next = h.authHandler.SecurityReauthWebAuthnFinish
	}
	rec := postSecurityJSON(t, h, current, path, body, next, creds)
	h.repo.Queries = db.New(h.repo.DB)

	if injector != nil {
		injector.assertTriggered(t)
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf(
			"Cache-Control = %q, want no-store",
			rec.Header().Get("Cache-Control"),
		)
	}
	if got := strings.TrimSpace(rec.Body.String()); got !=
		"Unable to reauthenticate" {
		t.Fatalf("body = %q, want generic reauth error", got)
	}
	if attempts := pendingMFAChallengeAttempts(
		t,
		h,
		current.user.ID,
	); attempts != 1 {
		t.Fatalf("challenge attempts = %d, want 1", attempts)
	}
	if got := challengePurposeForUser(
		t,
		h,
		current.user.ID,
	); got != wantPurpose {
		t.Fatalf("challenge purpose = %q, want %q", got, wantPurpose)
	}
	after := readSession(t, h, current.sessionToken)
	if after.ReauthenticatedAt.Valid {
		t.Fatal("failed reauth assertion refreshed the session")
	}
	if webauthnCounterUpdates(t, h) != 0 {
		t.Fatal("failed reauth assertion updated credential counter")
	}
}

func setupReauthWebAuthnChallenge(
	t *testing.T,
	h *authHarness,
	promote bool,
) (*authedSession, securityChallengeCredentials, []byte) {
	t.Helper()
	configureMFA(t, h, mfa.Config{WebAuthn: mfa.WebAuthnConfig{
		Enabled: true, Origin: "https://example.org", RPID: "example.org",
	}})
	current := seedSession(t, h.repo, h.server, "admin")
	credentialID, publicKey, assertion := officialUVAssertion(t)
	handle := bytes.Repeat([]byte{1}, 32)
	seedOfficialWebAuthnCredential(
		t,
		h,
		current.user.ID,
		handle,
		credentialID,
		publicKey,
	)
	if _, err := h.repo.DB.ExecContext(
		context.Background(),
		"UPDATE sessions SET reauthenticated_at = NULL WHERE id = ?",
		current.sessionToken,
	); err != nil {
		t.Fatalf("expire reauthentication freshness: %v", err)
	}
	challenges := mfa.NewChallengeService(
		mfa.ChallengeServiceConfig{Repository: h.repo},
	)
	pending, err := challenges.Issue(context.Background(), mfa.ChallengeIssue{
		UserID:    current.user.ID,
		SessionID: current.sessionToken,
		Purpose:   mfa.ChallengePurposeTOTPVerify,
	})
	if err != nil {
		t.Fatalf("issue reauth challenge: %v", err)
	}
	creds := securityChallengeCredentials{
		token: pending.Token,
		csrf:  pending.CSRF,
	}
	if !promote {
		return current, creds, assertion
	}
	begin := postSecurityJSON(
		t,
		h,
		current,
		"/settings/security/reauth/webauthn/begin",
		"",
		h.authHandler.SecurityReauthWebAuthnBegin,
		creds,
	)
	if begin.Code != http.StatusOK {
		t.Fatalf("reauth begin status = %d, want 200", begin.Code)
	}
	setOfficialAssertionCeremony(t, h, current.user.ID, handle, credentialID)
	return current, creds, assertion
}

func TestWebAuthn_AssertionFinishReadsFreshCredentialsAfterBegin(t *testing.T) {
	t.Run("login", func(t *testing.T) {
		h := newAuthHarness(t)
		user, pending, assertion := setupLoginWebAuthnChallenge(t, h, true)
		mutateStoredWebAuthnPublicKey(t, h, user.ID)
		recordWebAuthnCounterUpdates(t, h)

		response := finishWebAuthnLogin(t, h, webauthnLoginFixture{
			pending:   pending,
			assertion: assertion,
		})
		defer response.Body.Close()

		assertLoginWebAuthnFailureResponse(
			t,
			h,
			response,
			user.ID,
			mfa.ChallengePurposeWebAuthnAuth,
		)
	})

	t.Run("reauthentication", func(t *testing.T) {
		h := newAuthHarness(t)
		current, creds, assertion := setupReauthWebAuthnChallenge(t, h, true)
		mutateStoredWebAuthnPublicKey(t, h, current.user.ID)
		recordWebAuthnCounterUpdates(t, h)

		rec := postSecurityJSON(
			t,
			h,
			current,
			"/settings/security/reauth/webauthn/finish",
			string(assertion),
			h.authHandler.SecurityReauthWebAuthnFinish,
			creds,
		)

		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf(
				"Cache-Control = %q, want no-store",
				rec.Header().Get("Cache-Control"),
			)
		}
		if attempts := pendingMFAChallengeAttempts(
			t,
			h,
			current.user.ID,
		); attempts != 1 {
			t.Fatalf("challenge attempts = %d, want 1", attempts)
		}
		after := readSession(t, h, current.sessionToken)
		if after.ReauthenticatedAt.Valid {
			t.Fatal("mutated credential still refreshed reauthentication")
		}
		if webauthnCounterUpdates(t, h) != 0 {
			t.Fatal("mutated credential updated counter")
		}
	})
}

func seedOfficialWebAuthnCredential(
	t *testing.T,
	h *authHarness,
	userID int64,
	handle, credentialID, publicKey []byte,
) {
	t.Helper()
	if _, err := h.repo.Queries.CreateWebAuthnUser(
		context.Background(),
		db.CreateWebAuthnUserParams{
			UserID:     userID,
			RpID:       "example.org",
			UserHandle: handle,
		},
	); err != nil {
		t.Fatalf("create WebAuthn identity: %v", err)
	}
	if _, err := h.repo.Queries.CreateWebAuthnCredential(
		context.Background(),
		db.CreateWebAuthnCredentialParams{
			CredentialID:   credentialID,
			UserID:         userID,
			Name:           "test credential",
			PublicKey:      publicKey,
			TransportsJson: "[]",
			Flags: int64(
				protocol.FlagUserPresent |
					protocol.FlagUserVerified |
					protocol.FlagBackupEligible |
					protocol.FlagBackupState,
			),
			AttestationType:   "none",
			AttestationFormat: "none",
		},
	); err != nil {
		t.Fatalf("create WebAuthn credential: %v", err)
	}
}

func setOfficialAssertionCeremony(
	t *testing.T,
	h *authHarness,
	userID int64,
	handle, credentialID []byte,
) {
	t.Helper()
	session := webauthn.SessionData{
		RelyingPartyID:       "example.org",
		Challenge:            "7x3rpW3OSPZ0pEfM9juVmSWM6HZI5cOW8u8ModpGDjs",
		UserID:               handle,
		AllowedCredentialIDs: [][]byte{credentialID},
		UserVerification:     protocol.VerificationRequired,
	}
	ceremony, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal assertion ceremony: %v", err)
	}
	if _, err := h.repo.DB.ExecContext(
		context.Background(),
		"UPDATE mfa_challenges SET ceremony_json = ? WHERE user_id = ?",
		string(ceremony),
		userID,
	); err != nil {
		t.Fatalf("replace assertion ceremony: %v", err)
	}
}

func mutateStoredWebAuthnPublicKey(
	t *testing.T,
	h *authHarness,
	userID int64,
) {
	t.Helper()
	if _, err := h.repo.DB.ExecContext(
		context.Background(),
		"UPDATE webauthn_credentials SET public_key = ? WHERE user_id = ?",
		[]byte("mutated-public-key"),
		userID,
	); err != nil {
		t.Fatalf("mutate stored credential public key: %v", err)
	}
}

func challengePurposeForUser(
	t *testing.T,
	h *authHarness,
	userID int64,
) mfa.ChallengePurpose {
	t.Helper()
	var purpose string
	if err := h.repo.DB.QueryRowContext(
		context.Background(),
		"SELECT purpose FROM mfa_challenges WHERE user_id = ?",
		userID,
	).Scan(&purpose); err != nil {
		t.Fatalf("load challenge purpose: %v", err)
	}
	return mfa.ChallengePurpose(purpose)
}

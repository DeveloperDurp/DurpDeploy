package mfa

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func (s *FactorStore) RegenerateRecovery(
	ctx context.Context,
	sourceSessionID string,
	issue auth.BrowserSessionIssue,
) ([]string, db.Session, error) {
	var codes []string
	var replacement db.Session
	err := s.repo.WithTx(ctx, func(queries *db.Queries) error {
		userID := issue.UserID
		if err := s.lockUser(ctx, queries, userID); err != nil {
			return err
		}
		// Keep the user lock first. Logout can delete the session directly.
		locked, err := queries.LockSessionForUser(ctx,
			db.LockSessionForUserParams{ID: sourceSessionID, UserID: userID},
		)
		if err != nil || locked != 1 {
			return ErrMFAFactorOperation
		}
		factors, err := queries.CountMFAFactors(ctx, userID)
		if err != nil {
			return err
		}
		if factors == 0 {
			return ErrMFAFactorRequired
		}
		current, err := queries.GetSession(ctx, db.GetSessionParams{
			ID: sourceSessionID, ExpiresAt: time.Now().Unix(),
		})
		if err != nil || !auth.IsRecentlyAuthenticated(&db.Session{
			ReauthenticatedAt: current.ReauthenticatedAt,
		}) {
			return ErrMFAFactorOperation
		}
		codes, err = s.replaceRecoveryCodes(ctx, queries, userID)
		if err != nil {
			return err
		}
		if err := s.invalidateBrowserAuth(ctx, queries, userID); err != nil {
			return err
		}
		replacement, err = auth.IssueBrowserSessionWith(ctx, queries, issue)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrMFAFactorRequired) {
			return nil, db.Session{}, ErrMFAFactorRequired
		}
		return nil, db.Session{}, ErrMFAFactorOperation
	}
	issue.Audit(replacement)
	return codes, replacement, nil
}

func (s *FactorStore) replaceRecoveryCodes(
	ctx context.Context,
	queries *db.Queries,
	userID int64,
) ([]string, error) {
	codes, err := GenerateRecoveryCodes(s.recoveryRandom)
	if err != nil {
		return nil, err
	}
	if err := queries.DeleteRecoveryCodesByUserID(ctx, userID); err != nil {
		return nil, err
	}
	for _, code := range codes {
		hash, err := HashRecoveryCode(code)
		if err != nil {
			return nil, err
		}
		if _, err := queries.CreateRecoveryCode(
			ctx,
			db.CreateRecoveryCodeParams{
				ID: hex.EncodeToString(
					hash[:],
				), UserID: userID, CodeHash: hash[:],
			},
		); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

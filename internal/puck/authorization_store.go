package puck

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type RepoObject struct {
	ActionType, Repo, Tag, HeadSHA, Target string
	PullRequest                            int
}

func (s *Store) ClaimAuthorization(ctx context.Context, assistantID, authorizationID string, object RepoObject, claimToken, tool string) error {
	var status, ruleID string
	var usedAt sql.NullString
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT status,rule_id,used_at,expires_at_ms FROM authorizations WHERE id=? AND assistant_id=?`, authorizationID, assistantID).Scan(&status, &ruleID, &usedAt, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAuthorizationConsumed
	}
	if err != nil {
		return err
	}
	now := s.now().UTC()
	switch status {
	case "used":
		return AuthorizationCodedError{Code: "AUTHORIZATION_USED"}
	case "expired":
		var ruleExists int
		if ruleID != "" {
			_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM authorization_rules WHERE id=?`, ruleID).Scan(&ruleExists)
		}
		if ruleID != "" && ruleExists == 0 {
			return AuthorizationCodedError{Code: "AUTHORIZATION_REVOKED"}
		}
		return AuthorizationCodedError{Code: "AUTHORIZATION_EXPIRED"}
	case "rejected":
		return ErrAuthorizationRejected
	}
	if status != "approved" || usedAt.Valid {
		return ErrAuthorizationConsumed
	}
	if expires <= now.UnixMilli() {
		return AuthorizationCodedError{Code: "AUTHORIZATION_EXPIRED"}
	}
	result, err := s.db.ExecContext(ctx, `UPDATE authorizations SET status='used',used_at=?,used_at_ms=?,claim_token=?,claimed_tool=?
		WHERE id=? AND assistant_id=? AND status='approved' AND used_at IS NULL AND expires_at_ms>?
		AND action_type=? AND repo=? AND pull_request=? AND tag=? AND head_sha=? AND target=?
		AND (rule_id='' OR EXISTS(SELECT 1 FROM authorization_rules r WHERE r.id=authorizations.rule_id))`, nowText(now), now.UnixMilli(), claimToken, tool, authorizationID, assistantID, now.UnixMilli(), object.ActionType, object.Repo, object.PullRequest, object.Tag, object.HeadSHA, object.Target)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected == 1 {
		s.markChanged()
		return nil
	}
	var currentStatus, currentRule string
	var currentObject RepoObject
	var currentExpires int64
	if err := s.db.QueryRowContext(ctx, `SELECT status,rule_id,action_type,repo,pull_request,tag,head_sha,target,expires_at_ms FROM authorizations WHERE id=? AND assistant_id=?`, authorizationID, assistantID).Scan(&currentStatus, &currentRule, &currentObject.ActionType, &currentObject.Repo, &currentObject.PullRequest, &currentObject.Tag, &currentObject.HeadSHA, &currentObject.Target, &currentExpires); err != nil {
		return ErrAuthorizationMismatch
	}
	if currentStatus == "used" {
		return AuthorizationCodedError{Code: "AUTHORIZATION_USED"}
	}
	if currentStatus == "expired" {
		var ruleExists int
		if currentRule != "" {
			_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM authorization_rules WHERE id=?`, currentRule).Scan(&ruleExists)
		}
		if currentRule != "" && ruleExists == 0 {
			return AuthorizationCodedError{Code: "AUTHORIZATION_REVOKED"}
		}
		return AuthorizationCodedError{Code: "AUTHORIZATION_EXPIRED"}
	}
	if currentExpires <= now.UnixMilli() {
		return AuthorizationCodedError{Code: "AUTHORIZATION_EXPIRED"}
	}
	return ErrAuthorizationMismatch
}

func ReleaseAllowed(code string) bool {
	switch code {
	case "DEVICE_OFFLINE", "PROTOCOL_UNSUPPORTED", "EXECUTION_POLICY_UNENFORCEABLE", "UNAUTHORIZED", "RECURSION_DENIED", "OVERLOADED":
		return true
	default:
		return false
	}
}

func (s *Store) ReleaseAuthorization(ctx context.Context, assistantID, authorizationID, claimToken string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE authorizations SET status=CASE WHEN expires_at_ms>? AND (rule_id='' OR EXISTS(SELECT 1 FROM authorization_rules r WHERE r.id=authorizations.rule_id)) THEN 'approved' ELSE 'expired' END,
		used_at=NULL,used_at_ms=NULL,claim_token='',claimed_tool='' WHERE id=? AND assistant_id=? AND status='used' AND claim_token=?`, now.UnixMilli(), authorizationID, assistantID, claimToken)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrAuthorizationConsumed
	}
	s.markChanged()
	return nil
}

func (s *Store) ExpireAuthorization(ctx context.Context, assistantID, authorizationID string, now time.Time, reason string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE authorizations SET status='expired',decision='expired',decided_at=? WHERE id=? AND assistant_id=? AND status IN ('pending','approved') AND expires_at_ms<=?`, nowText(now), authorizationID, assistantID, now.UnixMilli())
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrAuthorizationConsumed
	}
	s.markChanged()
	return nil
}

func (s *Store) SetAuthorizationClaimUsed(ctx context.Context, assistantID, authorizationID string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE authorizations SET status='used',used_at=?,used_at_ms=? WHERE id=? AND assistant_id=? AND b7=1 AND status='approved'`, nowText(now), now.UnixMilli(), authorizationID, assistantID)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrAuthorizationConsumed
	}
	s.markChanged()
	return nil
}

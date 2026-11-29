package puck

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

var (
	ErrActionChanged             = errors.New("authorization action changed")
	ErrAuthorizationExpired      = errors.New("authorization expired")
	ErrAuthorizationConsumed     = errors.New("authorization already consumed")
	ErrAuthorizationRejected     = errors.New("authorization rejected")
	ErrAuthorizationScopeInvalid = errors.New("authorization scope invalid")
	ErrAuthorizationMismatch     = errors.New("authorization object mismatch")
	ErrAuthorizationRevoked      = errors.New("authorization rule revoked")
)

type AuthorizationCodedError struct{ Code string }

func (e AuthorizationCodedError) Error() string { return e.Code }

func (e AuthorizationCodedError) AuthorizationCode() string { return e.Code }

func (e AuthorizationCodedError) Is(target error) bool {
	switch target {
	case ErrAuthorizationConsumed:
		return e.Code == "AUTHORIZATION_USED"
	case ErrAuthorizationExpired:
		return e.Code == "AUTHORIZATION_EXPIRED"
	case ErrAuthorizationRevoked:
		return e.Code == "AUTHORIZATION_REVOKED"
	default:
		return false
	}
}

const (
	authorizationPendingTTL = 30 * time.Minute
	authorizationUseTTL     = 30 * time.Minute
)

type FrozenAction struct {
	Tool            string          `json:"tool"`
	SourceMessageID string          `json:"sourceMessageId,omitempty"`
	ActionType      string          `json:"actionType,omitempty"`
	DeviceID        string          `json:"deviceId,omitempty"`
	CWD             string          `json:"cwd,omitempty"`
	Arguments       json.RawMessage `json:"arguments"`
	Repo            string          `json:"repo,omitempty"`
	PullRequest     int             `json:"pullRequest,omitempty"`
	HeadSHA         string          `json:"headSha,omitempty"`
	Tag             string          `json:"tag,omitempty"`
	Target          string          `json:"target,omitempty"`
	Kind            string          `json:"kind,omitempty"`
	B7              bool            `json:"b7,omitempty"`
	RejectOnly      bool            `json:"rejectOnly,omitempty"`
	Notice          string          `json:"notice,omitempty"`
	GroupID         string          `json:"groupId,omitempty"`
	ChainKey        string          `json:"chainKey,omitempty"`
	GroupMessageID  string          `json:"groupMessageId,omitempty"`
	AuthorizationID string          `json:"authorizationId,omitempty"`
}

type AuthorizationService struct {
	store *Store
	now   func() time.Time
}

func NewAuthorizationService(store *Store) *AuthorizationService {
	return &AuthorizationService{store: store, now: store.now}
}

func HashAction(action FrozenAction) string {
	var arguments any
	if json.Unmarshal(action.Arguments, &arguments) != nil {
		arguments = string(action.Arguments)
	}
	canonical, _ := json.Marshal(struct {
		Tool, ActionType, DeviceID, CWD string
		Arguments                       any
		Repo, HeadSHA, Tag, Target      string
		PullRequest                     int
		B7                              bool
	}{action.Tool, action.ActionType, action.DeviceID, action.CWD, arguments, action.Repo, action.HeadSHA, action.Tag, action.Target, action.PullRequest, action.B7})
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:])
}

func (s *AuthorizationService) Request(ctx context.Context, assistantID string, action FrozenAction, rules []string, lifetime time.Duration) (Authorization, error) {
	if lifetime <= 0 {
		lifetime = 30 * time.Minute
	}
	if action.SourceMessageID != "" {
		var existingID string
		actionHash := HashAction(action)
		err := s.store.db.QueryRowContext(ctx, `SELECT id FROM authorizations WHERE assistant_id=? AND source_message_id=? AND action_hash=? AND status='pending'`, assistantID, action.SourceMessageID, actionHash).Scan(&existingID)
		if err == nil {
			existing, err := s.store.Authorization(ctx, assistantID, existingID)
			if err != nil {
				return Authorization{}, err
			}
			if s.now().UnixMilli() < existing.ExpiresAtMS {
				return existing, nil
			}
			tx, err := s.store.db.BeginTx(ctx, nil)
			if err != nil {
				return Authorization{}, err
			}
			err = expireAuthorizationTx(ctx, tx, s.store, existing, s.now(), "")
			if err == nil {
				err = tx.Commit()
			} else {
				_ = tx.Rollback()
			}
			if err != nil && !errors.Is(err, ErrAuthorizationConsumed) {
				return Authorization{}, err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return Authorization{}, err
		}
	}
	actionJSON, err := json.Marshal(action)
	if err != nil {
		return Authorization{}, err
	}
	rulesJSON, err := json.Marshal(rules)
	if err != nil {
		return Authorization{}, err
	}
	authorization := Authorization{ID: randomID("auth"), AssistantID: assistantID, SourceMessageID: action.SourceMessageID, ActionJSON: string(actionJSON), ActionHash: HashAction(action), RulesHit: string(rulesJSON), Status: "pending", ExpiresAt: s.now().Add(lifetime), Kind: "execution", IssuedBy: "card", ActionType: action.ActionType, Repo: action.Repo, PullRequest: action.PullRequest, HeadSHA: action.HeadSHA, Tag: action.Tag, Target: action.Target, B7: action.B7, GroupID: action.GroupID, ChainKey: action.ChainKey, GroupMessageID: action.GroupMessageID}
	if action.Tool == "request_authorization" {
		authorization.Kind = "decision"
	}
	if action.Kind != "" {
		authorization.Kind = action.Kind
	}
	authorization.ExpiresAtMS = authorization.ExpiresAt.UnixMilli()
	authorization.RejectOnly = action.RejectOnly
	if err := s.store.InsertAuthorization(ctx, authorization); err != nil {
		return Authorization{}, err
	}
	return authorization, nil
}

func (s *AuthorizationService) Decide(ctx context.Context, assistantID, authorizationID, decision, actionHash string) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var storedHash, status, expires, actionJSON string
	var b7 int
	if err := tx.QueryRowContext(ctx, `SELECT action_hash,status,expires_at,action_json,b7 FROM authorizations WHERE assistant_id=? AND id=?`, assistantID, authorizationID).Scan(&storedHash, &status, &expires, &actionJSON, &b7); err != nil {
		return err
	}
	if storedHash != actionHash {
		return ErrActionChanged
	}
	if status != "pending" {
		return ErrAuthorizationConsumed
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil || !s.now().Before(expiresAt) {
		_, _ = tx.ExecContext(ctx, `UPDATE authorizations SET status='expired',decided_at=? WHERE id=? AND status='pending'`, nowText(s.now()), authorizationID)
		_ = tx.Commit()
		return ErrAuthorizationExpired
	}
	status = "approved"
	if decision == "reject" {
		status = "rejected"
	} else if decision == "approve_always" {
		var action FrozenAction
		if json.Unmarshal([]byte(actionJSON), &action) != nil || !validAuthorizationScope(action) || b7 != 0 {
			return ErrAuthorizationScopeInvalid
		}
		deviceID, cwd := action.DeviceID, action.CWD
		if strings.HasPrefix(action.ActionType, "repo:") {
			deviceID, cwd = "", ""
		} else {
			cwd = filepath.Clean(cwd)
		}
		var brainHost string
		_ = tx.QueryRowContext(ctx, `SELECT brain_device_id FROM assistants WHERE id=?`, assistantID).Scan(&brainHost)
		_, err := tx.ExecContext(ctx, `INSERT INTO authorization_rules(id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at) VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(assistant_id,action_type,device_id,cwd_root,repo) DO NOTHING`, randomID("rule"), assistantID, action.ActionType, deviceID, cwd, action.Repo, brainHost, nowText(s.now()))
		if err != nil {
			return err
		}
	} else if decision != "approve_once" {
		return errors.New("invalid authorization decision")
	}
	result, err := tx.ExecContext(ctx, `UPDATE authorizations SET status=?,decision=?,decided_at=?,approved_at=CASE WHEN ?='approved' THEN ? ELSE approved_at END,expires_at_ms=CASE WHEN ?='approved' THEN ? ELSE expires_at_ms END WHERE assistant_id=? AND id=? AND status='pending' AND action_hash=? AND expires_at_ms>?`, status, decision, nowText(s.now()), status, nowText(s.now()), status, s.now().Add(authorizationUseTTL).UnixMilli(), assistantID, authorizationID, actionHash, s.now().UnixMilli())
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return ErrAuthorizationConsumed
	}
	return tx.Commit()
}

func validAuthorizationScope(action FrozenAction) bool {
	if strings.HasPrefix(action.ActionType, "repo:") {
		reference, err := toolcontract.NormalizeRepo(action.Repo)
		return err == nil && reference.Repo != "" && action.DeviceID == "" && action.CWD == ""
	}
	cwd := filepath.Clean(strings.TrimSpace(action.CWD))
	return strings.TrimSpace(action.ActionType) != "" && len(action.ActionType) <= 256 && strings.TrimSpace(action.DeviceID) != "" && len(action.DeviceID) <= 128 && filepath.IsAbs(cwd) && cwd != string(filepath.Separator)
}

func (s *AuthorizationService) Consume(ctx context.Context, assistantID, authorizationID string) (FrozenAction, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return FrozenAction{}, err
	}
	defer tx.Rollback()
	var actionJSON, status string
	if err := tx.QueryRowContext(ctx, `SELECT action_json,status FROM authorizations WHERE assistant_id=? AND id=?`, assistantID, authorizationID).Scan(&actionJSON, &status); err != nil {
		return FrozenAction{}, err
	}
	if status == "rejected" {
		return FrozenAction{}, ErrAuthorizationRejected
	}
	if status != "approved" {
		return FrozenAction{}, ErrAuthorizationConsumed
	}
	result, err := tx.ExecContext(ctx, `UPDATE authorizations SET status='used',used_at=?,used_at_ms=? WHERE assistant_id=? AND id=? AND status='approved' AND used_at IS NULL AND expires_at_ms>?`, nowText(s.now()), s.now().UnixMilli(), assistantID, authorizationID, s.now().UnixMilli())
	if err != nil {
		return FrozenAction{}, err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return FrozenAction{}, ErrAuthorizationConsumed
	}
	var action FrozenAction
	if err := json.Unmarshal([]byte(actionJSON), &action); err != nil {
		return FrozenAction{}, err
	}
	return action, tx.Commit()
}

func (s *AuthorizationService) IssueRuleAuthorization(ctx context.Context, assistantID, ruleID string, object RepoObject, action FrozenAction) (Authorization, error) {
	var exists int
	if err := s.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM authorization_rules WHERE id=? AND assistant_id=? AND action_type=? AND repo=?`, ruleID, assistantID, object.ActionType, object.Repo).Scan(&exists); err != nil {
		return Authorization{}, err
	}
	if exists != 1 {
		return Authorization{}, sql.ErrNoRows
	}
	action.ActionType, action.Repo, action.PullRequest, action.HeadSHA, action.Tag, action.Target = object.ActionType, object.Repo, object.PullRequest, object.HeadSHA, object.Tag, object.Target
	actionJSON, _ := json.Marshal(action)
	now := s.now()
	a := Authorization{ID: randomID("auth"), AssistantID: assistantID, SourceMessageID: action.SourceMessageID, ActionJSON: string(actionJSON), ActionHash: HashAction(action), RulesHit: `["B7"]`, Status: "approved", Kind: "decision", IssuedBy: "rule", RuleID: ruleID, Decision: "rule", ActionType: object.ActionType, Repo: object.Repo, PullRequest: object.PullRequest, HeadSHA: object.HeadSHA, Tag: object.Tag, Target: object.Target, GroupID: action.GroupID, ChainKey: action.ChainKey, GroupMessageID: action.GroupMessageID, ExpiresAt: now.Add(authorizationUseTTL), ExpiresAtMS: now.Add(authorizationUseTTL).UnixMilli()}
	approved := now
	a.ApprovedAt = &approved
	if err := s.store.InsertAuthorization(ctx, a); err != nil {
		return Authorization{}, err
	}
	return a, nil
}

func ActorCanDecideAuthorization(actor string) bool { return actor == "user" }

func randomID(prefix string) string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		panic("cryptographic randomness unavailable")
	}
	return prefix + "_" + hex.EncodeToString(bytes[:])
}

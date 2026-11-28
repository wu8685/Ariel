package puck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

type policyFixture struct {
	root   string
	module *Module
	bridge *fakeModuleBridge
	id     string
	clock  *fixtureWakeClock
}

func newPolicyFixture(t *testing.T, permission string) policyFixture {
	t.Helper()
	bridge := &fakeModuleBridge{}
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	root := t.TempDir()
	module, err := NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	module.setBrainReadyForTest(false)
	module.advanceAuthorizationClockForTest = func() { clock.advance(clock.Now().Add(authorizationUseTTL + time.Millisecond)) }
	enforceable := true
	bridge.executionPolicy = &enforceable
	t.Cleanup(func() { _ = module.Close() })
	ctx := context.Background()
	assistant := Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "agent-managed", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready", AllowedScope: `{"exec-a":["/work"]}`, Policy: `{"permissionMode":"ask"}`}
	if err := module.store.CreateAssistant(ctx, assistant); err != nil {
		t.Fatal(err)
	}
	if permission == "full" {
		_, err = module.store.db.Exec(`UPDATE assistants SET policy='{"permissionMode":"full"}' WHERE id=?`, assistant.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	return policyFixture{root: root, module: module, bridge: bridge, id: assistant.ID, clock: clock}
}

func (f policyFixture) authorize(t *testing.T, raw string) (string, error) {
	t.Helper()
	return toolBackend{module: f.module}.Authorize(context.Background(), f.id, pucktools.Action{Tool: "request_authorization", SourceMessageID: "source-a", Arguments: json.RawMessage(raw)})
}

func (f policyFixture) pendingDecision(t *testing.T, actionType string) string {
	t.Helper()
	service := NewAuthorizationService(f.module.store)
	service.now = f.clock.Now
	auth, err := service.Request(context.Background(), f.id, FrozenAction{Tool: "request_authorization", ActionType: actionType, DeviceID: "exec-a", CWD: "/work", Arguments: json.RawMessage(`{"action":"deploy","reason":"fixture","deviceId":"exec-a","cwd":"/work"}`)}, []string{"B5"}, authorizationPendingTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.module.store.UpsertMessage(context.Background(), Message{ID: "authorization-card:" + auth.ID, AssistantID: f.id, Role: "assistant", Kind: "authorization", CardJSON: `{"cardState":"pending"}`}); err != nil {
		t.Fatal(err)
	}
	return auth.ID
}

func (f policyFixture) decide(raw string) error {
	response := f.module.decideAuthorization(context.Background(), json.RawMessage(raw))
	if response.Error != nil {
		return errors.New(response.Error.Code)
	}
	return nil
}

func (f policyFixture) decideJSON(raw json.RawMessage) error {
	response := f.module.decideAuthorization(context.Background(), raw)
	if response.Error != nil {
		return errors.New(response.Error.Code)
	}
	return nil
}

func (f policyFixture) wakeCount(t *testing.T, suffix string) int {
	t.Helper()
	var count int
	if err := f.module.store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE assistant_id=? AND task_key LIKE ?`, f.id, "authorization:%:"+suffix).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func Test0152P2FrozenActionHashChecked(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if _, err := fixture.module.store.db.Exec(`UPDATE authorizations SET action_json=json_set(action_json,'$.repo','owner/changed') WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err == nil {
		t.Fatal("modified frozen action was approved")
	}
	stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, id)
	if err != nil || stored.Status != "pending" || fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("failed hash validation changed authorization state")
	}
}

func Test0152P2RepoActionAlwaysCardsWithoutRule(t *testing.T) {
	for _, permission := range []string{"ask", "full"} {
		t.Run(permission, func(t *testing.T) {
			fixture := newPolicyFixture(t, permission)
			for _, raw := range []string{
				`{"action":"squash_merge","reason":"fixture","repo":"Owner/Repo","pullRequest":27,"headSha":"` + fixtureSHA + `"}`,
				`{"action":"create_tag","reason":"fixture","repo":"owner/repo","tag":"v1","target":"` + fixtureSHA + `"}`,
			} {
				id, err := fixture.authorize(t, raw)
				if !errors.Is(err, pucktools.ErrAuthorizationRequired) || id == "" {
					t.Fatalf("authorize=%s err=%v", id, err)
				}
			}
			var cards, notices int
			if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE kind='authorization'`).Scan(&cards); err != nil || cards != 2 {
				t.Fatalf("cards=%d err=%v", cards, err)
			}
			if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE kind='notice'`).Scan(&notices); err != nil || notices != 0 {
				t.Fatalf("auto notices=%d err=%v", notices, err)
			}
		})
	}
}

func Test0152P2RepoRuleMatchesBotActionRepoOnly(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	first, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"Owner/Repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if err == nil {
		t.Fatal("first request did not require a card")
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": first, "decision": "approve_always"})); err != nil {
		t.Fatal(err)
	}
	var device, cwd, host string
	if err := fixture.module.store.db.QueryRow(`SELECT device_id,cwd_root,host FROM authorization_rules WHERE assistant_id=?`, fixture.id).Scan(&device, &cwd, &host); err != nil || device != "" || cwd != "" || host != "brain-a" {
		t.Fatalf("rule scope=%q %q %q err=%v", device, cwd, host, err)
	}
	fixture.module.clearPending(fixture.id)
	second, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"https://github.com/owner/repo.git/","pullRequest":28,"headSha":"`+fixtureSHA+`"}`)
	if err != nil || second == "" {
		t.Fatalf("second=%s err=%v", second, err)
	}
	var status, issuedBy string
	if err := fixture.module.store.db.QueryRow(`SELECT status,issued_by FROM authorizations WHERE id=?`, second).Scan(&status, &issuedBy); err != nil || status != "approved" || issuedBy != "rule" {
		t.Fatalf("second auth=%s %s err=%v", status, issuedBy, err)
	}
	fixture.module.clearPending(fixture.id)
	for _, raw := range []string{
		`{"action":"squash_merge","reason":"fixture","repo":"owner/other","pullRequest":27,"headSha":"` + fixtureSHA + `"}`,
		`{"action":"create_tag","reason":"fixture","repo":"owner/repo","tag":"v1","target":"` + fixtureSHA + `"}`,
	} {
		if _, err := fixture.authorize(t, raw); !errors.Is(err, pucktools.ErrAuthorizationRequired) {
			t.Errorf("different action/repo err=%v", err)
		}
	}
	if err := fixture.module.store.CreateAssistant(context.Background(), Assistant{ID: "assistant-b", Name: "Other", BrainDeviceID: "brain-a", BrainCWD: "agent-managed", ToolsetVersion: 15, Status: "ready", Policy: `{"permissionMode":"full"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := (toolBackend{module: fixture.module}).Authorize(context.Background(), "assistant-b", pucktools.Action{Tool: "request_authorization", Arguments: json.RawMessage(`{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"` + fixtureSHA + `"}`)}); !errors.Is(err, pucktools.ErrAuthorizationRequired) {
		t.Errorf("different Bot err=%v", err)
	}
	if err := fixture.module.store.RevokeAuthorizationRule(context.Background(), fixture.id, mustRuleID(t, fixture.module.store, fixture.id)); err != nil {
		t.Fatal(err)
	}
	fixture.module.clearPending(fixture.id)
	if _, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":29,"headSha":"`+fixtureSHA+`"}`); !errors.Is(err, pucktools.ErrAuthorizationRequired) {
		t.Errorf("revoke err=%v", err)
	}
}

func mustRuleID(t *testing.T, store *Store, assistant string) string {
	t.Helper()
	var id string
	if err := store.db.QueryRow(`SELECT id FROM authorization_rules WHERE assistant_id=?`, assistant).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func Test0152P2LegacyCWDRuleNeverApprovesRepoAction(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	if _, err := fixture.module.store.UpsertAuthorizationRule(context.Background(), AuthorizationRule{AssistantID: fixture.id, ActionType: "request_authorization:squash_merge", DeviceID: "exec-a", CWD: "/work"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`","deviceId":"exec-a","cwd":"/work"}`); !errors.Is(err, pucktools.ErrAuthorizationRequired) {
		t.Fatalf("legacy rule approved repo action: %v", err)
	}
}

func Test0152P2ActionWhitelistExactMatch(t *testing.T) {
	for _, action := range []string{"merge", "merge_pr", "merge_pull_request", "pr_merge", "gh_pr_merge", "squash", "rebase_merge", "rebase", "tag", "git_tag", "push_tag", "release", "create_release", "gh_release_create"} {
		var repoErr *toolcontract.RepoError
		if _, err := toolcontract.NormalizeRepoAction(action); !errors.As(err, &repoErr) || repoErr.Code != "REPO_ACTION_UNSUPPORTED" {
			t.Errorf("alias %s err=%v", action, err)
		}
	}
	for _, action := range []string{"emergency_stop", "deploy_to_staging", "format", "stagger"} {
		if normalized, err := toolcontract.NormalizeRepoAction(action); err != nil || normalized != "" {
			t.Errorf("ordinary action %s=%q err=%v", action, normalized, err)
		}
	}
	for _, action := range []string{"Squash Merge", "squash-merge", "create-tag"} {
		if normalized, err := toolcontract.NormalizeRepoAction(action); err != nil || normalized == "" {
			t.Errorf("canonical action %s=%q err=%v", action, normalized, err)
		}
	}
}

func Test0152P2LegacyRulesStillAutoApprove(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	for _, action := range []string{"start_task", "send_turn", "request_authorization:deploy"} {
		if _, err := fixture.module.store.UpsertAuthorizationRule(context.Background(), AuthorizationRule{AssistantID: fixture.id, ActionType: action, DeviceID: "exec-a", CWD: "/work"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, call := range []pucktools.Action{
		{Tool: "start_task", Arguments: json.RawMessage(`{"deviceId":"exec-a","cwd":"/work","goal":"g","prompt":"ordinary"}`)},
		{Tool: "send_turn", Arguments: json.RawMessage(`{"deviceId":"exec-a","threadId":"thread","cwd":"/work","text":"ordinary"}`)},
		{Tool: "request_authorization", Arguments: json.RawMessage(`{"action":"deploy","reason":"x","deviceId":"exec-a","cwd":"/work"}`)},
	} {
		if id, err := (toolBackend{module: fixture.module}).Authorize(context.Background(), fixture.id, call); err != nil || id != "" {
			t.Errorf("tool=%s id=%s err=%v", call.Tool, id, err)
		}
	}
}

func Test0152P2SameTurnTwoActionsTwoCards(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	first, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if err == nil {
		t.Fatal("missing first card")
	}
	second, err := fixture.authorize(t, `{"action":"create_tag","reason":"fixture","repo":"owner/repo","tag":"v1","target":"`+fixtureSHA+`"}`)
	if err == nil || second == first {
		t.Fatalf("second=%s err=%v", second, err)
	}
	repeat, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if repeat != first {
		t.Fatalf("repeat=%s first=%s err=%v", repeat, first, err)
	}
	var count int
	if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM authorizations WHERE source_message_id='source-a' AND status='pending'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("count=%d err=%v", count, err)
	}
	t.Run("expired_pending_is_finalized_before_replacement", func(t *testing.T) {
		service := NewAuthorizationService(fixture.module.store)
		action := FrozenAction{Tool: "request_authorization", SourceMessageID: "lazy-source", ActionType: "request_authorization:deploy", Arguments: json.RawMessage(`{}`)}
		auth, err := service.Request(context.Background(), fixture.id, action, []string{"B5"}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if auth.ExpiresAtMS != fixture.clock.Now().Add(time.Minute).UnixMilli() {
			t.Fatal("request ignored the injected clock")
		}
		fixture.module.wakeMu.Lock()
		fixture.clock.advance(auth.ExpiresAt)
		replacement, err := service.Request(context.Background(), fixture.id, action, []string{"B5"}, time.Minute)
		fixture.module.wakeMu.Unlock()
		if err != nil || replacement.ID == auth.ID {
			t.Fatalf("replacement err=%v same=%t", err, replacement.ID == auth.ID)
		}
		stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, auth.ID)
		if err != nil || stored.Status != "expired" || stored.Decision != "expired" {
			t.Fatalf("expired pending was not finalized: status=%s decision=%s err=%v", stored.Status, stored.Decision, err)
		}
		if _, err := fixture.module.store.BrainWakeByTask(context.Background(), fixture.id, "authorization:"+auth.ID+":expired"); err != nil {
			t.Fatal("lazy expiry lost its decision wake")
		}
	})
}

func Test0152P2DecisionWakesBrainExactlyOnce(t *testing.T) {
	for _, decision := range []string{"approve_once", "approve_always", "reject", "expired"} {
		t.Run(decision, func(t *testing.T) {
			fixture := newPolicyFixture(t, "ask")
			id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
			if decision == "expired" {
				fixture.clock.advance(fixture.clock.Now().Add(31 * time.Minute))
				if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": decision})); err != nil {
				t.Fatal(err)
			}
			want := decision
			if decision == "approve_always" {
				want = "approve_always"
			}
			if got := fixture.wakeCount(t, want); got != 1 {
				t.Fatalf("wake count=%d", got)
			}
			var cards int
			if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM authorizations`).Scan(&cards); err != nil || cards != 1 {
				t.Fatalf("authorization cards=%d err=%v", cards, err)
			}
			if decision == "reject" && mustRuleCount(t, fixture.module.store) != 0 {
				t.Fatal("reject created a rule")
			}
		})
	}
	t.Run("deploy", func(t *testing.T) {
		fixture := newPolicyFixture(t, "ask")
		id := fixture.pendingDecision(t, "request_authorization:deploy")
		auth, err := fixture.module.store.Authorization(context.Background(), fixture.id, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := fixture.module.decideStoredAuthorization(context.Background(), auth, "approve_once", "brain-a"); err != nil {
			t.Fatal(err)
		}
		if fixture.wakeCount(t, "approve_once") != 1 {
			t.Fatal("ordinary decision did not wake exactly once")
		}
	})
}

func mustRuleCount(t *testing.T, store *Store) int {
	t.Helper()
	var count int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM authorization_rules`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func Test0152P2DecideIgnoresForgedScope(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	raw := mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_always", "repo": "attacker/repo", "action": "create_tag"})
	if err := fixture.decideJSON(raw); err != nil {
		t.Fatal(err)
	}
	var action, repo string
	if err := fixture.module.store.db.QueryRow(`SELECT action_type,repo FROM authorization_rules`).Scan(&action, &repo); err != nil || action != "repo:squash_merge" || repo != "owner/repo" {
		t.Fatalf("rule=%s %s err=%v", action, repo, err)
	}
}

func Test0152P2LegacyToolsetRepoActionScopeInvalid(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	if _, err := fixture.module.store.db.Exec(`UPDATE assistants SET toolset_version=14 WHERE id=?`, fixture.id); err != nil {
		t.Fatal(err)
	}
	id, err := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture"}`)
	if !errors.Is(err, pucktools.ErrAuthorizationRequired) {
		t.Fatalf("legacy request=%s err=%v", id, err)
	}
	var raw string
	if err := fixture.module.store.db.QueryRow(`SELECT card_json FROM conversation_messages WHERE id=?`, "authorization-card:"+id).Scan(&raw); err != nil || !strings.Contains(raw, "未提供仓库") {
		t.Fatalf("legacy card=%s err=%v", raw, err)
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_always"})); err == nil || err.Error() != "AUTHORIZATION_SCOPE_INVALID" {
		t.Fatalf("legacy approve_always=%v", err)
	}
	stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, id)
	if stored.Status != "pending" {
		t.Fatalf("legacy status=%s", stored.Status)
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
}

func Test0152P2Toolset14EnvelopeOmitsRepoAuthorization(t *testing.T) {
	auth := Authorization{ID: "auth-legacy", AssistantID: "assistant-a", Decision: "approve_once", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA}
	if envelope := authorizationEnvelope(Assistant{ID: "assistant-a", ToolsetVersion: 14}, auth); strings.Contains(envelope, "repoAuthorization") {
		t.Fatal(envelope)
	}
	if instructions := brainInstructions("assistant-a", "Helper", "", "", 14); strings.Contains(instructions, "repoAuthorization") {
		t.Fatal("legacy instructions contain repoAuthorization")
	}
	if instructions := brainInstructions("assistant-a", "Helper", "", "", 15); !strings.Contains(instructions, "repoAuthorization") {
		t.Fatal("toolset 15 instructions omit repoAuthorization")
	}
}

func Test0152P2RepoActionErrorsPreserveContractCodes(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	for _, test := range []struct{ arguments, code string }{
		{`{"action":"merge","reason":"fixture","repo":"owner/repo"}`, "REPO_ACTION_UNSUPPORTED"},
		{`{"action":"squash_merge","reason":"fixture","repo":"https://git.example.com/owner/repo","pullRequest":27,"headSha":"` + fixtureSHA + `"}`, "REPO_HOST_UNSUPPORTED"},
		{`{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"short"}`, "INVALID_ARGUMENT"},
	} {
		result := fixture.execute(t, "request_authorization", json.RawMessage(test.arguments))
		if result.Code != test.code {
			t.Fatalf("arguments=%s code=%s result=%+v", test.arguments, test.code, result)
		}
	}
}

func Test0152P2RejectedExecutionAuthorizationNeverForwards(t *testing.T) {
	fixture := newPolicyFixture(t, "full")
	result := fixture.startMerge("")
	if result.AuthorizationID == "" {
		t.Fatal("missing B7 card")
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": result.AuthorizationID, "decision": "reject"})); err != nil {
		t.Fatal(err)
	}
	if len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
		t.Fatal("rejected B7 authorization was forwarded")
	}
}

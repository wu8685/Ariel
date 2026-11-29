package puck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func pendingDecisionFixture(t *testing.T, decision string) (policyFixture, string) {
	t.Helper()
	fixture := newPolicyFixture(t, "ask")
	fixture.module.setBrainReadyForTest(true)
	return fixture, fixture.pendingDecision(t, "request_authorization:deploy")
}

func Test0152P2DecideFaultInjectionRollsBackAll(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for step := 1; step <= 5; step++ {
		t.Run(fmt.Sprintf("step_%d", step), func(t *testing.T) {
			fixture, id := pendingDecisionFixture(t, "approve_always")
			decisionFaultAfterStep = step
			auth, err := fixture.module.store.Authorization(ctx, fixture.id, id)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- fixture.module.decideStoredAuthorization(ctx, auth, "approve_always", "brain-a")
			}()
			select {
			case err := <-done:
				decisionFaultAfterStep = 0
				if err == nil {
					t.Fatal("injected decision failure was not returned")
				}
			case <-ctx.Done():
				decisionFaultAfterStep = 0
				t.Fatal("decision transaction deadlocked")
			}
			stored, _ := fixture.module.store.Authorization(context.Background(), fixture.id, id)
			if stored.Status != "pending" || mustRuleCount(t, fixture.module.store) != 0 || fixture.wakeCount(t, "approve_always") != 0 {
				t.Fatalf("partial decision committed: %+v", stored)
			}
			var cardState string
			if err := fixture.module.store.db.QueryRow(`SELECT json_extract(card_json,'$.cardState') FROM conversation_messages WHERE id=?`, "authorization-card:"+id).Scan(&cardState); err != nil || cardState != "pending" {
				t.Fatalf("card changed during rolled-back decision: state=%s err=%v", cardState, err)
			}
			if err := fixture.module.decideStoredAuthorization(ctx, auth, "approve_always", "brain-a"); err != nil {
				t.Fatal(err)
			}
			if fixture.wakeCount(t, "approve_always") != 1 {
				t.Fatal("retry did not enqueue exactly one wake")
			}
		})
	}
}

func Test0152P2CrashAfterDecideRedelivers(t *testing.T) {
	root := t.TempDir()
	bridge := &fakeModuleBridge{}
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	module, err := NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "agent-managed", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready", Policy: `{"permissionMode":"ask"}`}); err != nil {
		t.Fatal(err)
	}
	id, err := (toolBackend{module: module}).Authorize(ctx, "assistant-a", pucktools.Action{Tool: "request_authorization", Arguments: json.RawMessage(`{"action":"deploy","reason":"please deploy this change","deviceId":"exec-a","cwd":"/work"}`)})
	if !errors.Is(err, pucktools.ErrAuthorizationRequired) || id == "" {
		t.Fatalf("authorization fixture: id=%q err=%v", id, err)
	}
	auth, err := module.store.Authorization(ctx, "assistant-a", id)
	if err != nil {
		t.Fatal(err)
	}
	if err := module.decideStoredAuthorization(ctx, auth, "approve_once", "brain-a"); err != nil {
		t.Fatal(err)
	}
	if err := module.Close(); err != nil {
		t.Fatal(err)
	}
	module, err = NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	module.pumpAssistant(ctx, "assistant-a")
	if got := len(bridge.callsTo("puck.brain.turn.start")); got != 1 {
		t.Fatalf("turn starts=%d", got)
	}
}

func Test0152P2AuthorizationDeliveryUsesFrozenPendingWake(t *testing.T) {
	fixture, id := pendingDecisionFixture(t, "approve_once")
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	calls := fixture.bridge.callsTo("puck.brain.turn.start")
	if len(calls) != 1 {
		waitFor(t, func() bool { return len(fixture.bridge.callsTo("puck.brain.turn.start")) == 1 })
		calls = fixture.bridge.callsTo("puck.brain.turn.start")
	}
	if len(calls) != 1 {
		t.Fatalf("turn starts=%d", len(calls))
	}
	if fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("delivered authorization wake was reinserted")
	}
	var request struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(calls[0]), &request); err != nil || !strings.Contains(request.Text, `"authorizationId":"`+id+`"`) || !strings.Contains(request.Text, `"decision":"approve_once"`) {
		t.Fatalf("pending wake was not preserved: err=%v", err)
	}
}

func Test0152P2StartupWakeAlarmSurvivesDeviceReconciliation(t *testing.T) {
	root := t.TempDir()
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	bridge := &fakeModuleBridge{}
	module, err := NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "/brain", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	expires := clock.Now().Add(time.Hour)
	if err := module.store.InsertAuthorization(ctx, Authorization{ID: "auth-restart", AssistantID: "assistant-a", ActionJSON: `{"tool":"request_authorization"}`, ActionHash: "hash-restart", RulesHit: "[]", Status: "rejected", Kind: "decision", IssuedBy: "card", Decision: "reject", ActionType: "request_authorization:deploy", ExpiresAt: expires, ExpiresAtMS: expires.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := module.store.UpsertBrainWake(ctx, BrainWake{ID: "wake-restart", AssistantID: "assistant-a", TaskKey: "authorization:auth-restart:reject", DedupeKey: "authorization:auth-restart:reject", Status: "reject", NotBefore: clock.Now().Add(time.Minute), CreatedAt: clock.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := module.Close(); err != nil {
		t.Fatal(err)
	}
	module, err = NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	module.wakeMu.Lock()
	startupTimer := module.wakeTimer != nil
	module.wakeMu.Unlock()
	if !startupTimer {
		t.Fatal("startup did not restore the persisted wake alarm")
	}
	module.setBrainReadyForTest(false)
	clock.advance(clock.Now().Add(time.Minute))
	waitFor(t, func() bool {
		module.wakeMu.Lock()
		defer module.wakeMu.Unlock()
		return module.wakeTimer == nil
	})
	if len(bridge.callsTo("puck.brain.turn.start")) != 0 {
		t.Fatal("offline wake unexpectedly started a turn")
	}
	module.setBrainReadyForTest(true)
	module.reconcileDevice(ctx, "brain-a")
	waitFor(t, func() bool { return len(bridge.callsTo("puck.brain.turn.start")) == 1 })
	if len(bridge.callsTo("puck.brain.turn.start")) != 1 {
		t.Fatal("startup wake was not delivered")
	}
}

func fixtureWakeCount(t *testing.T, module *Module, suffix string) int {
	t.Helper()
	var count int
	if err := module.store.db.QueryRow(`SELECT COUNT(*) FROM brain_wakes WHERE task_key LIKE ?`, "authorization:%:"+suffix).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func Test0152P2DecisionPumpDoesNotDeadlockOnRunningBrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fixture, id := pendingDecisionFixture(t, "approve_once")
	assistant, err := fixture.module.store.Assistant(ctx, fixture.id)
	if err != nil {
		t.Fatal(err)
	}
	fixture.module.setPending(assistant, "brain-turn-running", "group-message", "response", fixture.clock.Now(), false, "group-fixture")
	done := make(chan error, 1)
	go func() {
		response := fixture.module.Handle(ctx, "puck.authorization.decide", mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "reject"}))
		if response.Error != nil {
			done <- errors.New(response.Error.Code)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("authorization decision deadlocked behind a running brain turn")
	}
}

func Test0152P2ExecutionDecisionCrashDoesNotReplay(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	result := fixture.startMerge("")
	if result.AuthorizationID == "" {
		t.Fatal("missing execution authorization")
	}
	auth, err := fixture.module.store.Authorization(context.Background(), fixture.id, result.AuthorizationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.decideStoredAuthorization(context.Background(), auth, "approve_once", "brain-a"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.module.Close(); err != nil {
		t.Fatal(err)
	}
	module, err := NewModuleWithClock(fixture.root, fixture.bridge, fixture.clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	stored, err := module.store.Authorization(context.Background(), fixture.id, auth.ID)
	if err != nil || stored.Status != "used" || len(fixture.bridge.callsTo("thread.bootstrap")) != 0 {
		t.Fatal("execution decision was replayed after restart")
	}
	var raw string
	if err := module.store.db.QueryRow(`SELECT card_json FROM conversation_messages WHERE id=?`, "authorization-card:"+auth.ID).Scan(&raw); err != nil || !strings.Contains(raw, "已批准，未执行") {
		t.Fatal("unfinished execution card was not marked on startup")
	}
}

func Test0152P2BrainTurnRejectedKeepsWake(t *testing.T) {
	fixture, id := pendingDecisionFixture(t, "approve_once")
	fixture.bridge.turnFailures = 1
	fixture.bridge.turnFailureCode = "PUCK_UNAVAILABLE"
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	wake, err := fixture.module.store.BrainWakeByTask(context.Background(), fixture.id, "authorization:"+id+":approve_once")
	waitFor(t, func() bool {
		current, readErr := fixture.module.store.BrainWakeByTask(context.Background(), fixture.id, "authorization:"+id+":approve_once")
		if readErr != nil || !current.NotBefore.After(fixture.clock.Now()) {
			return false
		}
		wake, err = current, readErr
		return true
	})
	if err != nil || !wake.NotBefore.After(fixture.clock.Now()) {
		t.Fatalf("wake=%+v err=%v", wake, err)
	}
	if got := len(fixture.bridge.callsTo("puck.brain.turn.start")); got != 1 {
		t.Fatalf("rejection attempts=%d", got)
	}
	var messages int
	if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM conversation_messages WHERE kind='text' AND card_json LIKE '%task_event%'`).Scan(&messages); err != nil || messages != 0 {
		t.Fatalf("fallback messages=%d err=%v", messages, err)
	}
	for _, delay := range []time.Duration{4, 8, 16, 30, 30} {
		fixture.module.wakeMu.Lock()
		fixture.bridge.mu.Lock()
		fixture.bridge.turnFailures = 1
		fixture.bridge.mu.Unlock()
		fixture.clock.advance(wake.NotBefore)
		fixture.module.pumpLocked(context.Background(), fixture.id)
		fixture.module.wakeMu.Unlock()
		wake, err = fixture.module.store.BrainWakeByTask(context.Background(), fixture.id, wake.TaskKey)
		if err != nil || !wake.NotBefore.Equal(fixture.clock.Now().Add(delay*time.Second)) {
			t.Fatalf("retry delay=%s wake=%s err=%v", delay*time.Second, wake.NotBefore, err)
		}
	}
	fixture.clock.advance(wake.NotBefore)
	fixture.module.pumpAssistant(context.Background(), fixture.id)
	if fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("accepted retry did not delete the original wake")
	}
}

func Test0152P2WakeWhileBrainOffline(t *testing.T) {
	fixture, id := pendingDecisionFixture(t, "approve_once")
	fixture.module.setBrainReadyForTest(false)
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	if fixture.wakeCount(t, "approve_once") != 1 {
		t.Fatal("offline wake was lost")
	}
	fixture.module.setBrainReadyForTest(true)
	fixture.module.reconcileDevice(context.Background(), "brain-a")
	if got := len(fixture.bridge.callsTo("puck.brain.turn.start")); got != 1 {
		t.Fatalf("delivery count=%d", got)
	}
}

func Test0152P2AuthorizationEnvelopeTemplate(t *testing.T) {
	auth := Authorization{ID: "auth-envelope", Decision: "approve_once", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA}
	envelope := authorizationEnvelope(Assistant{ID: "assistant-a", ToolsetVersion: 15}, auth)
	for _, required := range []string{auth.ID, "approve_once", auth.ActionType, auth.Repo, "27", "repoAuthorization"} {
		if !strings.Contains(envelope, required) {
			t.Errorf("envelope lacks %q", required)
		}
	}
	if strings.Contains(envelope, "taskId") {
		t.Fatal("authorization envelope contains taskId")
	}
}

func Test0152P2ExpiryTimerPersistsAcrossRestart(t *testing.T) {
	root := t.TempDir()
	bridge := &fakeModuleBridge{}
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	module, err := NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "agent-managed", BrainThreadID: "brain-thread-a", ToolsetVersion: 15, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	service := NewAuthorizationService(module.store)
	service.now = clock.Now
	id, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", Arguments: []byte(`{}`)}, []string{"B5"}, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	module.rearmAuthorizationExpiryForTest()
	if err := module.Close(); err != nil {
		t.Fatal(err)
	}
	clock.advance(id.ExpiresAt)
	module, err = NewModuleWithClock(root, bridge, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	waitFor(t, func() bool {
		stored, _ := module.store.Authorization(ctx, "assistant-a", id.ID)
		return stored.Status == "expired"
	})
	if _, err := module.store.BrainWakeByTask(ctx, "assistant-a", "authorization:"+id.ID+":expired"); err != nil {
		t.Fatal(err)
	}
	t.Run("new_earlier_rows_rearm", func(t *testing.T) {
		root := t.TempDir()
		bridge := &fakeModuleBridge{}
		later := &fixtureWakeClock{at: clock.Now()}
		module, err := NewModuleWithClock(root, bridge, later)
		if err != nil {
			t.Fatal(err)
		}
		defer module.Close()
		module.setBrainReadyForTest(false)
		if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "/brain", ToolsetVersion: 15, Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		service := NewAuthorizationService(module.store)
		service.now = later.Now
		module.rearmAuthorizationExpiry()
		initial, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", Arguments: []byte(`{}`)}, []string{"B5"}, 30*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		module.rearmAuthorizationExpiry()
		earlier, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy_other", Arguments: []byte(`{}`)}, []string{"B5"}, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		module.rearmAuthorizationExpiry()
		later.advance(earlier.ExpiresAt)
		waitFor(t, func() bool {
			stored, _ := module.store.Authorization(ctx, "assistant-a", earlier.ID)
			return stored.Status == "expired"
		})
		stored, _ := module.store.Authorization(ctx, "assistant-a", initial.ID)
		if stored.Status != "pending" {
			t.Fatalf("later row expired early: %+v", stored)
		}
		approved := approvedRepoAuthorization(t, module.store, &initial.ExpiresAt, "auth-rearm-approved")
		module.rearmAuthorizationExpiry()
		later.advance(approved.ExpiresAt)
		waitFor(t, func() bool {
			stored, _ := module.store.Authorization(ctx, "assistant-a", approved.ID)
			return stored.Status == "expired"
		})
	})
}

func Test0152P2ExpiryTimerAlarmExpiresWithoutRestart(t *testing.T) {
	clock := &fixtureWakeClock{at: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	module, err := NewModuleWithClock(t.TempDir(), &fakeModuleBridge{}, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer module.Close()
	module.setBrainReadyForTest(false)
	ctx := context.Background()
	if err := module.store.CreateAssistant(ctx, Assistant{ID: "assistant-a", Name: "Helper", BrainDeviceID: "brain-a", BrainCWD: "/brain", ToolsetVersion: 15, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	service := NewAuthorizationService(module.store)
	service.now = clock.Now
	earlier, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy", Arguments: []byte(`{}`)}, []string{"B5"}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	later, err := service.Request(ctx, "assistant-a", FrozenAction{Tool: "request_authorization", ActionType: "request_authorization:deploy_other", Arguments: []byte(`{}`)}, []string{"B5"}, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	module.rearmAuthorizationExpiry()
	clock.advance(earlier.ExpiresAt)
	waitFor(t, func() bool {
		stored, _ := module.store.Authorization(ctx, "assistant-a", earlier.ID)
		return stored.Status == "expired"
	})
	stored, err := module.store.Authorization(ctx, "assistant-a", later.ID)
	if err != nil || stored.Status != "pending" {
		t.Fatalf("later authorization=%+v err=%v", stored, err)
	}
	if _, err := module.store.BrainWakeByTask(ctx, "assistant-a", "authorization:"+earlier.ID+":expired"); err != nil {
		t.Fatal(err)
	}
}

func Test0152P2ApproveVsExpireRace(t *testing.T) {
	fixture, id := pendingDecisionFixture(t, "approve_once")
	fixture.module.setBrainReadyForTest(false)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"}))
	}()
	go func() {
		defer wg.Done()
		fixture.clock.advance(fixture.clock.Now().Add(31 * time.Minute))
	}()
	wg.Wait()
	if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
		t.Fatal(err)
	}
	approved, expired := fixture.wakeCount(t, "approve_once"), fixture.wakeCount(t, "expired")
	stored, err := fixture.module.store.Authorization(context.Background(), fixture.id, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "approved" && stored.Status != "expired" || approved+expired != 1 {
		t.Fatalf("status=%s approved=%d expired=%d", stored.Status, approved, expired)
	}
}

func Test0152P2AuthorizationWakeBypassesRateLimit(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	ctx := context.Background()
	for index := 0; index < 25; index++ {
		if err := fixture.module.store.RecordWake(ctx, fixture.id, fmt.Sprintf("task-%d", index), fixture.clock.Now()); err != nil {
			t.Fatal(err)
		}
		if got := fixture.module.nextWakeTimeLocked(ctx, fixture.id, fmt.Sprintf("authorization:auth-%d:approve_once", index), fixture.clock.Now()); !got.Equal(fixture.clock.Now()) {
			t.Fatalf("wake %d delayed to %s", index, got)
		}
	}
	var logs int
	if err := fixture.module.store.db.QueryRow(`SELECT COUNT(*) FROM wake_log WHERE task_key LIKE 'authorization:%'`).Scan(&logs); err != nil || logs != 0 {
		t.Fatalf("authorization wake logs=%d err=%v", logs, err)
	}
}

func Test0152P2WakeKeyStateSuffixKeepsExpiry(t *testing.T) {
	fixture, id := pendingDecisionFixture(t, "approve_once")
	fixture.module.setBrainReadyForTest(false)
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	fixture.clock.advance(fixture.clock.Now().Add(31 * time.Minute))
	if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fixture.wakeCount(t, "expired") != 1 || fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("expiry did not supersede the undelivered approval")
	}
	var reason string
	if err := fixture.module.store.db.QueryRow(`SELECT summary FROM brain_wakes WHERE task_key=?`, "authorization:"+id+":expired").Scan(&reason); err != nil || reason != "approved_unused_expired" {
		t.Fatalf("expiry reason=%q err=%v", reason, err)
	}
}

func Test0152P2ExpiryAfterAcceptedTurnBeforeWakeDelete(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	fixture.module.setBrainReadyForTest(true)
	id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	fixture.module.holdAuthorizationWakeDeletionForTest = true
	fixture.module.advanceAuthorizationClockForTest = func() {
		fixture.clock.advance(fixture.clock.Now().Add(authorizationUseTTL + time.Millisecond))
		if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
			t.Error(err)
		}
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(fixture.bridge.callsTo("puck.brain.turn.start")) == 1 })
	waitFor(t, func() bool { return fixture.wakeCount(t, "approve_once") == 0 && fixture.wakeCount(t, "expired") == 1 })
	if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fixture.wakeCount(t, "approve_once") != 0 || fixture.wakeCount(t, "expired") != 1 {
		t.Fatal("accepted wake was revived after expiry")
	}
	if code := fixture.claimFrozenRepoAuthorization(id); code != "AUTHORIZATION_EXPIRED" {
		t.Fatalf("claim code=%s", code)
	}
	fixture.module.holdAuthorizationWakeDeletionForTest = false
	fixture.module.pendingMu.Lock()
	delete(fixture.module.pending, fixture.id)
	fixture.module.pendingMu.Unlock()
	fixture.module.pumpAssistant(context.Background(), fixture.id)
	starts := fixture.bridge.callsTo("puck.brain.turn.start")
	var request struct {
		Text string `json:"text"`
	}
	if len(starts) != 2 || json.Unmarshal([]byte(starts[1]), &request) != nil || !strings.Contains(request.Text, `"decision":"expired"`) {
		t.Fatal("the next delivery was not the persisted expiry wake")
	}
	if len(fixture.bridge.callsTo("thread.bootstrap")) != 0 || fixture.wakeCount(t, "approve_once") != 0 {
		t.Fatal("expired acceptance forwarded or revived approval")
	}
}

func Test0152P2ExpiryDuringInFlightRejectedTurn(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	fixture.module.setBrainReadyForTest(true)
	id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	fixture.bridge.turnFailures = 1
	fixture.bridge.turnFailureCode = "PUCK_UNAVAILABLE"
	fixture.module.expireBeforeAuthorizationRequeue = true
	delivered := make(chan struct{})
	var deliveredOnce sync.Once
	fixture.module.authorizationDecisionPumpFinishedForTest = func() { deliveredOnce.Do(func() { close(delivered) }) }
	fixture.module.advanceAuthorizationClockForTest = func() {
		fixture.clock.advance(fixture.clock.Now().Add(authorizationUseTTL + time.Millisecond))
		if err := fixture.module.expireDueAuthorizations(context.Background()); err != nil {
			t.Error(err)
		}
	}
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-delivered:
	case <-time.After(5 * time.Second):
		t.Fatal("rejected in-flight delivery did not finish")
	}
	if fixture.wakeCount(t, "approve_once") != 0 || fixture.wakeCount(t, "expired") != 1 {
		t.Fatal("rejected in-flight approval was reinserted")
	}
	fixture.module.pumpAssistant(context.Background(), fixture.id)
	waitFor(t, func() bool { return len(fixture.bridge.callsTo("puck.brain.turn.start")) == 2 })
	starts := fixture.bridge.callsTo("puck.brain.turn.start")
	var request struct {
		Text string `json:"text"`
	}
	if len(starts) != 2 || json.Unmarshal([]byte(starts[1]), &request) != nil || !strings.Contains(request.Text, `"decision":"expired"`) {
		t.Fatalf("subsequent wake did not reload expired state: starts=%d", len(starts))
	}
	if fixture.wakeCount(t, "approve_once") != 0 || fixture.wakeCount(t, "expired") != 0 {
		t.Fatal("accepted expiry wake was not deleted")
	}
}

func Test0152P2ExpiryAfterDeliveryBeforeClaim(t *testing.T) {
	fixture := newPolicyFixture(t, "ask")
	id, _ := fixture.authorize(t, `{"action":"squash_merge","reason":"fixture","repo":"owner/repo","pullRequest":27,"headSha":"`+fixtureSHA+`"}`)
	if err := fixture.decideJSON(mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"})); err != nil {
		t.Fatal(err)
	}
	fixture.clock.advance(fixture.clock.Now().Add(31 * time.Minute))
	if code := fixture.claimFrozenRepoAuthorization(id); code != "AUTHORIZATION_EXPIRED" {
		t.Fatalf("claim code=%s", code)
	}
	if got := len(fixture.bridge.callsTo("thread.bootstrap")); got != 0 {
		t.Fatalf("forward count=%d", got)
	}
}

func (f policyFixture) claimFrozenRepoAuthorization(id string) string {
	result := f.module.tools.Execute(context.Background(), pucktools.Call{AssistantID: f.id, Tool: "start_task", Arguments: json.RawMessage(`{"deviceId":"exec-a","cwd":"/work","goal":"g","prompt":"gh pr merge 27 -R owner/repo --squash --match-head-commit ` + fixtureSHA + `","repoAuthorization":"` + id + `"}`)})
	return result.Code
}

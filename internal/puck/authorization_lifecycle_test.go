package puck

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func Test0152P2DecisionDoesNotDeadlockDelete(t *testing.T) {
	test0152P2DecisionWriterInterlock(t, "delete")
}

func Test0152P2DecisionDoesNotDeadlockClose(t *testing.T) {
	test0152P2DecisionWriterInterlock(t, "close")
}

func test0152P2DecisionWriterInterlock(t *testing.T, writer string) {
	t.Helper()
	fixture, id := pendingDecisionFixture(t, "approve_once")
	ctx := context.Background()
	connection, err := fixture.module.store.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var held int
	if err := connection.QueryRowContext(ctx, `SELECT 1`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	decisionReturned := make(chan error, 1)
	go func() {
		response := fixture.module.Handle(ctx, "puck.authorization.decide", mustJSON(map[string]any{"assistantId": fixture.id, "authorizationId": id, "decision": "approve_once"}))
		if response.Error != nil {
			decisionReturned <- fmt.Errorf("decision failed: %s", response.Error.Code)
			return
		}
		decisionReturned <- nil
	}()
	time.Sleep(200 * time.Millisecond)
	writerReturned := make(chan error, 1)
	go func() {
		if writer == "close" {
			writerReturned <- fixture.module.Close()
			return
		}
		response := fixture.module.Handle(ctx, "puck.delete", json.RawMessage(`{"assistantId":"assistant-a"}`))
		if response.Error != nil {
			writerReturned <- fmt.Errorf("delete failed: %s", response.Error.Code)
			return
		}
		writerReturned <- nil
	}()
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	for name, returned := range map[string]<-chan error{"decide": decisionReturned, writer: writerReturned} {
		select {
		case err := <-returned:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s remained blocked after releasing the only SQLite connection", name)
		}
	}
}

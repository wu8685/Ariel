package main

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"syscall"
)

type storedTurn struct {
	ID     string            `json:"id"`
	Status json.RawMessage   `json:"status"`
	Items  []json.RawMessage `json:"items"`
}

type storedThread struct {
	ID        string       `json:"id"`
	CWD       string       `json:"cwd"`
	Name      string       `json:"name"`
	Archived  bool         `json:"archived"`
	BadSchema string       `json:"badSchema,omitempty"`
	Brain     bool         `json:"brain,omitempty"`
	Turns     []storedTurn `json:"turns"`
}

type world struct {
	Threads  map[string]storedThread `json:"threads"`
	TaskID   string                  `json:"taskId"`
	Envelope string                  `json:"envelope"`
	RepoAuth map[string]string       `json:"repoAuth,omitempty"`
	RepoCWD  map[string]string       `json:"repoCwd,omitempty"`
	Recalls  map[string]string       `json:"recalls"`
	P2Stage  map[string]string       `json:"p2Stage,omitempty"`
}

var stateMu sync.Mutex

func statePath() string { return os.Getenv("PUCK_E2E_FAKE_STATE") }

func withState(update func(*world)) {
	stateMu.Lock()
	defer stateMu.Unlock()
	path := statePath()
	if path != "" {
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err == nil {
			_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
			defer func() {
				_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
				_ = lock.Close()
			}()
		}
	}
	state := world{Threads: map[string]storedThread{}}
	if path != "" {
		if body, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(body, &state)
		}
	} else if memory != nil {
		state = *memory
	}
	if state.Threads == nil {
		state.Threads = map[string]storedThread{}
	}
	update(&state)
	if path != "" {
		body, _ := json.Marshal(state)
		_ = os.WriteFile(path, body, 0o600)
		return
	}
	copied := state
	memory = &copied
}

var memory *world

func saveThread(thread storedThread) {
	withState(func(state *world) { state.Threads[thread.ID] = thread })
}

func loadThread(id string) storedThread {
	var thread storedThread
	withState(func(state *world) { thread = state.Threads[id] })
	return thread
}

func listThreads() []storedThread {
	var threads []storedThread
	withState(func(state *world) {
		for _, thread := range state.Threads {
			threads = append(threads, thread)
		}
	})
	return threads
}

func renameThread(id, name string) storedThread {
	var thread storedThread
	withState(func(state *world) {
		thread = state.Threads[id]
		if thread.ID == "" {
			thread.ID = id
		}
		thread.Name = name
		state.Threads[id] = thread
	})
	return thread
}

func rememberTask(id string) {
	if id == "" {
		return
	}
	withState(func(state *world) { state.TaskID = id })
}

func rememberedTask() string {
	var id string
	withState(func(state *world) { id = state.TaskID })
	return id
}

func rememberEnvelope(threadID, text string) {
	withState(func(state *world) {
		state.Envelope = text
		var payload struct {
			AuthorizationID string `json:"authorizationId"`
		}
		start := strings.Index(text, "{\"source\":\"authorization\"")
		if start < 0 {
			return
		}
		line := text[start:]
		if end := strings.Index(line, "\n"); end >= 0 {
			line = line[:end]
		}
		if json.Unmarshal([]byte(line), &payload) == nil && payload.AuthorizationID != "" {
			if state.RepoAuth == nil {
				state.RepoAuth = map[string]string{}
			}
			state.RepoAuth[threadID] = payload.AuthorizationID
		}
	})
}

func rememberedRepoAuthorization(threadID string) string {
	var id string
	withState(func(state *world) { id = state.RepoAuth[threadID] })
	return id
}

func rememberP2ExecutionCWD(threadID, cwd string) {
	if cwd == "" {
		return
	}
	withState(func(state *world) {
		if state.RepoCWD == nil {
			state.RepoCWD = map[string]string{}
		}
		state.RepoCWD[threadID] = cwd
	})
}

func rememberedP2ExecutionCWD(threadID string) string {
	var cwd string
	withState(func(state *world) { cwd = state.RepoCWD[threadID] })
	return cwd
}

func rememberP2Stage(threadID, stage string) {
	if stage == "" {
		return
	}
	withState(func(state *world) {
		if state.P2Stage == nil {
			state.P2Stage = map[string]string{}
		}
		state.P2Stage[threadID] = stage
	})
}

func rememberedP2Stage(threadID string) string {
	var stage string
	withState(func(state *world) { stage = state.P2Stage[threadID] })
	return stage
}

func recordP2ExecutionResult(authorizationID, code string) {
	path := os.Getenv("PUCK_E2E_P2_OBSERVATIONS")
	if path == "" {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_ = json.NewEncoder(file).Encode(map[string]string{"authorizationId": authorizationID, "code": code})
}

func rememberRecall(name string, payload map[string]any) {
	encoded, _ := json.Marshal(payload)
	withState(func(state *world) {
		if state.Recalls == nil {
			state.Recalls = map[string]string{}
		}
		state.Recalls[name] = string(encoded)
	})
}

func threadView(thread storedThread) map[string]any {
	return threadResponse(thread, false)
}

func threadReadView(thread storedThread) map[string]any {
	return threadResponse(thread, true)
}

// thread/read from a real app-server keeps the requested workspace in
// session_meta.payload.cwd and can report updatedAt as an RFC3339 string.
// Turn items come back as timeline entries whose user text is input_text.
func threadResponse(thread storedThread, read bool) map[string]any {
	status, _ := json.Marshal(map[string]any{"type": "idle"})
	cwd := thread.CWD
	view := map[string]any{
		"id": thread.ID, "name": thread.Name, "cwd": cwd, "updatedAt": "2026-11-12T00:00:00Z",
		"status":       json.RawMessage(status),
		"session_meta": map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": thread.CWD, "id": thread.ID}},
		"rollout_path": "/tmp/fakecodex-rollout/" + thread.ID + ".jsonl",
	}
	if read {
		// List and read omit inline turns. thread/turns/list carries the items.
		return view
	}
	view["turns"] = thread.Turns
	return view
}

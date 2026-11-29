package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type relayProcess struct {
	command *exec.Cmd
	done    chan error
	log     *os.File
	address string
	cookie  string
}

func buildRelayFixture(ctx context.Context, root string, legacy bool) (string, error) {
	source := moduleRoot()
	name := "relay-current"
	if legacy {
		name = "relay-1a8612ad"
		source = filepath.Join(root, "legacy-source")
		if err := os.MkdirAll(source, 0700); err != nil {
			return "", err
		}
		archive := filepath.Join(root, "legacy.tar")
		command := exec.CommandContext(ctx, "git", "archive", "--output", archive, "1a8612adaedffa05317fccfcf20c48608648251d")
		command.Dir = moduleRoot()
		if err := isolateRepositoryCommand(command, root, "/usr/bin:/bin:/usr/sbin:/sbin", ""); err != nil {
			return "", err
		}
		if command.Run() != nil {
			return "", errors.New("legacy git archive failed")
		}
		if exec.CommandContext(ctx, "tar", "-xf", archive, "-C", source).Run() != nil {
			return "", errors.New("legacy extraction failed")
		}
	}
	binary := filepath.Join(root, name)
	command := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/relay")
	command.Dir = source
	if command.Run() != nil {
		return "", errors.New("fixture Relay build failed")
	}
	return binary, nil
}

func startRelayProcess(ctx context.Context, binary, root, dataDir, agentToken string) (*relayProcess, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	address := listener.Addr().String()
	listener.Close()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	setup, err := randomHex(32)
	if err != nil {
		return nil, err
	}
	dist := filepath.Join(root, "fixture-web")
	if err := os.MkdirAll(dist, 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte("<!doctype html><title>0152 fixture</title>"), 0600); err != nil {
		return nil, err
	}
	log, err := os.CreateTemp(root, "relay-process-*.log")
	if err != nil {
		return nil, err
	}
	command := exec.Command(binary, "-enable-puck")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "ARIEL_") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env,
		"ARIEL_TOKEN="+agentToken, "ARIEL_WEB_AUTH=passkey", "ARIEL_PUBLIC_ORIGIN=https://fixture.invalid",
		"ARIEL_ORIGINS=https://fixture.invalid", "ARIEL_WEBAUTHN_RP_ID=fixture.invalid",
		"ARIEL_WEBAUTHN_CREDENTIALS_FILE="+filepath.Join(root, "fixture-passkeys.json"),
		"ARIEL_SESSION_KEY="+hex.EncodeToString(key), "ARIEL_PASSKEY_SETUP_TOKEN="+setup,
		"ARIEL_WEB_DIST="+dist, "ARIEL_LISTEN="+address, "ARIEL_PUCK_DATA_DIR="+dataDir)
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		log.Close()
		return nil, err
	}
	process := &relayProcess{command: command, done: make(chan error, 1), log: log, address: address}
	go func() { process.done <- command.Wait() }()
	block, err := aes.NewCipher(key)
	if err != nil {
		process.stop()
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		process.stop()
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		process.stop()
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "payload": map[string]string{"sub": "owner"}})
	process.cookie = base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, body, []byte("session")))
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/healthz", nil)
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				return process, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	process.stop()
	return nil, errors.New("fixture Relay health unavailable")
}

func (process *relayProcess) stop() {
	if process == nil || process.command == nil {
		return
	}
	_ = process.command.Process.Signal(os.Interrupt)
	select {
	case <-process.done:
	case <-time.After(5 * time.Second):
		process.command.Process.Kill()
		<-process.done
	}
	process.log.Close()
	process.command = nil
}

func (process *relayProcess) owner(ctx context.Context) (*client, error) {
	headers := http.Header{"Origin": []string{"https://fixture.invalid"}, "Cookie": []string{"__Host-ariel_session=" + process.cookie}}
	conn, _, err := websocket.Dial(ctx, "ws://"+process.address+"/ws", &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		return nil, err
	}
	owner := &client{conn: conn, url: "ws://" + process.address + "/ws", origin: "https://fixture.invalid"}
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "hello", "v": 1, "role": "web", "token": "passkey"}); err != nil {
		owner.Close()
		return nil, err
	}
	if _, err := owner.read(ctx, ""); err != nil {
		owner.Close()
		return nil, err
	}
	return owner, nil
}

func fileDigest(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func fixtureSchemaVersion(path string) (int, error) {
	db, err := openStateDB(path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var version int
	err = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	return version, err
}

func (r *runner) scenario0152Rollback() ScenarioResult {
	id, name := "0152-R", "schema rollback with baseline Relay"
	root := filepath.Join(r.stack.iso.Root, "rollback")
	if err := os.MkdirAll(root, 0700); err != nil {
		return passResult(id, name, []Check{{Name: "fixture"}})
	}
	legacy, err := buildRelayFixture(r.ctx, root, true)
	if err != nil {
		return passResult(id, name, []Check{{Name: "legacy-build", Detail: err.Error()}})
	}
	current, err := buildP2RelayAt(root, "e1c4ad3")
	if err != nil {
		return passResult(id, name, []Check{{Name: "current-build", Detail: err.Error()}})
	}
	dataDir := filepath.Join(root, "puck")
	path := filepath.Join(dataDir, "puck.db")
	backup := filepath.Join(root, "db13-backup.db")
	agentToken, _ := randomHex(32)
	start := func(binary string) (*relayProcess, error) {
		return startRelayProcess(r.ctx, binary, root, dataDir, agentToken)
	}
	old, err := start(legacy)
	if err != nil {
		return passResult(id, name, []Check{{Name: "legacy-start", Detail: err.Error()}})
	}
	db, err := openStateDB(path)
	if err != nil {
		old.stop()
		return passResult(id, name, []Check{{Name: "db13-open"}})
	}
	var version int
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	_, backupErr := db.Exec(`VACUUM INTO ?`, backup)
	db.Close()
	old.stop()
	digest, digestErr := fileDigest(backup)
	backupVersion, backupVersionErr := fixtureSchemaVersion(backup)
	checks := []Check{{Name: "online-backup13", Pass: version == 13 && backupErr == nil && digestErr == nil && backupVersionErr == nil && backupVersion == 13, Detail: "sha256=" + digest}}
	if !checks[0].Pass {
		return passResult(id, name, checks)
	}
	upgraded, err := start(current)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "upgrade-start"}))
	}
	db, _ = openStateDB(path)
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	db.Close()
	upgraded.stop()
	checks = append(checks, Check{Name: "schema14", Pass: version == 14})
	before, _ := fileDigest(path)
	rejected, err := start(legacy)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "legacy-rejection-process"}))
	}
	owner, err := rejected.owner(r.ctx)
	code := ""
	if err == nil {
		result, callErr := owner.callOnce(r.ctx, "puck.group.list", "relay", map[string]any{}, 20*time.Second)
		if callErr == nil {
			code = outcomeCode(result)
		}
		owner.Close()
	}
	rejected.stop()
	after, _ := fileDigest(path)
	db, _ = openStateDB(path)
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	db.Close()
	checks = append(checks, Check{Name: "old-rejects14-without-rewrite", Pass: code == "PUCK_UNAVAILABLE" && before == after && version == 14})
	contents, err := os.ReadFile(backup)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "restore-read"}))
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return passResult(id, name, append(checks, Check{Name: "restore-sidecars"}))
		}
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		return passResult(id, name, append(checks, Check{Name: "restore-write"}))
	}
	restoredVersion, versionErr := fixtureSchemaVersion(path)
	checks = append(checks, Check{Name: "restore13-before-old-start", Pass: versionErr == nil && restoredVersion == 13})
	if versionErr != nil || restoredVersion != 13 {
		return passResult(id, name, checks)
	}
	restored, err := start(legacy)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "restored-start"}))
	}
	defer restored.stop()
	db, _ = openStateDB(path)
	defer db.Close()
	_ = db.QueryRow(`PRAGMA user_version`).Scan(&version)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = db.Exec(`INSERT INTO groups(id,name,created_at) VALUES('rollback-group','fixture',?)`, now)
	for _, bot := range []string{"rollback-first", "rollback-second"} {
		if err != nil {
			break
		}
		_, err = db.Exec(`INSERT INTO assistants(id,name,brain_device_id,brain_cwd,toolset_version,status,created_at,updated_at) VALUES(?,?,?,'fixture',13,'ready',?,?)`, bot, bot, "offline-fixture", now, now)
		if err != nil {
			break
		}
		_, err = db.Exec(`INSERT INTO group_members(group_id,assistant_id,position) VALUES('rollback-group',?,0)`, bot)
	}
	owner, ownerErr := restored.owner(r.ctx)
	sent := ""
	if ownerErr == nil {
		response, callErr := owner.callOnce(r.ctx, "puck.group.message.send", "relay", map[string]any{"groupId": "rollback-group", "clientMessageId": newID(), "text": "rollback fixture"}, 20*time.Second)
		if callErr == nil {
			sent = outcomeCode(response)
		}
		owner.Close()
	}
	var count int
	_ = db.QueryRow(`SELECT count(*) FROM group_messages WHERE group_id='rollback-group' AND role='user'`).Scan(&count)
	checks = append(checks, Check{Name: "old-group-write-after-restore", Pass: version == 13 && err == nil && sent == "accepted" && count == 1})
	return passResult(id, name, checks)
}

func (r *runner) scenario0152Restart() ScenarioResult {
	id, name := "0152-G", "process restart and offline delivery"
	fixture, err := r.newRelayFixture()
	if err != nil {
		return passResult(id, name, []Check{{Name: "fixture"}})
	}
	r.stack.stopAgent()
	time.Sleep(200 * time.Millisecond)
	message := newID()
	if err := r.groupSend(fixture, message, "@"+fixture.first+"\n"+groupAction(map[string]any{"mode": "post", "groupId": fixture.group, "text": "0152 resumed", "output": "commit"})); err != nil {
		return passResult(id, name, []Check{{Name: "offline-enqueue"}})
	}
	checks := []Check{{Name: "offline-durable", Pass: r.groupQueued(fixture.first, message) == 1}}
	root := filepath.Join(r.stack.iso.Root, "restart")
	if err := os.MkdirAll(root, 0700); err != nil {
		return passResult(id, name, append(checks, Check{Name: "restart-directory"}))
	}
	binary, err := buildRelayFixture(r.ctx, root, false)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "build"}))
	}
	db, err := openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "restart-db"}))
	}
	deadline := time.Now().Add(20 * time.Second)
	future := deadline.UTC().Format(time.RFC3339Nano)
	_, err = db.Exec(`UPDATE brain_wakes SET not_before=? WHERE assistant_id=? AND task_key=?`, future, fixture.first, "group:"+message)
	var before string
	wakeReadErr := db.QueryRow(`SELECT id||'|'||dedupe_key||'|'||not_before||'|'||created_at FROM brain_wakes WHERE assistant_id=? AND task_key=?`, fixture.first, "group:"+message).Scan(&before)
	_, activeErr := db.Exec(`UPDATE group_relay_chains SET hop_count=3,idle_hops=1,last_message_id=? WHERE group_id=? AND chain_key=?`, message, fixture.group, "group:"+message)
	stoppedMessage := newID()
	_, chainErr := db.Exec(`INSERT INTO group_relay_chains(id,group_id,chain_key,hop_count,idle_hops,hop_cap,status,last_message_id,last_assistant_id,last_output,created_at,updated_at)
		VALUES(?,?,'restart-stopped',6,2,6,'stopped',?,?,'none',?,?)`, newID(), fixture.group, stoppedMessage, fixture.second, future, future)
	_, messageErr := db.Exec(`INSERT INTO group_messages(id,group_id,role,kind,text,created_at) VALUES(?,?,'user','text',?,?)`,
		stoppedMessage, fixture.group, "@"+fixture.second+"\n"+groupAction(map[string]any{"mode": "silent"}), future)
	_, contextErr := db.Exec(`INSERT INTO group_message_context(message_id,group_id,chain_key) VALUES(?,?,'restart-stopped')`, stoppedMessage, fixture.group)
	_, inboxErr := db.Exec(`INSERT INTO bot_inbox(assistant_id,source,message_id,group_id,created_at) VALUES(?,'group',?,?,?)`, fixture.second, stoppedMessage, fixture.group, future)
	_, stoppedWakeErr := db.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at)
		VALUES(?,?,?,?,'group_mention','',?,?)`, newID(), fixture.second, "group:"+stoppedMessage, "group:"+stoppedMessage+":"+fixture.second, future, future)
	resultTask := newID()
	_, taskErr := db.Exec(`INSERT INTO tasks(task_id,assistant_id,device_id,cwd,native_thread_id,goal,status,source_message_id,source,created_at,updated_at)
		VALUES(?,?,'fixture','fixture','','fixture','review',?,'group',?,?)`, resultTask, fixture.second, stoppedMessage, future, future)
	_, taskOriginErr := db.Exec(`INSERT INTO task_group_context(task_id,group_id,message_id,chain_key) VALUES(?,?,?,'restart-stopped')`, resultTask, fixture.group, stoppedMessage)
	_, resultWakeErr := db.Exec(`INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at)
		VALUES(?,?,?,'completed','review','',?,?)`, newID(), fixture.second, resultTask, future, future)
	var resultBefore string
	resultReadErr := db.QueryRow(`SELECT id||'|'||dedupe_key||'|'||status||'|'||summary||'|'||watch_only||'|'||not_before||'|'||created_at FROM brain_wakes WHERE task_key=?`, resultTask).Scan(&resultBefore)
	chainsBefore, chainsReadErr := read0152RestartChains(r.ctx, db, fixture.group)
	db.Close()
	if err != nil || wakeReadErr != nil || activeErr != nil || chainErr != nil || messageErr != nil ||
		contextErr != nil || inboxErr != nil || stoppedWakeErr != nil || taskErr != nil || taskOriginErr != nil ||
		resultWakeErr != nil || resultReadErr != nil || chainsReadErr != nil || len(chainsBefore) != 2 {
		return passResult(id, name, append(checks, Check{Name: "defer"}))
	}
	r.client.Close()
	r.stack.stopRelay()
	var process *relayProcess
	defer func() {
		r.stack.stopAgent()
		process.stop()
		if r.stack.startRelay(r.ctx) == nil {
			_ = r.stack.startAgent(r.ctx)
			if owner, err := dialOwner(r.ctx, r.stack.wsURL(), r.stack.origin, r.stack.pin); err == nil {
				r.client = owner
				_ = r.waitDevice()
			}
		}
	}()
	for iteration := 0; iteration < 2; iteration++ {
		process, err = startRelayProcess(r.ctx, binary, root, r.stack.iso.PuckDir, r.stack.token)
		if err != nil {
			return passResult(id, name, append(checks, Check{Name: "process-start"}))
		}
		if iteration == 0 {
			process.stop()
		}
	}
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "restarted-db"}))
	}
	var after string
	wakeReadErr = db.QueryRow(`SELECT id||'|'||dedupe_key||'|'||not_before||'|'||created_at FROM brain_wakes WHERE assistant_id=? AND task_key=?`, fixture.first, "group:"+message).Scan(&after)
	chainsAfter, chainsReadErr := read0152RestartChains(r.ctx, db, fixture.group)
	var resultAfter string
	resultReadErr = db.QueryRow(`SELECT id||'|'||dedupe_key||'|'||status||'|'||summary||'|'||watch_only||'|'||not_before||'|'||created_at FROM brain_wakes WHERE task_key=?`, resultTask).Scan(&resultAfter)
	db.Close()
	checks = append(checks, Check{Name: "process-exit-preserves-wake", Pass: wakeReadErr == nil && before != "" && before == after})
	checks = append(checks, Check{Name: "stopped-chain-survives", Pass: chainsReadErr == nil && chainsBefore["restart-stopped"] == chainsAfter["restart-stopped"]})
	checks = append(checks, check0152RestartChains("restart", chainsBefore, chainsAfter, chainsReadErr)...)
	checks = append(checks, Check{Name: "suspended-result-survives-restart", Pass: resultReadErr == nil && resultBefore != "" && resultBefore == resultAfter})
	r.stack.listen = process.address
	r.client, err = process.owner(r.ctx)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "owner"}))
	}
	if r.stack.startAgent(r.ctx) != nil || r.waitDevice() != nil {
		return passResult(id, name, append(checks, Check{Name: "agent-reconnect"}))
	}
	checks = append(checks, Check{Name: "not-before-blocks-early", Pass: time.Now().Before(deadline) &&
		r.groupQueued(fixture.first, message) == 1 &&
		r.groupScalar(`SELECT count(*) FROM wake_log WHERE assistant_id=? AND task_key=?`, fixture.first, "group:"+message) == 0})
	delivered := r.awaitGroup(func() bool {
		return r.groupScalar(`SELECT count(*) FROM wake_log WHERE assistant_id=? AND task_key=?`, fixture.first, "group:"+message) == 1 &&
			r.groupScalar(`SELECT count(*) FROM group_messages WHERE group_id=? AND author_assistant_id=?`, fixture.group, fixture.first) == 1 &&
			r.groupQueued(fixture.second, stoppedMessage) == 0
	})
	checks = append(checks, Check{Name: "reconnected-exactly-once", Pass: delivered})
	time.Sleep(500 * time.Millisecond)
	checks = append(checks, Check{Name: "stopped-wake-not-delivered", Pass: r.groupQueued(fixture.second, stoppedMessage) == 0 &&
		r.groupScalar(`SELECT count(*) FROM wake_log WHERE assistant_id=? AND task_key=?`, fixture.second, "group:"+stoppedMessage) == 0 &&
		r.groupScalar(`SELECT count(*) FROM bot_inbox WHERE assistant_id=? AND source='group' AND message_id=?`, fixture.second, stoppedMessage) == 0})
	db, err = openStateDB(r.stack.iso.DBPath)
	if err != nil {
		return passResult(id, name, append(checks, Check{Name: "after-delivery-db"}))
	}
	chainsAfter, chainsReadErr = read0152RestartChains(r.ctx, db, fixture.group)
	db.Close()
	stoppedAfter := map[string]restartChainState{}
	if chain, exists := chainsAfter["restart-stopped"]; exists {
		stoppedAfter[chain.ChainKey] = chain
	}
	checks = append(checks, check0152RestartChains("stopped-after-delivery",
		map[string]restartChainState{"restart-stopped": chainsBefore["restart-stopped"]}, stoppedAfter, chainsReadErr)...)
	checks = append(checks, Check{Name: "stopped-result-retained-not-delivered",
		Pass: r.groupScalar(`SELECT count(*) FROM brain_wakes WHERE task_key=?`, resultTask) == 1 &&
			r.groupScalar(`SELECT count(*) FROM wake_log WHERE task_key=?`, resultTask) == 0})
	resumeErr := r.groupSend(fixture, newID(), "restart-stopped @"+fixture.first+"\n"+groupAction(map[string]any{"mode": "silent"}))
	resultDelivered := r.awaitGroup(func() bool {
		return r.groupScalar(`SELECT count(*) FROM wake_log WHERE task_key=?`, resultTask) == 1 &&
			r.groupScalar(`SELECT count(*) FROM brain_wakes WHERE task_key=?`, resultTask) == 0
	})
	time.Sleep(500 * time.Millisecond)
	checks = append(checks, Check{Name: "resumed-result-delivered-once", Pass: resumeErr == nil && resultDelivered &&
		r.groupScalar(`SELECT count(*) FROM wake_log WHERE task_key=?`, resultTask) == 1 &&
		r.groupScalar(`SELECT count(*) FROM brain_wakes WHERE task_key=?`, resultTask) == 0},
		Check{Name: "resume-never-replays-stopped-mention", Pass: r.groupScalar(`SELECT count(*) FROM wake_log WHERE task_key=?`, "group:"+stoppedMessage) == 0 &&
			r.groupQueued(fixture.second, stoppedMessage) == 0})
	r.client.Close()
	return passResult(id, name, checks)
}

package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"math/rand"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wu8685/Ariel/internal/codex/appserver"
	"github.com/wu8685/Ariel/internal/codex/desktopipc"
	"github.com/wu8685/Ariel/internal/desktopagent"
	"github.com/wu8685/Ariel/internal/filecontext"
	"github.com/wu8685/Ariel/internal/obsidiantasks"
	"github.com/wu8685/Ariel/internal/probe"
)

type config struct {
	url, token, deviceID, deviceName, appPath, socket, chillingEndpoint string
	chillingEnabled                                                     bool
	tasksEnabled, tasksManagerOnly                                      bool
	taskEndpoint, obsidianTaskVault                                     string
	taskRoots, taskManagers                                             []string
	puckBrain                                                           bool
	puckRoot                                                            string
}

type reconnectBackoff struct{ next time.Duration }

func newReconnectBackoff() *reconnectBackoff {
	return &reconnectBackoff{next: time.Second}
}

func (b *reconnectBackoff) connected() {
	b.next = time.Second
}

func (b *reconnectBackoff) nextDelay(random float64) time.Duration {
	current := b.next
	b.next = min(b.next*2, 15*time.Second)
	return time.Duration(float64(current) * (0.8 + random*0.4))
}

func configFrom(relayURL, token, deviceID, deviceName, appPath, socket string) (config, error) {
	if relayURL == "" || token == "" || deviceID == "" || deviceName == "" || appPath == "" || socket == "" {
		return config{}, errors.New("Relay URL, token, device ID/name, app path and IPC socket are required")
	}
	parsed, err := url.Parse(relayURL)
	if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" || parsed.Path != "/ws" || parsed.RawQuery != "" {
		return config{}, errors.New("ARIEL_RELAY_URL must be ws(s)://host/ws")
	}
	return config{url: relayURL, token: token, deviceID: deviceID, deviceName: deviceName, appPath: appPath, socket: socket}, nil
}

func configureTasks(cfg config, enabled, managerOnly bool, endpoint, obsidianVault, roots, managers string) (config, error) {
	if !enabled {
		if managerOnly {
			return config{}, errors.New("--tasks-manager-only requires --enable-tasks")
		}
		return cfg, nil
	}
	cfg.tasksEnabled, cfg.tasksManagerOnly, cfg.taskEndpoint = enabled, managerOnly, endpoint
	if endpoint != "" && obsidianVault != "" {
		return config{}, errors.New("Chilling and Obsidian task backends are mutually exclusive")
	}
	if endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "unix" || u.Host != "" || !filepath.IsAbs(u.Path) || u.RawQuery != "" || u.Fragment != "" {
			return config{}, errors.New("--chilling-task-endpoint must be an absolute unix:// endpoint")
		}
	}
	if obsidianVault != "" {
		if !filepath.IsAbs(obsidianVault) {
			return config{}, errors.New("--obsidian-task-vault must be absolute")
		}
		resolved, err := filepath.EvalSymlinks(filepath.Clean(obsidianVault))
		if err != nil {
			return config{}, errors.New("--obsidian-task-vault is unavailable")
		}
		if info, err := os.Stat(filepath.Join(resolved, "tasks", "list")); err != nil || !info.IsDir() {
			return config{}, errors.New("--obsidian-task-vault must contain tasks/list")
		}
		cfg.obsidianTaskVault = resolved
	}
	if managerOnly && endpoint == "" && cfg.obsidianTaskVault == "" {
		return config{}, errors.New("manager-only mode requires a task backend")
	}
	for _, root := range strings.Split(roots, ",") {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if !filepath.IsAbs(root) {
			return config{}, errors.New("task allowed roots must be absolute")
		}
		cfg.taskRoots = append(cfg.taskRoots, filepath.Clean(root))
	}
	for _, manager := range strings.Split(managers, ",") {
		manager = strings.TrimSpace(manager)
		if manager == "" {
			continue
		}
		if len(manager) > 128 {
			return config{}, errors.New("invalid task manager identity")
		}
		cfg.taskManagers = append(cfg.taskManagers, manager)
	}
	return cfg, nil
}

// A working CLI/account does not prove native Desktop ownership compatibility.
// nil keeps the separate official-provider check installed by desktopagent.Run;
// an unverified native version blocks task writes, never ordinary conversations.
func taskExecutionCheckForProfile(enabled, managerOnly bool, profile probe.IPCProfileStatus) func(context.Context, string, string) error {
	if !enabled || managerOnly || profile == probe.IPCProfileVerified {
		return nil
	}
	return func(context.Context, string, string) error {
		return errors.New("NATIVE_COMPATIBILITY_UNVERIFIED")
	}
}

// puckBrainVersionPair is one Desktop build and Codex CLI version. Membership
// is exact string equality after a single leading "v" is removed; it is not a
// version range.
type puckBrainVersionPair struct {
	desktop string
	cli     string
}

// probedPuckBrainPairs are the only unverified IPC profiles allowed to host
// Puck brain threads. Each pair passed an isolated write probe on the public
// app-server path (not the Desktop follower path covered by the broader IPC
// profile). Evidence is in docs/testing/0130-probe-results.md. Neighbouring
// builds and CLIs stay closed until they have their own probe.
var probedPuckBrainPairs = map[puckBrainVersionPair]struct{}{
	{desktop: "26.930.51102", cli: "0.160.0"}:            {},
	{desktop: "26.1103.60933", cli: "0.167.0-alpha.3.2"}: {},
}

func puckBrainAllowed(profile probe.IPCProfileStatus, desktopVersion, cliVersion string) bool {
	if profile == probe.IPCProfileVerified {
		return true
	}
	if profile != probe.IPCProfileUnverified {
		return false
	}
	_, ok := probedPuckBrainPairs[puckBrainVersionPair{
		desktop: strings.TrimPrefix(desktopVersion, "v"),
		cli:     strings.TrimPrefix(cliVersion, "v"),
	}]
	return ok
}

func main() {
	disableExecutionSettings := flag.Bool("disable-execution-settings", os.Getenv("ARIEL_DISABLE_EXECUTION_SETTINGS") == "true", "disable per-conversation model/effort/speed extension (for rollback or unverified Codex versions)")
	fileFlags := filecontext.RegisterFlags(flag.CommandLine, os.LookupEnv)
	workspaceBrowser := flag.Bool("enable-workspace-browser", os.Getenv("ARIEL_ENABLE_WORKSPACE_BROWSER") == "true", "enable read-only workspace browsing")
	documentAssets := flag.Bool("enable-document-assets", os.Getenv("ARIEL_ENABLE_DOCUMENT_ASSETS") == "true", "enable Markdown document image reads")
	chillingEndpoint := flag.String("chilling-endpoint", os.Getenv("ARIEL_CHILLING_ENDPOINT"), "Chilling unix:// endpoint")
	enableTasks := flag.Bool("enable-tasks", os.Getenv("ARIEL_ENABLE_TASKS") == "true", "enable task gateway / explicitly authorized task execution")
	managerOnly := flag.Bool("tasks-manager-only", os.Getenv("ARIEL_TASKS_MANAGER_ONLY") == "true", "run task management without a local Codex")
	taskEndpoint := flag.String("chilling-task-endpoint", os.Getenv("ARIEL_CHILLING_TASK_ENDPOINT"), "local Chilling task-service unix:// endpoint")
	obsidianTaskVault := flag.String("obsidian-task-vault", os.Getenv("ARIEL_OBSIDIAN_TASK_VAULT"), "absolute Obsidian vault path used as the task source")
	taskRoots := flag.String("task-allowed-roots", os.Getenv("ARIEL_TASK_ALLOWED_ROOTS"), "comma-separated absolute task execution roots")
	taskManagers := flag.String("task-allowed-managers", os.Getenv("ARIEL_TASK_ALLOWED_MANAGERS"), "comma-separated authorized manager device IDs")
	puckBrain := flag.Bool("enable-puck-brain", os.Getenv("ARIEL_PUCK_BRAIN_ENABLED") == "1" || strings.EqualFold(os.Getenv("ARIEL_PUCK_BRAIN_ENABLED"), "true"), "allow this Desktop Agent to host Puck brain threads")
	puckRoot := flag.String("puck-root", os.Getenv("ARIEL_PUCK_ROOT"), "private Puck brain workspace root (default ~/.ariel/puck)")
	flag.Parse()
	fileEnabled, fileFlagErr := fileFlags.Enabled()
	if fileFlagErr != nil {
		log.Fatal(fileFlagErr)
	}
	defaults, err := probe.Defaults()
	if err != nil {
		log.Fatal(err)
	}
	if *chillingEndpoint != "" {
		log.Print("--chilling-endpoint is deprecated and ignored for built-in file context")
	}
	if !fileEnabled && (*workspaceBrowser || *documentAssets) {
		log.Fatal("workspace browser and document assets require --enable-file-context")
	}
	appPath := os.Getenv("ARIEL_APP_PATH")
	if appPath == "" {
		appPath = defaults.AppPath
	}
	socket := os.Getenv("ARIEL_IPC_SOCKET")
	if socket == "" {
		socket = defaults.Socket
	}
	cfg, err := configFrom(os.Getenv("ARIEL_RELAY_URL"), os.Getenv("ARIEL_TOKEN"), os.Getenv("ARIEL_DEVICE_ID"), os.Getenv("ARIEL_DEVICE_NAME"), appPath, socket)
	if err != nil {
		log.Fatal(err)
	}
	cfg.chillingEnabled, cfg.chillingEndpoint = fileEnabled, *chillingEndpoint
	cfg.puckBrain, cfg.puckRoot = *puckBrain, *puckRoot
	cfg, err = configureTasks(cfg, *enableTasks, *managerOnly, *taskEndpoint, *obsidianTaskVault, *taskRoots, *taskManagers)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.tasksManagerOnly && cfg.chillingEnabled {
		log.Fatal("manager-only mode cannot provide local Codex file context")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var taskBackend desktopagent.TaskBackend
	if cfg.obsidianTaskVault != "" {
		taskBackend, err = obsidiantasks.New(obsidiantasks.Options{VaultRoot: cfg.obsidianTaskVault, DefaultHostID: cfg.deviceID})
		if err != nil {
			log.Fatal(err)
		}
	}
	readyFile := os.Getenv("ARIEL_READY_FILE")
	if readyFile != "" {
		_ = os.Remove(readyFile)
	}
	markReady := func() error {
		if readyFile == "" {
			return nil
		}
		return os.WriteFile(readyFile, []byte(strconv.Itoa(os.Getpid())), 0600)
	}
	clearReady := func() {
		if readyFile != "" {
			_ = os.Remove(readyFile)
		}
	}
	defer clearReady()
	base := desktopagent.Config{
		URL: cfg.url, Token: cfg.token, DeviceID: cfg.deviceID, DeviceName: cfg.deviceName, Socket: cfg.socket,
		FileContextEnabled: cfg.chillingEnabled, WorkspaceBrowserEnabled: *workspaceBrowser, DocumentAssetsEnabled: *documentAssets,
		TasksEnabled: cfg.tasksEnabled, TasksManagerOnly: cfg.tasksManagerOnly, TaskEndpoint: cfg.taskEndpoint, TaskBackend: taskBackend,
		TaskAllowedRoots: cfg.taskRoots, TaskAllowedManagers: cfg.taskManagers, CachePrewarmRecent: true, OnNotReady: clearReady, PuckRoot: cfg.puckRoot,
	}
	base.OnReady = markReady
	if cfg.tasksManagerOnly {
		runDesktopUntilSignal(ctx, base)
		return
	}
	explicitBinary := os.Getenv("ARIEL_CODEX_BINARY")
	forceDisableSettings := *disableExecutionSettings
	turns := &desktopagent.BrainTurns{}
	base.BrainTurns = turns
	reader := &installedDesktopReader{}
	err = superviseDesktop(ctx, supervisorConfig{
		Options:   sessionOptions{TasksEnabled: cfg.tasksEnabled, TasksManagerOnly: cfg.tasksManagerOnly, ForceDisableSettings: forceDisableSettings},
		BrainBusy: turns.Busy,
		Observe: func(ctx context.Context) desktopObservation {
			return reader.Observe(ctx, cfg.appPath, explicitBinary, cfg.socket)
		},
		Admit: func(ctx context.Context, view desktopObservation) brainVerdict {
			return admitDesktopBrain(ctx, cfg.puckBrain, view, openPuckBrainProtocolCache(), appserver.ProbePuckBrainProtocol)
		},
		Run: func(ctx context.Context, session desktopSession) error {
			log.Printf("Codex binary selected: path=%s version=%s desktop=%s", session.Binary, session.CLI, session.Desktop)
			if session.BlockTaskWrites {
				log.Print("task writes disabled: native compatibility is unverified; management and read-only recovery remain available")
			}
			if !desktopipc.SettingsProfileSupported(session.Desktop, session.CLI) {
				log.Print("execution settings disabled: this native version has not passed the isolated settings compatibility gate")
			}
			runCfg := base
			runCfg.Binary = session.Binary
			runCfg.PuckBrain = session.Brain
			runCfg.DisableExecutionSettings = session.DisableExecutionSettings
			if session.BlockTaskWrites {
				runCfg.TaskExecutionCheck = func(context.Context, string, string) error {
					return errors.New("NATIVE_COMPATIBILITY_UNVERIFIED")
				}
			}
			err := desktopagent.Run(ctx, runCfg)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("Desktop Agent disconnected: %v; reconnecting", err)
			return err
		},
	})
	if err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func runDesktopUntilSignal(ctx context.Context, cfg desktopagent.Config) {
	backoff := newReconnectBackoff()
	onReady := cfg.OnReady
	for ctx.Err() == nil {
		attempt := cfg
		attempt.OnReady = func() error {
			if onReady != nil {
				if err := onReady(); err != nil {
					return err
				}
			}
			backoff.connected()
			return nil
		}
		err := desktopagent.Run(ctx, attempt)
		if ctx.Err() != nil {
			return
		}
		log.Printf("Desktop Agent disconnected: %v; reconnecting", err)
		wait := backoff.nextDelay(rand.Float64())
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

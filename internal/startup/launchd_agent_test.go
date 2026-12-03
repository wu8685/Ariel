package startup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchdUnitDoesNotLaunchTheDesktopGUI(t *testing.T) {
	for _, argv := range [][]string{
		{"/usr/bin/open", "-gja", "ChatGPT"},
		{"open", "-a", "ChatGPT"},
		{"osascript", "-e", "activate"},
		{"/Applications/ChatGPT.app/Contents/MacOS/ChatGPT"},
	} {
		if !launchesDesktopGUI(argv) {
			t.Fatalf("GUI launch was accepted: %#v", argv)
		}
	}
	if launchesDesktopGUI([]string{"__ARIEL_DESKTOP_AGENT__"}) {
		t.Fatal("agent binary looked like a GUI launch")
	}
	body, err := AgentLaunchdPlist("__ARIEL_DESKTOP_AGENT__")
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"open -gja", "open -a", "-gja", "osascript", "Magpie", "AppleScript", "/Applications/"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("launchd unit contains %s\n%s", forbidden, body)
		}
	}
	if strings.Count(body, "<string>") != 2 || !strings.Contains(body, "<string>__ARIEL_DESKTOP_AGENT__</string>") {
		t.Fatalf("launchd unit program is not only the agent binary:\n%s", body)
	}
	if _, err := AgentLaunchdPlist("/usr/bin/open"); err == nil {
		t.Fatal("launchd accepted the open command as the agent")
	}
	root := moduleRoot(t)
	checked, err := os.ReadFile(filepath.Join(root, "deploy", "macos", "chat.kan.ariel.desktop-agent.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if string(checked) != body {
		t.Fatalf("checked-in unit drifted from the generator:\n%s", checked)
	}
	for _, rel := range []string{"scripts/ariel.sh", "scripts/deploy-ecs.sh"} {
		script, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(script), "open -gja") || strings.Contains(string(script), "osascript") {
			t.Fatalf("%s launches the Desktop GUI", rel)
		}
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

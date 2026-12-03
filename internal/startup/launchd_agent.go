package startup

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// AgentLaunchdPlist is the supported user LaunchAgent for the Desktop Agent.
// It runs only that binary. It does not start or focus the Desktop GUI.
func AgentLaunchdPlist(binary string) (string, error) {
	binary = strings.TrimSpace(binary)
	if binary == "" || launchesDesktopGUI([]string{binary}) || strings.ContainsAny(binary, "&<>'\"") {
		return "", errors.New("launchd program must be the Desktop Agent binary")
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>chat.kan.ariel.desktop-agent</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
</dict>
</plist>
`, binary), nil
}

func launchesDesktopGUI(argv []string) bool {
	for _, arg := range argv {
		base := strings.ToLower(filepath.Base(arg))
		if base == "open" || base == "osascript" {
			return true
		}
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "-gja") || strings.Contains(lower, "osascript") || strings.Contains(lower, ".app") || strings.Contains(lower, "magpie") {
			return true
		}
	}
	return false
}

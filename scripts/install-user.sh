#!/bin/zsh
set -euo pipefail
umask 077
data="$HOME/Library/Application Support/macHomeKit"
mkdir -p "$HOME/Library/LaunchAgents" "$data"
plist="$HOME/Library/LaunchAgents/cc.ronniewong.macHomeKit.plist"
cat > "$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>cc.ronniewong.macHomeKit</string>
<key>ProgramArguments</key><array><string>$HOME/Applications/macHomeKit.app/Contents/MacOS/macHomeKit</string><string>serve</string></array>
<key>RunAtLoad</key><true/>
<key>StandardOutPath</key><string>$data/service.log</string>
<key>StandardErrorPath</key><string>$data/service.log</string>
<key>WorkingDirectory</key><string>$data</string>
</dict></plist>
PLIST
plutil -lint "$plist"
launchctl bootstrap "gui/$(id -u)" "$plist"
open "$HOME/Applications/macHomeKit.app"

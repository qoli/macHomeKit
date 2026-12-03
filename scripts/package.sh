#!/bin/zsh
set -euo pipefail
cd "${0:A:h:h}"
mkdir -p .build
GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -o .build/macHomeKit ./cmd/macHomeKit
CC='clang -arch x86_64 -mmacosx-version-min=12.0' GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 go build -o .build/macHomeKit-menu ./cmd/macHomeKit-menu
app='.build/macHomeKit.app'
mkdir -p "$app/Contents/MacOS"
cp .build/macHomeKit-menu "$app/Contents/MacOS/macHomeKit-menu"
cp .build/macHomeKit "$app/Contents/MacOS/macHomeKit"
cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>macHomeKit-menu</string>
<key>CFBundleIdentifier</key><string>cc.ronniewong.macHomeKit.menu</string>
<key>CFBundleName</key><string>macHomeKit</string>
<key>CFBundleVersion</key><string>4</string>
<key>CFBundleShortVersionString</key><string>0.4.0</string>
<key>LSMinimumSystemVersion</key><string>12.0</string>
<key>LSUIElement</key><true/>
<key>NSHighResolutionCapable</key><true/>
</dict></plist>
PLIST
codesign --force --deep --sign - "$app"
codesign --verify --deep --strict "$app"
file "$app/Contents/MacOS/macHomeKit" "$app/Contents/MacOS/macHomeKit-menu"

#!/bin/sh
set -eu
base=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
out=${1:-"$base/dist"}
app="$out/Codex Kiro Manager.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
swiftc "$base/manager/macos/main.swift" -o "$app/Contents/MacOS/CodexKiroManager" -framework AppKit
cp "$base/manager/kiro_manager.py" "$app/Contents/Resources/kiro_manager.py"
cp "$base/manager/macos/manage.command" "$app/Contents/Resources/manage.command"
chmod 755 "$app/Contents/Resources/manage.command"
iconset=$(mktemp -d "${TMPDIR:-/tmp}/codex-kiro-icon.XXXXXXXX")
# iconutil requires the .iconset suffix.
mv "$iconset" "$iconset.iconset"
iconset="$iconset.iconset"
for pair in '16 16x16' '32 16x16@2x' '32 32x32' '64 32x32@2x' '128 128x128' '256 128x128@2x' '256 256x256' '512 256x256@2x' '512 512x512' '1024 512x512@2x'; do
  set -- $pair
  sips -z "$1" "$1" "$base/manager/macos/assets/app-icon.png" --out "$iconset/icon_$2.png" >/dev/null
done
iconutil -c icns "$iconset" -o "$app/Contents/Resources/AppIcon.icns"

cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleName</key><string>Codex Kiro Manager</string>
<key>CFBundleIdentifier</key><string>local.nathanhuh.codex-kiro-manager</string>
<key>CFBundleExecutable</key><string>CodexKiroManager</string>
<key>CFBundleIconFile</key><string>AppIcon</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleVersion</key><string>1</string>
<key>CFBundleShortVersionString</key><string>0.1.0</string>
<key>LSUIElement</key><true/>
<key>NSHighResolutionCapable</key><true/>
</dict></plist>
PLIST
printf 'Built %s\n' "$app"

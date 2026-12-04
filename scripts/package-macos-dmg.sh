#!/usr/bin/env bash
set -euo pipefail

BIN="$1"
OUT_DMG="$2"
VERSION="${3:-0.2.1}"

STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT

APP="$STAGE/tsdrop.app"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BIN" "$APP/Contents/MacOS/tsdrop-desktop"
chmod +x "$APP/Contents/MacOS/tsdrop-desktop"
cp assets/icon.icns "$APP/Contents/Resources/icon.icns"

cat > "$APP/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>tsdrop</string>
	<key>CFBundleDisplayName</key>
	<string>tsdrop</string>
	<key>CFBundleIdentifier</key>
	<string>dev.tsdrop.desktop</string>
	<key>CFBundleVersion</key>
	<string>${VERSION}</string>
	<key>CFBundleShortVersionString</key>
	<string>${VERSION}</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleExecutable</key>
	<string>tsdrop-desktop</string>
	<key>CFBundleIconFile</key>
	<string>icon.icns</string>
	<key>LSMinimumSystemVersion</key>
	<string>12.0</string>
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
EOF

# Add Applications symlink so users can drag tsdrop.app into Applications.
ln -s /Applications "$STAGE/Applications"

# Ad-hoc sign so macOS doesn't complain about broken signature.
codesign --force --deep --sign - "$APP" >/dev/null 2>&1 || true

mkdir -p "$(dirname "$OUT_DMG")"
rm -f "$OUT_DMG"
hdiutil create \
  -volname "tsdrop ${VERSION}" \
  -srcfolder "$STAGE" \
  -ov \
  -format UDZO \
  "$OUT_DMG" >/dev/null

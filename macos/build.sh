#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
go_bin=${GO:-go}
sdk=${MACOS_SDK:-}
if [ -z "$sdk" ]; then
    sdk=$(xcrun --sdk macosx --show-sdk-path)
fi

mkdir -p bin
stage=$(mktemp -d "$PWD/bin/.optimusai.XXXXXX")
bundle="$stage/OptimusAI.app"
executables="$bundle/Contents/MacOS"
target="$PWD/bin/OptimusAI.app"
cleanup() {
    if [ -d "$stage/previous.app" ] && [ ! -e "$target" ]; then
        mv "$stage/previous.app" "$target"
    fi
    rm -rf "$stage"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

mkdir -p "$executables" "$bundle/Contents/Resources"
cp macos/Info.plist "$bundle/Contents/Info.plist"
icon="ios/OptimusAI/Assets.xcassets/AppIcon.appiconset/OptimusAI.png"
xcrun swift macos/make-icon.swift "$icon" "$stage/OptimusAI.iconset"
iconutil -c icns "$stage/OptimusAI.iconset" -o "$bundle/Contents/Resources/OptimusAI.icns"
arch=$(uname -m)
case "$arch" in
    arm64) go_arch=arm64 ;;
    x86_64) go_arch=amd64 ;;
    *) exit 1 ;;
esac
GOOS=darwin GOARCH=$go_arch "$go_bin" build -o "$executables/opencode-router" .
xcrun swiftc -sdk "$sdk" -target "$arch-apple-macosx14.0" -swift-version 5 \
    -parse-as-library -O ios/OptimusAI/Bridge.swift ios/OptimusAI/Workspace.swift \
    ios/OptimusAI/OptimusAIApp.swift ios/OptimusAI/History.swift \
    macos/MacLocalBridge.swift macos/MacWorkspaces.swift -o "$executables/OptimusAI"

codesign --force --sign - "$executables/opencode-router"
codesign --force --sign - "$bundle"
codesign --verify --deep --strict "$bundle"

if [ -d "$target" ]; then mv "$target" "$stage/previous.app"; fi
mv "$bundle" "$target"
printf 'Built %s\n' "$target"

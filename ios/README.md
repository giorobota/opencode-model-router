# OptimusAI

OptimusAI is a SwiftUI iPhone companion for the router's local workspace bridge. The checked-in Xcode project and shared scheme require Xcode 15 or later and an iOS 17 or later Simulator runtime. The app uses system frameworks.

The [Open Design preview](design/optimusai-preview.html) shows the layout and palette used by the SwiftUI app.

## Start the bridge

From the repository root, build with Go 1.22 or later and leave the bridge running in its terminal.

```sh
go build -o bin/opencode-router .
./bin/opencode-router serve --dir "$PWD"
```

Replace `"$PWD"` with another workspace path to plan and run tasks there. The bridge prints its URL and a new access token at startup. By default it listens at `http://127.0.0.1:8765` and uses OpenCode for planning and runs. Use `./bin/opencode-router serve --help` for inventory and runner flags. Providers and runner credentials stay on the Mac.

## Open in Xcode

```sh
open -a Xcode ios/OptimusAI.xcodeproj
```

Select the **OptimusAI** scheme and an iPhone Simulator with iOS 17 or later, then press **⌘R**.

## Launch from the terminal

Use the full Xcode developer directory for these commands. If Command Line Tools is currently selected and Xcode is installed in the standard location, set this in the terminal you use for Simulator:

```sh
export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer
```

List your available devices and copy the UDID of an iPhone running iOS 17 or later:

```sh
xcrun simctl list devices available
```

From the repository root, substitute that UDID and run:

```sh
SIMULATOR_UDID='PASTE-IPHONE-UDID-HERE'
OPTIMUSAI_DERIVED_DATA="${TMPDIR:-/tmp}/OptimusAI-DerivedData"

xcrun simctl bootstatus "$SIMULATOR_UDID" -b
open -a "$(xcode-select -p)/Applications/Simulator.app"
xcodebuild -project ios/OptimusAI.xcodeproj -scheme OptimusAI \
  -configuration Debug -destination "platform=iOS Simulator,id=$SIMULATOR_UDID" \
  -derivedDataPath "$OPTIMUSAI_DERIVED_DATA" build
xcrun simctl install "$SIMULATOR_UDID" \
  "$OPTIMUSAI_DERIVED_DATA/Build/Products/Debug-iphonesimulator/OptimusAI.app"
xcrun simctl launch "$SIMULATOR_UDID" local.opencode.optimusai
```

Open **Connection settings**, paste the URL and token from the bridge, then select **Save**. Enter a brief and select **Create plan**. Choose a saved plan in the plan menu and select **Run all**. Open **History** to browse saved plans and executed tasks for the workspace. The app polls every two seconds while a batch is active and refreshes on return to the foreground. Use the refresh button or pull to refresh at any time. After restarting the bridge, update the token in Connection settings. The app stores the URL in preferences and the token in Keychain.

The Simulator can reach the Mac bridge using its loopback URL. A physical iPhone's loopback address refers to the phone itself. This bridge serves Simulator use on the Mac.

## Local verification

```sh
go test -race ./...
go vet ./...
swiftc -frontend -parse -target arm64-apple-ios17.0-simulator ios/OptimusAI/*.swift
plutil -lint ios/OptimusAI.xcodeproj/project.pbxproj ios/OptimusAI/Info.plist
xmllint --noout ios/OptimusAI.xcodeproj/xcshareddata/xcschemes/OptimusAI.xcscheme
```

Swift parsing and project file inspection work with Command Line Tools. Building for iOS and launching the app require the full Xcode installation and Simulator runtime.

#!/bin/sh
# Build WhiteDesk for Windows (dist/WhiteDesk.exe) and macOS Universal App + DMG/ZIP installers.
set -e
cd "$(dirname "$0")"

DEFAULT_VER="$(sed -n 's/.*AppVersion = "\([^"]*\)".*/\1/p' internal/config/version.go | head -n 1)"
VERSION="${VERSION:-${DEFAULT_VER}}"
BUILD_WIN=1
BUILD_MAC=1
NATIVE_DEV=0

while [ $# -gt 0 ]; do
    case "$1" in
        --native-dev) NATIVE_DEV=1; BUILD_WIN=0; BUILD_MAC=1 ;;
        --mac-only) BUILD_WIN=0; BUILD_MAC=1 ;;
        --win-only) BUILD_WIN=1; BUILD_MAC=0 ;;
        *)
            echo "Unknown option: $1" >&2
            echo "Usage: $0 [--native-dev|--mac-only|--win-only]" >&2
            exit 2
            ;;
    esac
    shift
done

if [ ! -f rsrc_windows_amd64.syso ] || [ ! -f assets/AppIcon.icns ] || [ ! -f assets/icon.png ] || [ scripts/gen_icon.py -nt rsrc_windows_amd64.syso ] || [ scripts/gen_icon.py -nt assets/AppIcon.icns ] || [ scripts/gen_icon.py -nt assets/icon.png ]; then
    python3 scripts/gen_icon.py
fi

mkdir -p dist
rm -f dist/landesk.exe

# 1. Windows x64 single-file executable
if [ "$BUILD_WIN" = "1" ]; then
    GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H windowsgui -s -w -X landesk/internal/config.AppVersion=${VERSION}" -o dist/WhiteDesk.exe .
    echo "built dist/WhiteDesk.exe"
fi

# 2. macOS build (fast native dev binary OR parallel Universal .dmg + .zip staged in temp dir)
if [ "$BUILD_MAC" = "1" ] && [ "$(uname -s)" = "Darwin" ]; then
    if [ "$NATIVE_DEV" = "1" ]; then
        DEV_ARCH="$(go env GOARCH)"
        MACOSX_DEPLOYMENT_TARGET=12.3 CGO_ENABLED=1 GOOS=darwin GOARCH="$DEV_ARCH" \
            go build -ldflags "-X landesk/internal/config.AppVersion=${VERSION}" -o dist/WhiteDesk-dev .
        echo "built dist/WhiteDesk-dev (${DEV_ARCH})"
        exit 0
    fi
    LSREG="/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
    STAGE=$(mktemp -d)
    APP="$STAGE/WhiteDesk.app"
    DMG_STAGE="$STAGE/dmg"
    cleanup_stage() {
        "$LSREG" -u "$APP" >/dev/null 2>&1 || true
        "$LSREG" -u "$DMG_STAGE/WhiteDesk.app" >/dev/null 2>&1 || true
        rm -rf "$STAGE"
    }
    trap cleanup_stage EXIT

    if [ -d dist/WhiteDesk.app ]; then
        "$LSREG" -u "$PWD/dist/WhiteDesk.app" >/dev/null 2>&1 || true
    fi
    rm -rf dist/WhiteDesk.app dist/WhiteDesk-macOS.zip dist/WhiteDesk-macOS-Universal.zip dist/WhiteDesk-macOS-Universal.dmg
    mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"

    MACOSX_DEPLOYMENT_TARGET=12.3 CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
        go build -trimpath -ldflags "-s -w -X landesk/internal/config.AppVersion=${VERSION}" -o "$APP/Contents/MacOS/WhiteDesk_arm64" . &
    PID_ARM=$!
    MACOSX_DEPLOYMENT_TARGET=12.3 CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 \
        go build -trimpath -ldflags "-s -w -X landesk/internal/config.AppVersion=${VERSION}" -o "$APP/Contents/MacOS/WhiteDesk_amd64" . &
    PID_AMD=$!
    wait "$PID_ARM"
    wait "$PID_AMD"

    lipo -create -output "$APP/Contents/MacOS/WhiteDesk" \
        "$APP/Contents/MacOS/WhiteDesk_arm64" \
        "$APP/Contents/MacOS/WhiteDesk_amd64"
    rm -f "$APP/Contents/MacOS/WhiteDesk_arm64" "$APP/Contents/MacOS/WhiteDesk_amd64"

    cp assets/AppIcon.icns "$APP/Contents/Resources/AppIcon.icns"
    printf 'APPL????' > "$APP/Contents/PkgInfo"

    cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>WhiteDesk</string>
	<key>CFBundleDisplayName</key>
	<string>WhiteDesk</string>
	<key>CFBundleIdentifier</key>
	<string>com.whitedesk.app</string>
	<key>CFBundleVersion</key>
	<string>${VERSION}</string>
	<key>CFBundleShortVersionString</key>
	<string>${VERSION}</string>
	<key>CFBundleExecutable</key>
	<string>WhiteDesk</string>
	<key>CFBundleIconFile</key>
	<string>AppIcon</string>
	<key>CFBundleIconName</key>
	<string>AppIcon</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>LSMinimumSystemVersion</key>
	<string>12.3</string>
	<key>NSHighResolutionCapable</key>
	<true/>
	<key>NSScreenCaptureUsageDescription</key>
	<string>WhiteDesk 需要屏幕录制权限，以便局域网内的其他电脑远程查看此 Mac 的桌面。</string>
</dict>
</plist>
PLIST

    SIGN_ID="${CODESIGN_IDENTITY:-}"
    if [ -z "$SIGN_ID" ]; then
        SIGN_ID=$(security find-identity -v -p codesigning 2>/dev/null | awk -F'"' '/Developer ID Application|Apple Development|WhiteDesk Code Signing/ {print $2; exit}')
    fi
    if [ -n "$SIGN_ID" ]; then
        echo "codesigning with identity: $SIGN_ID"
        codesign --force --deep --sign "$SIGN_ID" "$APP" || {
            echo "warning: identity signing failed, falling back to ad-hoc signature" >&2
            codesign --force --deep --identifier com.whitedesk.app --sign - "$APP"
        }
    else
        codesign --force --deep --identifier com.whitedesk.app --sign - "$APP" >/dev/null 2>&1 || true
    fi
    touch "$APP"
    codesign --verify --deep --strict "$APP"
    ARCHS=$(lipo -info "$APP/Contents/MacOS/WhiteDesk")
    echo "$ARCHS"
    echo "$ARCHS" | grep -q "x86_64"
    echo "$ARCHS" | grep -q "arm64"

    ditto -c -k --sequesterRsrc --keepParent "$APP" dist/WhiteDesk-macOS-Universal.zip

    mkdir -p "$DMG_STAGE"
    cp -R "$APP" "$DMG_STAGE/"
    ln -s /Applications "$DMG_STAGE/Applications"

    i=0
    while [ "$i" -lt 3 ]; do
        if hdiutil create -volname "WhiteDesk" -srcfolder "$DMG_STAGE" -ov -format UDZO dist/WhiteDesk-macOS-Universal.dmg; then
            break
        fi
        i=$((i + 1))
        if [ "$i" -ge 3 ]; then
            echo "hdiutil create failed after 3 attempts" >&2
            exit 1
        fi
        sleep 2
    done

    echo "built dist/WhiteDesk-macOS-Universal.dmg and dist/WhiteDesk-macOS-Universal.zip (Universal arm64+x86_64)"
fi

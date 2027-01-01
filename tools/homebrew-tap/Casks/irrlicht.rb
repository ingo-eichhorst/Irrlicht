cask "irrlicht" do
  version "0.6.13"
  sha256 "e8f719e855ad05c1f2db99bd172789744d59b9eb5183bc40ed4e110cf7349ef5"

  url "https://github.com/ingo-eichhorst/Irrlicht/releases/download/v#{version}/Irrlicht-#{version}.dmg"
  name "Irrlicht"
  desc "Menu-bar telemetry for AI coding agents"
  homepage "https://irrlicht.io/"

  livecheck do
    url :url
    strategy :github_latest
  end

  depends_on macos: :ventura

  app "Irrlicht.app"

  # The cask install path doesn't register a LaunchAgent — the menu-bar app
  # spawns the embedded daemon itself. Power users who installed the
  # optional plist by hand can rm it themselves.
  uninstall quit: "io.irrlicht.app"

  # Only `brew uninstall --zap` takes Irrlicht's entries out of the coding agents'
  # settings and CLAUDE.md. It cannot be an `uninstall script:`, because Homebrew runs
  # that on every upgrade too, and --uninstall-hooks also records the hooks as
  # denied: each upgrade would switch them off (tried with Homebrew 7.0.22).
  # The wait is bounded because macOS holds back a program from an app that was
  # never opened until somebody approves it, and `brew` would hang with it.
  zap script: {
        executable:   "/bin/sh",
        args:         ["-c", <<~SH, "irrlicht-zap", "#{appdir}/Irrlicht.app/Contents/MacOS/irrlichd"],
          [ -x "$1" ] || exit 0
          for flag in --uninstall-hooks --uninstall-task-eta; do
            "$1" "$flag" </dev/null &
            pid=$!
            waited=0
            while kill -0 "$pid" 2>/dev/null; do
              if [ "$waited" -ge 30 ]; then
                kill "$pid"
                echo "irrlichd $flag did not finish, entries in your agents' settings may be left"
                exit 0
              fi
              sleep 1
              waited=$((waited + 1))
            done
          done
        SH
        must_succeed: false,
      },
      trash:  [
        "~/Library/Application Support/Irrlicht",
        "~/Library/Preferences/io.irrlicht.app.plist",
      ]

  caveats <<~EOS
    Uninstalling the app leaves its entries in the settings of your coding
    agents. To remove them as well, together with Irrlicht's own settings and
    history, uninstall with:
      brew uninstall --zap --cask irrlicht
  EOS
end

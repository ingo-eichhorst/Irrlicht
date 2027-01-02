#!/bin/sh
# The actions of Irrlicht's herdr plugin: find irrlicht-ls and run the mode that
# prints the action's schema-1 document on stdout. The mode is the first argument:
#   --herdr-usage     the default (#2061); reads HERDR_PANE_ID (and
#                     HERDR_SOCKET_PATH) from the environment herdr gives an action
#   --herdr-access, --herdr-access-names  (#2375); the same pane
#
# Which irrlicht-ls runs, in order:
#   1. $IRRLICHT_LS, when set — and only it: a path someone set on purpose
#      that is not executable is an error, never a cue to run another binary;
#   2. irrlicht-ls on PATH;
#   3. the places the Irrlicht installer and app link it, then the app bundle.
# Nothing found: one line on stderr and exit 127, which herdr records as the
# action's failure and Factory reports as unknown usage.

mode="${1:---herdr-usage}"

if [ -n "${IRRLICHT_LS:-}" ]; then
  if [ -x "$IRRLICHT_LS" ]; then
    exec "$IRRLICHT_LS" "$mode"
  fi
  echo "irrlicht-usage: IRRLICHT_LS=$IRRLICHT_LS is not an executable file" >&2
  exit 127
fi

if command -v irrlicht-ls >/dev/null 2>&1; then
  exec irrlicht-ls "$mode"
fi

for candidate in /usr/local/bin/irrlicht-ls /opt/homebrew/bin/irrlicht-ls \
  /Applications/Irrlicht.app/Contents/MacOS/irrlicht-ls; do
  if [ -x "$candidate" ]; then
    exec "$candidate" "$mode"
  fi
done

echo "irrlicht-usage: irrlicht-ls not found; install it from Irrlicht's settings, or set IRRLICHT_LS" >&2
exit 127

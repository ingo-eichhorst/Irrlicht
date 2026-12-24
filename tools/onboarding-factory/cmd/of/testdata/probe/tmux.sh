#!/bin/bash
# tmux.sh — the stub tmux the `of probe` tests pass as --tmux (#2226).
#
# It handles the subcommands probe.go sends, and refuses any other, so a probe
# that starts sending something new fails here by name. Its bookkeeping lives
# in state/ beside this script, which is outside every root the probe watches:
#   state/calls.log    every invocation, one per line (the tests assert it is
#                      non-empty, so a test that never reached tmux cannot pass)
#   state/keys         every key or literal string send-keys delivered, one per
#                      line, in order; fake-agent.sh reads it as its keyboard
#   state/pane.pid     the pid of the "pane" process new-session started
#   state/pane.status  that process's exit status, once it has exited: empty
#                      when a signal ended it (written last: it marks the exit)
#   state/pane.signal  the signal that ended it, in lower case ("kill"),
#                      written before pane.status
#   state/pane.out     that process's stdout and stderr (capture-pane prints it)
#   state/remain       present when new-session's -f config set remain-on-exit
#   state/no-pane      when present, display-message fails as a tmux with no
#                      such session would
#   state/exit-first   when present, new-session returns only once the pane's
#                      process has exited, as for an agent that exits before
#                      the probe's first look at it
#   state/record-churn when it holds a number of seconds, the pane's monitor,
#                      once the pane's process has died and before it reaps
#                      it, creates files in state/ for as long as this file
#                      exists, up to that many seconds: a writer still busy
#                      there after the probe returned. It lays down 512
#                      (pane.churn.<n>) at once, then one about every
#                      millisecond, each time removing the oldest, and removes
#                      the rest when it stops. A file appearing between
#                      RemoveAll's listing of state/ and its rmdir fails
#                      t.TempDir's cleanup with "directory not empty", as the
#                      monitor's own two writes can by chance (#2260's CI
#                      failures); the churn makes that collision a matter of
#                      course. The pane's pid stays held, a zombie, while it
#                      runs, so display-message reads the pane as alive until
#                      it stops; pane.status is still the monitor's last write
#
# It models what real tmux 3.8a did when measured on the Factory host: when
# the pane's process exits, the session (and with it the server) is gone and
# every later call fails with "no server running", unless the server started
# with remain-on-exit on, in which case the dead pane stays: its #{pane_pid} is
# empty, #{pane_dead} is 1, #{pane_dead_status} is the exit status, and
# capture-pane still prints its text followed by a "Pane is dead" line. For a
# pane a signal ended, #{pane_dead_status} is empty and #{pane_dead_signal}
# names the signal: a pane that ran `kill -KILL $$` read
# `dead=1 pid=[] status=[] signal=[kill]` and "Pane is dead (signal kill, ...)".
# A pane process that exits 130 itself is no signal death: real tmux read
# `/bin/sh -c 'exit 130'` as `dead=1 pid=[] status=[130] signal=[]` (the review
# of 54a9d72a4). bash's wait returns 128 + N both for an exit with status
# 128 + N and for a death by signal N, so the stub cannot tell the two apart
# with it; a perl monitor reads waitpid's status instead (perl is the stub's
# one dependency beyond bash, as in scripts/lib's tests). `new-session -P -F
# '#{pane_pid}'` prints the pane's pid, and the pane's process leads a process
# group of its own: in that same run it listed itself with pgid equal to its
# pid. The monitor's setpgrp gives the stub's pane process the same.
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
mkdir -p "$state"
printf '%s\n' "$*" >> "$state/calls.log"

conf=
while [[ $# -gt 0 ]]; do
  case "$1" in
    -S) shift 2 ;;
    -f) conf=$2; shift 2 ;;
    *) break ;;
  esac
done
sub=$1
shift

# pane_dead succeeds when the pane's process has been started and is gone.
pane_dead() {
  local pid
  pid=$(cat "$state/pane.pid" 2>/dev/null)
  [[ -n $pid ]] && ! kill -0 "$pid" 2>/dev/null
}

# pane_monitor runs the pane's process and records it in state/: pane.pid,
# then, once waitpid returns, pane.signal (lower case, from perl's signal
# table) for a signal death and pane.status last, empty for a signal death.
# Each file is written whole, then renamed into place. The child resets
# SIGINT and SIGQUIT to their defaults: started as a background job of this
# non-interactive script, it would otherwise inherit both ignored, and SIGINT
# would not end it as it ends a real pane's process (a fake agent that sent
# itself SIGINT under the bash-only monitor survived it).
IFS= read -r -d '' pane_monitor <<'PERL'
use strict;
use warnings;
use POSIX ();
my ($state, @argv) = @ARGV;
sub put {
    my ($name, $text) = @_;
    open(my $fh, '>', "$state/$name.tmp") or die "stub tmux: $name: $!\n";
    print $fh $text;
    close($fh) or die "stub tmux: $name: $!\n";
    rename("$state/$name.tmp", "$state/$name") or die "stub tmux: $name: $!\n";
}
# state/record-churn (see the header): the SIGCHLD handler only notes the
# death, so the pane stays unreaped while churn runs. It goes in before the
# fork, so a pane that dies at once is noted too.
my ($churn, $died) = (0, 0);
if (open(my $knob, '<', "$state/record-churn")) {
    $churn = 0 + (<$knob> // 0);
    close($knob);
    $SIG{CHLD} = sub { $died = 1 } if $churn > 0;
}
# The 512 are there so that RemoveAll's single pass over state/ (go1.27.1's
# removeAllFrom reads up to 1024 names at a time) outlasts the gap between two
# later files, and one of them lands inside it.
sub churn {
    require Time::HiRes;
    select(undef, undef, undef, 0.01) until $died;
    my $end = Time::HiRes::time() + $churn;
    my $n = 0;
    while (-e "$state/record-churn" && Time::HiRes::time() < $end) {
        $n++;
        # state/ gone means RemoveAll got past it: nothing is left to race.
        open(my $fh, '>', "$state/pane.churn.$n") or last;
        close($fh);
        next if $n < 512;
        unlink("$state/pane.churn." . ($n - 511));
        select(undef, undef, undef, 0.001);
    }
    unlink("$state/pane.churn.$_") for ($n > 511 ? $n - 510 : 1) .. $n;
}
my $pid = fork();
defined $pid or die "stub tmux: fork: $!\n";
if ($pid == 0) {
    setpgrp(0, 0);
    $SIG{INT} = $SIG{QUIT} = 'DEFAULT';
    { exec { $argv[0] } @argv; }
    print STDERR "stub tmux: exec $argv[0]: $!\n";
    POSIX::_exit(127);
}
# From both sides, as a job-control shell does; this one fails harmlessly
# once the child has exec'd.
setpgrp($pid, $pid);
put('pane.pid', "$pid\n");
churn() if $churn > 0;
waitpid($pid, 0) == $pid or die "stub tmux: waitpid: $!\n";
my $sig = $? & 127;
if ($sig) {
    my @names = split ' ', $Config::Config{sig_name};
    put('pane.signal', lc($names[$sig]) . "\n");
    put('pane.status', '');
} else {
    put('pane.status', ($? >> 8) . "\n");
}
PERL

# A dead pane without remain-on-exit took the whole server with it.
if [[ $sub != new-session ]] && pane_dead && [[ ! -f $state/remain ]]; then
  echo "no server running on stub" >&2
  exit 1
fi

case "$sub" in
  new-session)
    cwd=$PWD
    print= pfmt=
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -d) shift ;;
        -P) print=1; shift ;;
        -F) pfmt=$2; shift 2 ;;
        -s|-x|-y) shift 2 ;;
        -c) cwd=$2; shift 2 ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    : > "$state/keys"
    rm -f "$state/pane.pid" "$state/pane.status" "$state/pane.signal" "$state/remain"
    if [[ -n $conf ]] && grep -q '^set -g remain-on-exit on$' "$conf"; then
      : > "$state/remain"
    fi
    # The pane runs with this stub's own environment, as a real pane inherits
    # the server's. The perl monitor (pane_monitor, below) forks it into a
    # process group of its own and records how it ended.
    command -v perl > /dev/null 2>&1 || {
      echo "stub tmux: perl not found; the pane's monitor needs it" >&2
      exit 1
    }
    (cd "$cwd" && exec perl -MConfig -e "$pane_monitor" "$state" "$@") > "$state/pane.out" 2>&1 < /dev/null &
    if [[ -f $state/exit-first ]]; then
      n=0
      while [[ ! -e $state/pane.status && $n -lt 500 ]]; do sleep 0.01; n=$((n + 1)); done
    fi
    if [[ -n $print ]]; then
      n=0
      while [[ ! -s $state/pane.pid && $n -lt 500 ]]; do sleep 0.01; n=$((n + 1)); done
      pid=$(cat "$state/pane.pid" 2>/dev/null)
      [[ -n $pid ]] || { echo "stub tmux: the pane reported no pid within 5s" >&2; exit 1; }
      printf '%s\n' "${pfmt//'#{pane_pid}'/$pid}"
    fi
    ;;
  display-message)
    if [[ -f $state/no-pane ]]; then
      echo "can't find session: ofp" >&2
      exit 1
    fi
    fmt=${!#}
    pid=$(cat "$state/pane.pid" 2>/dev/null)
    dead=0 status= signal=
    if pane_dead; then
      dead=1 pid=
      status=$(cat "$state/pane.status" 2>/dev/null)
      signal=$(cat "$state/pane.signal" 2>/dev/null)
    fi
    fmt=${fmt//'#{pane_pid}'/$pid}
    fmt=${fmt//'#{pane_dead_status}'/$status}
    fmt=${fmt//'#{pane_dead_signal}'/$signal}
    fmt=${fmt//'#{pane_dead}'/$dead}
    printf '%s\n' "$fmt"
    ;;
  send-keys)
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -t) shift 2 ;;
        -l) shift ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    for k in "$@"; do printf '%s\n' "$k" >> "$state/keys"; done
    ;;
  capture-pane)
    cat "$state/pane.out" 2>/dev/null
    if pane_dead && [[ -s $state/pane.signal ]]; then
      printf '\nPane is dead (signal %s)\n' "$(cat "$state/pane.signal")"
    elif pane_dead; then
      printf '\nPane is dead (status %s)\n' "$(cat "$state/pane.status" 2>/dev/null)"
    fi
    ;;
  kill-server)
    pid=$(cat "$state/pane.pid" 2>/dev/null)
    [[ -n $pid ]] && kill "$pid" 2>/dev/null
    rm -f "$state/remain"
    ;;
  *)
    echo "stub tmux: unsupported subcommand '$sub'" >&2
    exit 1
    ;;
esac
exit 0

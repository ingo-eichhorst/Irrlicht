package processlifecycle

import (
	"encoding/binary"
	"strings"
)

// ReadArgv returns pid's argument vector (argv[0] is the executable as invoked),
// or nil when it can't be read (hardened-runtime process, already exited). It
// wraps the platform ProcessObserver so the services-layer liveness sweep can
// apply an adapter's ExcludeArgv or SessionHostArgv predicate to a bound PID
// without importing the observer. Mirrors ReadLauncherEnv's contract: never blocks long, never prompts.
func ReadArgv(pid int) []string {
	if pid <= 0 {
		return nil
	}
	argv, _ := osProc.ArgvOf(pid)
	return argv
}

// parseProcargs2 extracts the env portion of a KERN_PROCARGS2 sysctl buffer
// and returns the whitelisted entries. The buffer layout is:
//
//	int32 argc
//	NUL-terminated exec path (possibly followed by alignment padding of \0)
//	argv[0] NUL ... argv[argc-1] NUL
//	envp[0] NUL ... envp[n] NUL
//
// Modern macOS disables `ps e` envvar output, so sysctl is the only
// non-cgo / non-TCC path to read another process's env.
// parseProcargs2 parses a KERN_PROCARGS2 buffer and returns the envp entries
// whose key is in keys. scanned is the total number of envp entries seen
// REGARDLESS of whether they matched keys — readProcessEnv uses scanned == 0
// to tell "this process's env is hidden from the kernel entirely" apart from
// "this process's env has none of the caller's keys" (errEnvHidden,
// osutil_darwin.go).
func parseProcargs2(buf []byte, keys map[string]struct{}) (out map[string]string, scanned int) {
	out = map[string]string{}
	argc, p, ok := procargs2ArgvOffset(buf)
	if !ok {
		return out, 0
	}
	p = skipProcargs2ArgvEntries(buf, argc, p)
	scanned = collectProcargs2EnvEntries(buf, p, keys, out)
	return out, scanned
}

// skipProcargs2ArgvEntries advances past the argc NUL-terminated argv[]
// strings starting at offset p, returning the offset of the first envp
// entry (or len(buf) if the buffer ends first).
func skipProcargs2ArgvEntries(buf []byte, argc, p int) int {
	for i := 0; i < argc && p < len(buf); i++ {
		for p < len(buf) && buf[p] != 0 {
			p++
		}
		if p < len(buf) {
			p++ // skip NUL
		}
	}
	return p
}

// collectProcargs2EnvEntries reads NUL-terminated "KEY=VALUE" envp entries
// starting at offset p until an empty string or the end of the buffer,
// recording the ones named in keys into out. Returns the total number of
// envp entries seen, matched or not — parseProcargs2's caller uses that
// count, not len(out), to tell an empty result from a hidden env.
func collectProcargs2EnvEntries(buf []byte, p int, keys map[string]struct{}, out map[string]string) (scanned int) {
	for p < len(buf) {
		start := p
		for p < len(buf) && buf[p] != 0 {
			p++
		}
		if p == start {
			return scanned
		}
		scanned++
		entry := string(buf[start:p])
		if eq := strings.IndexByte(entry, '='); eq > 0 {
			key := entry[:eq]
			if _, ok := keys[key]; ok {
				out[key] = entry[eq+1:]
			}
		}
		if p < len(buf) {
			p++
		}
	}
	return scanned
}

// procargs2ArgvOffset reads the int32 argc header of a KERN_PROCARGS2 buffer
// and skips the NUL-terminated exec path plus alignment padding, returning
// argc and the byte offset of argv[0]. ok is false when the buffer is too
// short to contain the header. Shared by parseProcargs2 (env) and
// parseProcargs2Argv (argv) so the two parsers of the same layout cannot
// drift.
func procargs2ArgvOffset(buf []byte) (argc, offset int, ok bool) {
	if len(buf) < 4 {
		return 0, 0, false
	}
	argc = int(binary.LittleEndian.Uint32(buf[:4]))
	p := 4
	// Skip exec path (NUL-terminated) and any alignment NULs before argv[0].
	for p < len(buf) && buf[p] != 0 {
		p++
	}
	for p < len(buf) && buf[p] == 0 {
		p++
	}
	return argc, p, true
}

// parseProcargs2Argv extracts the argv portion of a KERN_PROCARGS2 sysctl
// buffer (same layout as parseProcargs2 documents above). Returns nil when
// the buffer holds no argv at all — hardened-runtime processes strip it, so
// callers must treat a nil argv as "unknown", not "no args". A buffer
// truncated mid-argv (argc promises more strings than the buffer holds, e.g.
// args+env exceeding ARG_MAX) yields the partial argv that is present —
// fail-open: an exclusion predicate then sees an incomplete command line and
// treats the process as a session, the pre-filter status quo.
func parseProcargs2Argv(buf []byte) []string {
	argc, p, ok := procargs2ArgvOffset(buf)
	if !ok {
		return nil
	}
	argv := make([]string, 0, argc)
	for i := 0; i < argc && p < len(buf); i++ {
		start := p
		for p < len(buf) && buf[p] != 0 {
			p++
		}
		argv = append(argv, string(buf[start:p]))
		if p < len(buf) {
			p++ // skip NUL
		}
	}
	if len(argv) == 0 {
		return nil
	}
	return argv
}

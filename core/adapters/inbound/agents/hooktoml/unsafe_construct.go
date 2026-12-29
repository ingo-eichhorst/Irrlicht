package hooktoml

import (
	"errors"
	"fmt"
)

// ErrUnsafe is the sentinel every refusal in this package wraps: the document
// contains a construct the line-oriented scanner does not model with
// confidence — a triple-quoted string, an unterminated single-line string, or
// a multi-line inline table. The caller must not write; there is no lossy
// fallback (see the package doc).
//
// Callers test it with errors.Is. The value a caller actually receives is an
// *UnsafeConstructError, which names the file, the line and the construct.
var ErrUnsafe = errors.New("hooktoml: file contains a construct this splicer does not model safely")

// UnsafeConstructError is the error every refusal in this package returns —
// ErrUnsafe with the three facts a user needs to act on it.
//
// It exists because of the way this class of failure reaches a user. The
// consent effect's error is recorded verbatim by
// services.PermissionService.runClosureEffect and rendered by both wizards as
// "granted but NOT applied, because <reason>" (#1362), and re-answering the
// permission re-runs the effect — so the reason string IS the instruction,
// and the gesture that reads it is the gesture that retries it (#1365
// established the shape for a version floor). A reason naming neither the
// file nor the line, as this package's original single sentinel did, tells a
// user their vibe hooks are dead and nothing else.
type UnsafeConstructError struct {
	// Path is the file that could not be scanned, "" for a document handed
	// to this package in memory.
	Path string
	// Line is the 1-based line the refusal was decided on, 0 when the
	// construct is document-wide.
	Line int
	// Construct names what was found, in words a user can search their own
	// file for.
	Construct string
}

func (e *UnsafeConstructError) Error() string {
	where := e.Path
	if where == "" {
		where = "the file"
	}
	if e.Line > 0 {
		where = fmt.Sprintf("%s:%d", where, e.Line)
	}
	return fmt.Sprintf("hooktoml: %s contains %s, which this splicer does not model safely — "+
		"refusing rather than guessing; simplify that line (or make the edit by hand) and grant again",
		where, e.Construct)
}

func (e *UnsafeConstructError) Unwrap() error { return ErrUnsafe }

func unsafeAt(path string, line int, construct string) error {
	return &UnsafeConstructError{Path: path, Line: line, Construct: construct}
}

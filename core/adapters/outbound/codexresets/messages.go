package codexresets

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

// message is one line that Irrlicht can send to codex. The type is not exported and
// every value of it is a constant below, so these four lines are all there is:
// nothing builds a message at run time (TestProgram_SendsTheClosedList).
type message string

const (
	// hello names the client, which the protocol asks for first.
	hello message = `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"irrlicht","title":"Irrlicht","version":"1"}}}`
	// helloDone ends the greeting. It has no answer.
	helloDone message = `{"method":"initialized"}`
	// askCount asks for the usage with the number of open resets in it, and without
	// the second request to OpenAI that the details need.
	askCount message = `{"id":2,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":true}}`
	// askDetails is the same read with the details. It is sent only when a reset is
	// open.
	askDetails message = `{"id":3,"method":"account/rateLimits/read","params":{"excludeResetCreditDetails":false}}`
)

// The ids in the messages above, which their answers repeat.
const (
	helloID   = 1
	countID   = 2
	detailsID = 3
)

var (
	errNotRun   = errors.New("codex could not be run")
	errNoAnswer = errors.New("codex ended without an answer")
	errRefused  = errors.New("codex gave no usage: it is not signed in with ChatGPT, or it is too old to be asked")
	errTooLong  = errors.New("codex wrote more than an answer can have")
)

// talk is one conversation with a running codex: a line for each message, and the
// answers among the lines that come back.
type talk struct {
	in   io.Writer
	out  *bufio.Reader
	left int // how many more bytes may be read
}

// newTalk talks to the codex that reads in and writes out. It reads at most one byte
// more than maxOutputBytes.
func newTalk(in io.Writer, out io.Reader) *talk {
	return &talk{in: in, out: bufio.NewReader(io.LimitReader(out, maxOutputBytes+1)), left: maxOutputBytes}
}

// resets is what codex says about the open resets of account. The details are asked
// for only when a reset is open and no list came with the count. If that second read
// fails, the count stands without them; if it is about another account, nothing does.
func (t *talk) resets(account string) (keptResetsJSON, error) {
	if _, err := t.ask(hello, helloID); err != nil {
		return keptResetsJSON{}, err
	}
	if err := t.send(helloDone); err != nil {
		return keptResetsJSON{}, err
	}
	counted, err := t.read(askCount, countID, account)
	if err != nil || counted.AvailableCount == 0 || counted.Credits != nil {
		return counted, err
	}
	detailed, err := t.read(askDetails, detailsID, account)
	switch {
	case errors.Is(err, errOtherAccount):
		return keptResetsJSON{}, err
	case err != nil:
		return counted, nil
	}
	return detailed, nil
}

// read asks m, one of the two reads, and returns what is kept of its answer.
func (t *talk) read(m message, id int, account string) (keptResetsJSON, error) {
	result, err := t.ask(m, id)
	if err != nil {
		return keptResetsJSON{}, err
	}
	var a answerJSON
	if json.Unmarshal(result, &a) != nil {
		return keptResetsJSON{}, errNoCount
	}
	return a.kept(account)
}

// ask sends m and returns the result in the answer with its id. Other lines are
// skipped: codex also sends notifications, and requests of its own, which have a
// method and get no answer.
func (t *talk) ask(m message, id int) (json.RawMessage, error) {
	if err := t.send(m); err != nil {
		return nil, err
	}
	for {
		line, err := t.line()
		if err != nil {
			return nil, err
		}
		var answer struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(line, &answer) != nil || answer.Method != "" || answer.ID == nil || *answer.ID != id {
			continue
		}
		if answer.Result == nil {
			return nil, errRefused
		}
		return answer.Result, nil
	}
}

func (t *talk) send(m message) error {
	if _, err := io.WriteString(t.in, string(m)+"\n"); err != nil {
		return errNoAnswer
	}
	return nil
}

// line is the next whole line.
func (t *talk) line() ([]byte, error) {
	line, err := t.out.ReadBytes('\n')
	if t.left -= len(line); t.left < 0 {
		return nil, errTooLong
	}
	if err != nil {
		return nil, errNoAnswer
	}
	return line, nil
}

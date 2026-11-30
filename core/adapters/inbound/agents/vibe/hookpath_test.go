// hookpath_test.go wires this adapter's hook receiver into the shared issue
// #1361 contract: a caller-supplied transcript path is confined to the
// adapter's declared roots, symlinks resolved first, and anything outside
// is refused, logged, counted — and still answered 2xx.
package vibe

import (
	"path/filepath"
	"testing"

	"irrlicht/core/internal/contracttesting"
)

// TestHookPathConfined runs the contract on a Vibe 2.x body, which names a
// messages.jsonl file.
func TestHookPathConfined(t *testing.T) {
	contracttesting.AssertHookPathConfined(t, contracttesting.HookReceiver{
		Root:            vibeSessionRoot,
		New:             newContractReceiver,
		WriteTranscript: writeContractTranscript,
		TranscriptExt:   transcriptExt,
		PayloadFor: func(transcriptPath string) string {
			return contractPayload(transcriptPath, hookEventPostAgentTurn)
		},
		EndpointPath: HookEndpointPath,
	})
}

// TestHookPathConfined_SessionFolder runs the same contract on a Vibe 3.x
// body, which names the session's unified/<id> folder (#2189), so its
// obligations run on the confiner's directory mode: the "transcript" the
// contract writes is a session folder holding one journal segment, and its
// decoys carry no extension (TranscriptExt "") so that they take that mode
// too. Its symlink obligation does not grade resolution order here: the link
// sits outside unified/, where the shape rule refuses it too, and it stayed
// green with the folder left unresolved (the mutation fixture's second
// mutation). That order, the refusal's reason, the shape rule and a journal/
// symlink are pinned in hooks_unified_test.go and hookjson's
// TestConfine_DirectoryMode.
func TestHookPathConfined_SessionFolder(t *testing.T) {
	contracttesting.AssertHookPathConfined(t, contracttesting.HookReceiver{
		Root: vibeSessionRoot,
		New:  newContractReceiver,
		WriteTranscript: func(t *testing.T, dir string) string {
			folder, _ := writeUnifiedStore(t, filepath.Join(dir, "unified"), measuredParentID, "0000000000000001")
			return folder
		},
		TranscriptExt: "",
		PayloadFor: func(folder string) string {
			return contractPayload(folder, hookEventPostAgent)
		},
		EndpointPath: HookEndpointPath,
	})
}

// newContractReceiver builds the receiver through its production constructor
// and exposes what it dispatched.
func newContractReceiver(t *testing.T) contracttesting.HookReceiverUnderTest {
	t.Helper()
	target := &mockTarget{}
	return contracttesting.HookReceiverUnderTest{
		Handler:  NewHookHandler(target, nil, mockLogger{}),
		Observed: func() bool { return target.totalCalls() > 0 },
		ObservedPath: func() string {
			stops := target.stops()
			if len(stops) == 0 {
				return ""
			}
			return stops[len(stops)-1].transcriptPath
		},
	}
}

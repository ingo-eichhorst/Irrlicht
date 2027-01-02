package stringfields

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestFillAndLeft(t *testing.T) {
	var v struct {
		Plain string
		Count int
		Inner *struct{ Text string }
		List  []string
		Map   map[string]string
	}
	Fill(&v)
	if got, want := Left(v), []string{"Inner.Text", "List", "Map", "Map.key", "Plain"}; !slices.Equal(got, want) {
		t.Errorf("Left = %q, want %q", got, want)
	}
}

// A field that can hold text in a form Fill does not know must not pass for one
// without text.
func TestFill_RefusesWhatItCannotFill(t *testing.T) {
	for name, v := range map[string]any{
		"raw JSON":  &struct{ Raw json.RawMessage }{},
		"bytes":     &struct{ Bytes []byte }{},
		"anything":  &struct{ Any any }{},
		"array":     &struct{ Two [2]string }{},
		"in a list": &struct{ List []any }{},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Fill accepted it, and Left would not see its text")
				}
			}()
			Fill(v)
		})
	}
}
